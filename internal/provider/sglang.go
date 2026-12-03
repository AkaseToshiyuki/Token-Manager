package provider

import (
	"context"
	"encoding/json"
)

const modelInfoPath = "/model_info"
const legacyModelInfoPath = "/get_model_info"
const readyPath = "/ready"

type sglangAdapter struct{}

func NewSGLangAdapter() Adapter  { return sglangAdapter{} }
func (sglangAdapter) Kind() Kind { return KindSGLang }

func (sglangAdapter) Fingerprint(ctx context.Context, client ProbeClient) (Detection, error) {
	response, err := probe(ctx, client, modelInfoPath, MaxFingerprintBodyBytes)
	if err == nil && (response.StatusCode == 404 || response.StatusCode == 405) {
		response, err = probe(ctx, client, legacyModelInfoPath, MaxFingerprintBodyBytes)
	}
	if err != nil {
		return Detection{}, err
	}
	if err := fingerprintStatusError(response.StatusCode); err != nil {
		return Detection{}, err
	}
	if response.StatusCode != 200 || !validSGLangModelInfo(response.Body) {
		return Detection{Provider: KindSGLang}, nil
	}
	return Detection{Matched: true, Provider: KindSGLang, Confidence: ConfidenceHigh,
		Source: EvidenceModelInfoEndpoint, Code: EvidenceSGLangModelInfoJSON,
		Summary: "SGLang model information contract matched"}, nil
}

func validSGLangModelInfo(body []byte) bool {
	object, ok := decodeObject(body)
	if !ok {
		return false
	}
	for _, field := range []string{"model_path", "tokenizer_path"} {
		var value string
		if firstNonSpace(object[field]) != '"' || json.Unmarshal(object[field], &value) != nil || len(value) < 1 || len(value) > 4096 {
			return false
		}
	}
	var generation bool
	if string(object["is_generation"]) != "true" && string(object["is_generation"]) != "false" {
		return false
	}
	if json.Unmarshal(object["is_generation"], &generation) != nil {
		return false
	}
	params, exists := object["preferred_sampling_params"]
	return exists && (string(params) == "null" || firstNonSpace(params) == '{')
}

func (sglangAdapter) CheckHealth(ctx context.Context, client ProbeClient) (HealthObservation, error) {
	response, err := probeForHealth(ctx, client, readyPath, MaxFingerprintBodyBytes)
	if err == nil && response != nil && (response.StatusCode == 404 || response.StatusCode == 405) {
		response, err = probeForHealth(ctx, client, healthPath, MaxFingerprintBodyBytes)
	}
	if err != nil || response == nil {
		return observationFromProbeError(ctx, err)
	}
	if classified, done := classifyCommonStatus(response.StatusCode, KindSGLang); done {
		return classified, nil
	}
	if response.StatusCode == 200 {
		return successObservation(), nil
	}
	return hardObservation(ReasonUnexpectedStatus), nil
}

func (sglangAdapter) DiscoverModels(ctx context.Context, client ProbeClient) (Discovery, error) {
	return discoverSingleCapacity(ctx, client, KindSGLang)
}
