package provider

import (
	"context"
	"testing"
)

// Synthetic, content-free fixture matching SGLang v0.4.9.post6 http_server.py
// get_model_info and the current /model_info contract. No GPU execution implied.
const sglangInfo = `{"model_path":"fixture-model","tokenizer_path":"fixture-model","is_generation":true,"preferred_sampling_params":null}`

func TestSGLangCurrentAndLegacyDetection(t *testing.T) {
	for _, path := range []string{modelInfoPath, legacyModelInfoPath} {
		t.Run(path, func(t *testing.T) {
			client := fakeWith(path, 200, []byte(sglangInfo))
			got, err := AutoDetect(context.Background(), client)
			if err != nil || got.Provider != KindSGLang || !got.Matched || got.Confidence != ConfidenceHigh {
				t.Fatalf("detection = %+v, %v", got, err)
			}
			count := 1
			if path == legacyModelInfoPath {
				count = 2
			}
			if len(client.observedCalls()) != count {
				t.Fatal("continued after SGLang match")
			}
		})
	}
	for _, body := range []string{`{}`, `{"model_path":"m","tokenizer_path":"t","is_generation":null,"preferred_sampling_params":null}`, `{"model_path":"m","model_path":"n","tokenizer_path":"t","is_generation":true,"preferred_sampling_params":null}`, `{"model_path":"m","tokenizer_path":"t","is_generation":true,"preferred_sampling_params":[]}`} {
		if validSGLangModelInfo([]byte(body)) {
			t.Fatal("accepted malformed fingerprint")
		}
	}
}

func TestSGLangStatusAndHealthFallback(t *testing.T) {
	for _, status := range []int{401, 403, 429, 500, 503} {
		client := fakeWith(modelInfoPath, status, nil)
		if _, err := AutoDetect(context.Background(), client); err == nil || len(client.observedCalls()) != 1 {
			t.Fatalf("status %d must stop detection", status)
		}
	}
	for _, path := range []string{readyPath, healthPath} {
		client := fakeWith(path, 200, nil)
		got, err := NewSGLangAdapter().CheckHealth(context.Background(), client)
		if err != nil {
			t.Fatal(err)
		}
		assertObservation(t, got, HealthSuccess, ReasonProbeOK)
	}
	client := fakeWith(readyPath, 503, nil)
	got, err := NewSGLangAdapter().CheckHealth(context.Background(), client)
	if err != nil || got.Signal == HealthSuccess || len(client.observedCalls()) != 1 {
		t.Fatalf("readiness failed open: %+v %v", got, err)
	}
}
