package provider

import (
	"context"
	"testing"
)

func TestRuntimeWindowRequiresServingEvidence(t *testing.T) {
	const models = `{"data":[{"id":"model","max_model_len":8192,"context_length":99999,"meta":{"n_ctx_train":131072}}]}`
	const llamaCard = `{"data":[{"id":"model","meta":{"n_ctx_train":131072}}]}`
	const props = `{"default_generation_settings":{"n_ctx":4096},"total_slots":4,"model_alias":"model"}`
	for _, tc := range []struct {
		name        string
		kind        Kind
		card, props string
		want        int64
	}{
		{"vllm", KindVLLM, models, "", 8192},
		{"sglang", KindSGLang, models, "", 8192},
		{"sglang adapter without limit", KindSGLang, `{"data":[{"id":"model","max_model_len":null,"context_length":8192}]}`, "", 0},
		{"invalid bound", KindVLLM, `{"data":[{"id":"model","max_model_len":2147483648}]}`, "", 0},
		{"generic semantics unknown", KindGenericOpenAI, models, "", 0},
		{"llama single-slot size not total", KindLlamaCPP, llamaCard, props, 4096},
		{"llama no props", KindLlamaCPP, models, "", 0},
		{"llama ambiguous alias", KindLlamaCPP, llamaCard, `{"total_slots":2,"model_alias":"other","default_generation_settings":{"n_ctx":4096}}`, 0},
		{"llama duplicate field", KindLlamaCPP, llamaCard, `{"total_slots":2,"default_generation_settings":{"n_ctx":4096,"n_ctx":32768}}`, 0},
		{"llama router", KindLlamaCPP, `{"data":[{"id":"model"},{"id":"other"}]}`, props, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fakeWith(modelsPath, 200, []byte(tc.card))
			if tc.props != "" {
				client.results[propsPath] = fakeResult{response: HTTPResponse{StatusCode: 200, Body: []byte(tc.props)}}
			}
			adapter, _ := AdapterFor(tc.kind)
			got, err := adapter.DiscoverModels(context.Background(), client)
			if err != nil || !got.Complete || len(got.Models) == 0 {
				t.Fatalf("discovery = %+v, %v", got, err)
			}
			for _, model := range got.Models {
				if model.RuntimeContextWindow != tc.want {
					t.Fatalf("runtime window = %d, want %d", model.RuntimeContextWindow, tc.want)
				}
			}
		})
	}
}
