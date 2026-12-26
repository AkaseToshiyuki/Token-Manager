package inference

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var errStreamRead = fmt.Errorf("%w: interrupted SSE read", errInvalidUpstreamResponse)
var errStreamDone = errors.New("end of Chat SSE")

// A complete [DONE] event ends the model stream independently of HTTP EOF.
// Let the failover gate inspect the marker before accepting an empty reply.
func readChatEvents(r io.Reader, consume func([]byte) error) error {
	seen := false
	err := readDataEvents(r, func(data []byte) error {
		if bytes.Equal(data, []byte("[DONE]")) {
			if !seen {
				return errEmptyUpstream
			}
			return errStreamDone
		}
		seen = true
		return consume(data)
	})
	switch err {
	case errStreamDone:
		return nil
	case nil:
		return errInvalidUpstreamResponse
	default:
		return err
	}
}

// Each payload is borrowed until consume returns. Reuse a small buffer
// per request (not a global pool containing previous clients' tokens).
func readDataEvents(r io.Reader, consume func([]byte) error) error {
	if stream, ok := r.(failoverStream); ok {
		return stream.readEvents(consume)
	}
	return scanDataEvents(r, consume)
}

func scanDataEvents(r io.Reader, consume func([]byte) error) error {
	reader := bufio.NewReaderSize(r, 4096)
	var partial, data []byte
	haveData := false
	total, event := 0, 0
	for {
		line, err := reader.ReadSlice('\n')
		event += len(line)
		total += len(line)
		if event > maximumSSEEventBytes || total > maximumSSEResponseBytes {
			return errInvalidUpstreamResponse
		}
		if err == bufio.ErrBufferFull {
			partial = append(partial, line...)
			continue
		}
		if err != nil && err != io.EOF {
			return errStreamRead
		}
		if len(partial) > 0 {
			partial = append(partial, line...)
			line = partial
			partial = partial[:0]
		}
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		switch {
		case len(line) == 0:
			if haveData {
				if e := consume(data); e != nil {
					return e
				}
				haveData = false
				data = data[:0]
			}
			event = 0
		case line[0] == ':':
		case bytes.HasPrefix(line, []byte("data:")):
			if haveData {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(line[5:], []byte(" "))...)
			haveData = true
		default:
			return errInvalidUpstreamResponse
		}
		if err == io.EOF {
			if haveData {
				return consume(data)
			}
			return nil
		}
	}
}

// Small SSE documents normally contain only a few ASCII field names.
// Let encoding/json check syntax. Inspect keys in-place; use the existing
// general parser for escaped names, wide objects or deep documents.
func uniqueWireJSON(raw []byte) error {
	return inspectWireJSON(raw, nil)
}

// Offsets into the validated input for ordinary SSE choice frames. Other
// shapes (including usage and error frames) use the full response rewriter.
type deltaOffsets struct {
	modelStart, modelEnd     int
	choicesStart, choicesEnd int
	fallback                 bool
}

func inspectWireJSON(raw []byte, delta *deltaOffsets) error {
	if !json.Valid(raw) {
		return errInvalidUpstreamResponse
	}
	type keys struct {
		items [8][]byte
		n     int
	}
	var scope [8]keys
	depth := 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '{', '[':
			if depth == len(scope) {
				if delta != nil {
					delta.fallback = true
				}
				return rejectDuplicateJSONKeys(raw)
			}
			scope[depth].n = 0
			depth++
		case '}', ']':
			if delta != nil && depth == 2 && raw[i] == ']' && delta.choicesStart > 0 && delta.choicesEnd == 0 {
				delta.choicesEnd = i + 1
			}
			depth--
		case '"':
			start := i + 1
			escaped := false
			i++
			for raw[i] != '"' {
				if raw[i] == '\\' {
					escaped = true
					i++
				}
				i++
			}
			end := i
			if delta != nil && delta.modelStart == start-1 && delta.modelStart > 0 {
				delta.modelEnd = end + 1
			}
			j := i + 1
			for j < len(raw) && raw[j] <= 0x20 {
				j++
			}
			if j == len(raw) || raw[j] != ':' {
				continue
			}
			k := &scope[depth-1]
			if escaped || k.n == len(k.items) {
				if delta != nil {
					delta.fallback = true
				}
				return rejectDuplicateJSONKeys(raw)
			}
			key := raw[start:end]
			if delta != nil && depth == 1 {
				value := j + 1
				for raw[value] <= 0x20 {
					value++
				}
				switch string(key) {
				case "model":
					if raw[value] == '"' {
						delta.modelStart = value
					}
				case "choices":
					if raw[value] == '[' {
						delta.choicesStart = value
					}
				case "usage", "error":
					delta.fallback = true
				}
			}
			for _, other := range k.items[:k.n] {
				if bytes.Equal(key, other) {
					return errInvalidUpstreamResponse
				}
			}
			k.items[k.n] = key
			k.n++
		}
	}
	return nil
}
