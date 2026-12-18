package provider

import (
	"bytes"
	"context"
	"math"
	"strconv"
	"strings"
	"time"
)

// RequestLoad is an instantaneous observation, independent of capacity.
type RequestLoad struct {
	Running, Waiting int
}

// VLLMLoad is optional. The health check has already completed.
func VLLMLoad(ctx context.Context, client ProbeClient) (RequestLoad, bool) {
	optional, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	response, err := probe(optional, client, "/metrics", MaxModelsBodyBytes)
	if err != nil || response.StatusCode != 200 {
		return RequestLoad{}, false
	}
	return parseVLLMLoad(response.Body)
}

func parseVLLMLoad(body []byte) (RequestLoad, bool) {
	const prefix = "vllm:num_requests_"
	// Only combine complete pairs for the same model and engine. In
	// particular, waiting_by_reason must not be counted a second time.
	engines := make(map[string]uint8)
	var total RequestLoad
	var model string
	for raw := range bytes.Lines(body) {
		if !bytes.HasPrefix(raw, []byte(prefix)) {
			continue
		}
		line := strings.TrimSpace(string(raw[len(prefix):]))
		end := strings.IndexAny(line, "{ \t")
		if end < 0 {
			continue
		}
		var bit uint8
		var counter *int
		switch line[:end] {
		case "running":
			bit, counter = 1, &total.Running
		case "waiting":
			bit, counter = 2, &total.Waiting
		default:
			continue
		}
		name, engine, count, ok := parseLoadGauge(line[end:])
		if !ok || engines[engine]&bit != 0 || (len(engines) > 0 && name != model) || count > math.MaxInt32-*counter {
			return RequestLoad{}, false
		}
		model = name
		engines[engine] |= bit
		*counter += count
	}
	for engine, pair := range engines {
		if pair != 3 || (engine == "" && len(engines) > 1) {
			return RequestLoad{}, false
		}
	}
	return total, len(engines) > 0
}

func parseLoadGauge(line string) (model, engine string, count int, ok bool) {
	if strings.HasPrefix(line, "{") {
		line = strings.TrimSpace(line[1:])
		for {
			label := metricLabel.FindStringSubmatch(line)
			if label == nil || label[2] == "" {
				return "", "", 0, false
			}
			switch label[1] {
			case "engine":
				if engine != "" {
					return "", "", 0, false
				}
				engine = label[2]
			case "model_name":
				if model != "" {
					return "", "", 0, false
				}
				model = label[2]
			}
			line = strings.TrimSpace(line[len(label[0]):])
			if strings.HasPrefix(line, "}") {
				line = line[1:]
				break
			}
			if !strings.HasPrefix(line, ",") {
				return "", "", 0, false
			}
			line = strings.TrimSpace(line[1:])
		}
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(line), 64)
	if err != nil || value < 0 || value > math.MaxInt32 || math.Trunc(value) != value {
		return "", "", 0, false
	}
	return model, engine, int(value), true
}
