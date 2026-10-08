package inference

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const (
	maximumJSONResponseBytes = 16 << 20
	maximumSSEEventBytes     = 1 << 20
	maximumSSEResponseBytes  = 64 << 20
)

var (
	errInvalidUpstreamResponse = errors.New("invalid upstream response")
	errUpstreamOverloaded      = errors.New("upstream overloaded")
	errUpstreamRejected        = errors.New("upstream rejected request")
	errUpstreamFailed          = errors.New("upstream failed")
)

type responseObservation struct {
	Started       bool
	Completed     bool
	FirstTokenAt  time.Time
	InputTokens   int64
	OutputTokens  int64
	UsageObserved bool
}

func forwardChatResponse(
	response http.ResponseWriter,
	upstream upstreamhttp.StreamingResponse,
	stream bool,
	exposeUsage bool,
	logicalModel string,
	now func() time.Time,
) (responseObservation, error) {
	if upstream.StatusCode == http.StatusTooManyRequests {
		return responseObservation{}, errUpstreamOverloaded
	}
	if upstream.StatusCode >= 400 && upstream.StatusCode < 500 {
		return responseObservation{}, errUpstreamRejected
	}
	if upstream.StatusCode != http.StatusOK {
		return responseObservation{}, errUpstreamFailed
	}
	mediaType, _, err := mime.ParseMediaType(upstream.Header.Get("Content-Type"))
	if err != nil {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	if stream {
		if mediaType != "text/event-stream" {
			return responseObservation{}, errInvalidUpstreamResponse
		}
		return forwardChatSSE(response, upstream.Body, exposeUsage, logicalModel, now)
	}
	if mediaType != "application/json" {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	return forwardChatJSON(response, upstream.Body, logicalModel, now)
}

func forwardChatJSON(
	response http.ResponseWriter,
	body io.Reader,
	logicalModel string,
	now func() time.Time,
) (responseObservation, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maximumJSONResponseBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maximumJSONResponseBytes {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	defer clear(raw)
	document, inputTokens, outputTokens, usageObserved, _, err := rewriteResponseDocument(raw, logicalModel, true, true)
	if err != nil {
		return responseObservation{}, err
	}
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusOK)
	first := now()
	observation := responseObservation{
		Started: true, FirstTokenAt: first,
		InputTokens: inputTokens, OutputTokens: outputTokens, UsageObserved: usageObserved,
	}
	if _, err := response.Write(document); err != nil {
		clear(document)
		return observation, err
	}
	clear(document)
	observation.Completed = true
	return observation, nil
}

func forwardChatSSE(
	response http.ResponseWriter,
	body io.Reader,
	exposeUsage bool,
	logicalModel string,
	now func() time.Time,
) (responseObservation, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maximumSSEEventBytes)
	lines := make([]string, 0, 2)
	eventBytes := 0
	totalBytes := 0
	observation := responseObservation{}
	done := false

	process := func() error {
		if len(lines) == 0 {
			eventBytes = 0
			return nil
		}
		dataLines := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.HasPrefix(line, ":") {
				continue
			}
			if !strings.HasPrefix(line, "data:") {
				return errInvalidUpstreamResponse
			}
			value := strings.TrimPrefix(line, "data:")
			if strings.HasPrefix(value, " ") {
				value = value[1:]
			}
			dataLines = append(dataLines, value)
		}
		lines = lines[:0]
		eventBytes = 0
		if len(dataLines) == 0 {
			return nil
		}
		data := strings.Join(dataLines, "\n")
		if data == "[DONE]" {
			if done {
				return errInvalidUpstreamResponse
			}
			done = true
			return writeSSEData(response, []byte("[DONE]"), &observation, now)
		}
		if done {
			return errInvalidUpstreamResponse
		}
		rewritten, inputTokens, outputTokens, usageObserved, skip, err := rewriteResponseDocument(
			[]byte(data), logicalModel, false, exposeUsage,
		)
		if err != nil {
			return err
		}
		defer clear(rewritten)
		if outputTokens > observation.OutputTokens {
			observation.OutputTokens = outputTokens
		}
		if usageObserved {
			observation.InputTokens = inputTokens
			observation.OutputTokens = outputTokens
			observation.UsageObserved = true
		}
		if skip {
			return nil
		}
		return writeSSEData(response, rewritten, &observation, now)
	}

	for scanner.Scan() {
		line := scanner.Text()
		consumed := len(line) + 1
		totalBytes += consumed
		eventBytes += consumed
		if totalBytes > maximumSSEResponseBytes || eventBytes > maximumSSEEventBytes {
			return observation, errInvalidUpstreamResponse
		}
		if line == "" {
			if err := process(); err != nil {
				return observation, err
			}
			continue
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		return observation, errInvalidUpstreamResponse
	}
	if len(lines) > 0 {
		if err := process(); err != nil {
			return observation, err
		}
	}
	if !done {
		return observation, errInvalidUpstreamResponse
	}
	observation.Completed = true
	return observation, nil
}

func writeSSEData(
	response http.ResponseWriter,
	data []byte,
	observation *responseObservation,
	now func() time.Time,
) error {
	if !observation.Started {
		response.Header().Set("Content-Type", "text/event-stream")
		response.Header().Set("Cache-Control", "no-store")
		response.Header().Set("X-Accel-Buffering", "no")
		response.WriteHeader(http.StatusOK)
		observation.Started = true
		observation.FirstTokenAt = now()
	}
	payload := append(append([]byte("data: "), data...), '\n', '\n')
	defer clear(payload)
	if _, err := response.Write(payload); err != nil {
		return err
	}
	if err := http.NewResponseController(response).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func rewriteResponseDocument(
	raw []byte,
	logicalModel string,
	requireChoices bool,
	exposeUsage bool,
) ([]byte, int64, int64, bool, bool, error) {
	if err := rejectDuplicateJSONKeys(raw); err != nil {
		return nil, 0, 0, false, false, errInvalidUpstreamResponse
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var document map[string]json.RawMessage
	if err := decoder.Decode(&document); err != nil || len(document) == 0 {
		return nil, 0, 0, false, false, errInvalidUpstreamResponse
	}
	if _, exists := document["error"]; exists {
		return nil, 0, 0, false, false, errUpstreamFailed
	}
	choices, choicesExist := document["choices"]
	if requireChoices && !choicesExist {
		return nil, 0, 0, false, false, errInvalidUpstreamResponse
	}
	choicesEmpty := false
	if choicesExist {
		var values []json.RawMessage
		if err := json.Unmarshal(choices, &values); err != nil {
			return nil, 0, 0, false, false, errInvalidUpstreamResponse
		}
		choicesEmpty = len(values) == 0
	}
	model, _ := json.Marshal(logicalModel)
	document["model"] = model
	usage, usageExists := document["usage"]
	inputTokens, outputTokens, observed, err := responseUsageTokens(usage)
	if err != nil {
		return nil, 0, 0, false, false, err
	}
	if !exposeUsage {
		delete(document, "usage")
	}
	rewritten, err := json.Marshal(document)
	if err != nil {
		return nil, 0, 0, false, false, fmt.Errorf("%w: encode response", errInvalidUpstreamResponse)
	}
	skip := !exposeUsage && usageExists && choicesExist && choicesEmpty
	return rewritten, inputTokens, outputTokens, observed, skip, nil
}

func responseUsageTokens(raw json.RawMessage) (int64, int64, bool, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return 0, 0, false, nil
	}
	var usage struct {
		PromptTokens     *int64 `json:"prompt_tokens"`
		CompletionTokens *int64 `json:"completion_tokens"`
	}
	if err := json.Unmarshal(raw, &usage); err != nil {
		return 0, 0, false, errInvalidUpstreamResponse
	}
	if usage.PromptTokens != nil && *usage.PromptTokens < 0 || usage.CompletionTokens != nil && *usage.CompletionTokens < 0 {
		return 0, 0, false, errInvalidUpstreamResponse
	}
	var inputTokens, outputTokens int64
	if usage.PromptTokens != nil {
		inputTokens = *usage.PromptTokens
	}
	if usage.CompletionTokens != nil {
		outputTokens = *usage.CompletionTokens
	}
	if inputTokens > metering.MaximumMeteredTokens || outputTokens > metering.MaximumMeteredTokens {
		return 0, 0, false, errInvalidUpstreamResponse
	}
	if usage.PromptTokens == nil || usage.CompletionTokens == nil {
		return inputTokens, outputTokens, false, nil
	}
	return inputTokens, outputTokens, true, nil
}
