package provider

import "testing"

func TestVLLMRequestLoad(t *testing.T) {
	const pair = `vllm:num_requests_running{engine="0",model_name="m"} 3.0
vllm:num_requests_waiting{model_name="m",engine="0"} 2
`
	const more = `# TYPE vllm:num_requests_waiting gauge
vllm:num_requests_waiting_by_reason{engine="1",reason="capacity"} 8
vllm:num_requests_waiting{model_name="m",engine="1"} 1
vllm:num_requests_running{model_name="m",engine="1"} 4
`
	for _, tc := range []struct {
		body string
		want RequestLoad
	}{
		{pair + more, RequestLoad{7, 3}},
		{"vllm:num_requests_running 0\nvllm:num_requests_waiting 0", RequestLoad{}},
	} {
		if got, ok := parseVLLMLoad([]byte(tc.body)); !ok || got != tc.want {
			t.Fatalf("got %+v (%v), want %+v", got, ok, tc.want)
		}
	}
	for _, body := range []string{
		"", pair + pair, pair + "vllm:num_requests_waiting 4",
		"vllm:num_requests_running 1",
		"vllm:num_requests_running -1\nvllm:num_requests_waiting 2",
		"vllm:num_requests_running 1.5\nvllm:num_requests_waiting 2",
		"vllm:num_requests_running NaN\nvllm:num_requests_waiting 2",
		"vllm:num_requests_running 1\nvllm:num_requests_waiting +Inf",
		`vllm:num_requests_running{engine="0"} 2
vllm:num_requests_waiting{engine="1"} 0`,
		`vllm:num_requests_running{model_name="m"} 2
vllm:num_requests_waiting{model_name="m2"} 0`,
	} {
		if _, ok := parseVLLMLoad([]byte(body)); ok {
			t.Errorf("accepted invalid gauges %q", body)
		}
	}
}
