package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Optional native metadata has its own deadline. A slow exporter must not
// consume the entire probe budget or hide a healthy OpenAI model listing.
func discoverSingleCapacity(ctx context.Context, client ProbeClient, kind Kind) (Discovery, error) {
	list, err := discoverModels(ctx, client, kind)
	if err != nil || len(list.Models) != 1 {
		return list, err
	}
	optional, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	model := &list.Models[0]
	switch kind {
	case KindVLLM:
		result, err := probe(optional, client, "/metrics", MaxModelsBodyBytes)
		if err == nil && result.StatusCode == 200 {
			model.ReportedConcurrency = vllmCapacity(result.Body, model.ID)
		}
	case KindSGLang:
		result, err := probe(optional, client, "/v1/loads", MaxModelsBodyBytes)
		if err != nil {
			break
		}
		if result.StatusCode == 200 {
			model.ReportedConcurrency = sglangLoadCapacity(result.Body)
			if model.ReportedConcurrency > 0 {
				break
			}
		} else if result.StatusCode != 404 && result.StatusCode != 405 {
			break
		}
		result, err = probe(optional, client, "/server_info", MaxModelsBodyBytes)
		if err == nil && (result.StatusCode == 404 || result.StatusCode == 405) {
			result, err = probe(optional, client, "/get_server_info", MaxModelsBodyBytes)
		}
		if err == nil && result.StatusCode == 200 {
			model.ReportedConcurrency = sglangCapacity(result.Body, model.ID)
		}
	}
	if err := probeContextError(ctx); err != nil {
		return Discovery{}, err
	}
	return list, nil
}

// Tokenize complete labels so quoted text inside another label can never be
// mistaken for a capacity. The sample value of an info metric is always 1.
var metricLabel = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"`)

func vllmCapacity(body []byte, model string) int {
	const prefix = "vllm:cache_config_info{"
	capacity := 0
	for raw := range bytes.Lines(body) {
		if !bytes.HasPrefix(raw, []byte(prefix)) {
			continue
		}
		line := strings.TrimSpace(string(raw[len(prefix):]))
		var estimate float64
		for {
			label := metricLabel.FindStringSubmatch(line)
			if label == nil {
				return 0
			}
			switch label[1] {
			case "kv_cache_max_concurrency":
				if estimate != 0 {
					return 0
				}
				n, err := strconv.ParseFloat(label[2], 64)
				if err != nil || n <= 0 || math.IsNaN(n) || math.IsInf(n, 0) {
					return 0
				}
				estimate = n
			case "model_name":
				name, err := strconv.Unquote(`"` + label[2] + `"`)
				if err != nil || name != model {
					return 0
				}
			}
			line = strings.TrimSpace(line[len(label[0]):])
			if strings.HasPrefix(line, "}") {
				break
			}
			if !strings.HasPrefix(line, ",") {
				return 0
			}
			line = strings.TrimSpace(line[1:])
		}
		fields := strings.Fields(line[1:])
		if len(fields) < 1 || len(fields) > 2 || estimate == 0 {
			return 0
		}
		sample, err := strconv.ParseFloat(fields[0], 64)
		if err != nil || sample != 1 {
			return 0
		}
		slots := max(1, int(min(estimate, 1024)))
		if capacity == 0 || slots < capacity {
			capacity = slots
		}
	}
	return capacity
}

func sglangLoadCapacity(body []byte) int {
	var doc struct {
		Loads []struct {
			Rank  *int `json:"dp_rank"`
			Limit int  `json:"max_running_requests"`
		}
	}
	if validateStrictJSON(body) != nil || json.Unmarshal(body, &doc) != nil {
		return 0
	}
	minimum := 0
	seen := make(map[int]bool)
	for _, rank := range doc.Loads {
		if rank.Rank == nil || *rank.Rank < 0 || seen[*rank.Rank] || rank.Limit <= 0 {
			return 0
		}
		seen[*rank.Rank] = true
		if minimum == 0 || rank.Limit < minimum {
			minimum = rank.Limit
		}
	}
	return min(minimum, 1024)
}

func sglangCapacity(body []byte, model string) int {
	obj, ok := decodeObject(body)
	if !ok {
		return 0
	}
	if name, exists := obj["served_model_name"]; exists {
		var served string
		if json.Unmarshal(name, &served) != nil || served != model {
			return 0
		}
	}
	if size, exists := obj["dp_size"]; exists && string(size) != "1" {
		return 0
	}
	n, ok := positiveBoundedInteger(obj["max_running_requests"], math.MaxInt32)
	if !ok {
		return 0
	}
	return int(min(n, 1024))
}

// These adapters are selected explicitly. Generic OpenAI credentials never
// visit native management endpoints during model discovery.
type nativeCatalogAdapter struct {
	genericOpenAIAdapter
	kind Kind
}

func (a nativeCatalogAdapter) Kind() Kind { return a.kind }

func (a nativeCatalogAdapter) DiscoverModels(ctx context.Context, client ProbeClient) (Discovery, error) {
	list, err := discoverModels(ctx, client, a.kind)
	if err != nil || len(list.Models) == 0 {
		return list, err
	}
	path := "/api/v1/models"
	if a.kind == KindOllama {
		path = "/api/ps"
	}
	optional, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	res, err := probe(optional, client, path, MaxModelsBodyBytes)
	if err := probeContextError(ctx); err != nil {
		return Discovery{}, err
	}
	if err != nil || res.StatusCode != 200 || validateStrictJSON(res.Body) != nil {
		return list, nil
	}

	type instance struct {
		ID     string
		Config struct {
			Context  int64 `json:"context_length"`
			Parallel int64 `json:"parallel"`
		}
	}
	var doc struct {
		Models []struct {
			Type, Name, Model, Key string
			Context                int64      `json:"context_length"`
			Loaded                 []instance `json:"loaded_instances"`
		}
	}
	if json.Unmarshal(res.Body, &doc) != nil {
		return list, nil
	}
	type limits struct {
		window int64
		slots  int
	}
	found := make(map[string]limits)
	add := func(id string, window, slots int64) {
		if id == "" {
			return
		}
		if _, ambiguous := found[id]; ambiguous {
			found[id] = limits{}
			return
		}
		if window < 1 || window > math.MaxInt32 {
			window = 0
		}
		if slots < 1 || slots > math.MaxInt32 {
			slots = 0
		}
		found[id] = limits{window, int(min(slots, 1024))}
	}
	for _, entry := range doc.Models {
		if a.kind == KindOllama {
			if entry.Model == entry.Name || entry.Model == "" {
				add(entry.Name, entry.Context, 0)
			}
			continue
		}
		if entry.Type != "llm" {
			continue
		}
		for _, inst := range entry.Loaded {
			add(inst.ID, inst.Config.Context, inst.Config.Parallel)
			if len(entry.Loaded) == 1 && entry.Key != inst.ID && inst.ID != "" {
				add(entry.Key, inst.Config.Context, inst.Config.Parallel)
			}
		}
	}
	for i, m := range list.Models {
		list.Models[i].RuntimeContextWindow = found[m.ID].window
		list.Models[i].ReportedConcurrency = found[m.ID].slots
	}
	return list, nil
}
