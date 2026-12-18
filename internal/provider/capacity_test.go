package provider

import (
	"context"
	"testing"
)

func TestCapacityMetricCountsWholeSequencesOnly(t *testing.T) {
	const first = `vllm:cache_config_info{engine="0",kv_cache_max_concurrency="12.41988950276243"} 1.0`
	const second = `vllm:cache_config_info{engine="1",kv_cache_max_concurrency="8.99"} 1.0`
	for _, tc := range []struct {
		body string
		want int
	}{
		{`vllm:cache_config_info{kv_cache_max_concurrency="23.3750598143363"} 1.0`, 23},
		{first, 12}, {first + "\n" + second, 8},
		{`vllm:cache_config_info{other="kv_cache_max_concurrency=\"999\""} 1`, 0},
		{`vllm:cache_config_info{kv_cache_max_concurrency="9",model_name="other"} 1`, 0},
		{`vllm:cache_config_info{kv_cache_max_concurrency="Inf"} 1`, 0},
		{`vllm:cache_config_info{kv_cache_max_concurrency="1200"} 1`, 1024},
		{first + "\n" + `vllm:cache_config_info{engine="1",kv_cache_max_concurrency="None"} 1`, 0},
		{`vllm:num_requests_running 12`, 0},
	} {
		if got := vllmCapacity([]byte(tc.body), "model"); got != tc.want {
			t.Errorf("capacity %d, want %d for %q", got, tc.want, tc.body)
		}
	}
}

func TestNativeCapacityAndContextRequireMatchedLoadedModels(t *testing.T) {
	const list = `{"data":[{"id":"served"},{"id":"unloaded"}]}`
	for _, tc := range []struct {
		kind       Kind
		path, body string
		window     int64
		slots      int
	}{
		{KindLMStudio, "/api/v1/models", `{"models":[{"type":"llm","key":"k","loaded_instances":[{"id":"served","config":{"parallel":4,"context_length":8192}}]},{"type":"llm","key":"unloaded","max_context_length":99999,"loaded_instances":[]}]}`, 8192, 4},
		{KindLMStudio, "/api/v1/models", `{"models":[{"type":"llm","key":"served","loaded_instances":[{"id":"a","config":{"parallel":4}},{"id":"b","config":{"parallel":8}}]}]}`, 0, 0},
		{KindOllama, "/api/ps", `{"models":[{"name":"served","model":"served","context_length":4096,"parallel":77}]}`, 4096, 0},
	} {
		client := fakeWith(modelsPath, 200, []byte(list))
		client.results[tc.path] = fakeResult{response: HTTPResponse{StatusCode: 200, Body: []byte(tc.body)}}
		a, _ := AdapterFor(tc.kind)
		got, err := a.DiscoverModels(context.Background(), client)
		if err != nil || len(got.Models) != 2 || got.Models[0].ReportedConcurrency != tc.slots || got.Models[0].RuntimeContextWindow != tc.window || got.Models[1].ReportedConcurrency != 0 || got.Models[1].RuntimeContextWindow != 0 {
			t.Fatalf("%s discovery %+v %v", tc.kind, got, err)
		}
	}
}

func TestSGLangUsesRunningLimitAcrossRanks(t *testing.T) {
	for _, tc := range []struct {
		path, body string
		want       int
	}{
		{"/v1/loads", `{"loads":[{"dp_rank":0,"max_running_requests":64,"num_running_reqs":2},{"dp_rank":1,"max_running_requests":16}]}`, 16},
		{"/v1/loads", `{"loads":[{"dp_rank":0,"num_running_reqs":8}]}`, 0},
		{"/server_info", `{"served_model_name":"m","dp_size":1,"max_running_requests":32}`, 32},
		{"/get_server_info", `{"max_running_requests":12}`, 12},
		{"/server_info", `{"served_model_name":"other","max_running_requests":32}`, 0},
		{"/server_info", `{"dp_size":2,"max_running_requests":32}`, 0},
	} {
		client := fakeWith(modelsPath, 200, []byte(`{"data":[{"id":"m"}]}`))
		client.results[tc.path] = fakeResult{response: HTTPResponse{StatusCode: 200, Body: []byte(tc.body)}}
		got, err := NewSGLangAdapter().DiscoverModels(context.Background(), client)
		if err != nil || got.Models[0].ReportedConcurrency != tc.want {
			t.Errorf("%s %+v %v", tc.body, got, err)
		}
	}
}
