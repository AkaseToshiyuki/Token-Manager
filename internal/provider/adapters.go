package provider

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
)

const (
	versionPath = "/version"
	propsPath   = "/props"
	healthPath  = "/health"
	modelsPath  = "/v1/models"
)

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[A-Za-z][0-9A-Za-z]*)?(?:\.[0-9A-Za-z]+)*(?:[-+][0-9A-Za-z._-]+)?$`)

type vllmAdapter struct{}
type llamaCPPAdapter struct{}
type genericOpenAIAdapter struct{}

func NewVLLMAdapter() Adapter          { return vllmAdapter{} }
func NewLlamaCPPAdapter() Adapter      { return llamaCPPAdapter{} }
func NewGenericOpenAIAdapter() Adapter { return genericOpenAIAdapter{} }

func AdapterFor(kind Kind) (Adapter, bool) {
	switch kind {
	case KindVLLM:
		return NewVLLMAdapter(), true
	case KindSGLang:
		return NewSGLangAdapter(), true
	case KindLlamaCPP:
		return NewLlamaCPPAdapter(), true
	case KindLMStudio, KindOllama:
		return nativeCatalogAdapter{kind: kind}, true
	case KindGenericOpenAI:
		return NewGenericOpenAIAdapter(), true
	default:
		return nil, false
	}
}

func (vllmAdapter) Kind() Kind          { return KindVLLM }
func (llamaCPPAdapter) Kind() Kind      { return KindLlamaCPP }
func (genericOpenAIAdapter) Kind() Kind { return KindGenericOpenAI }

func (vllmAdapter) Fingerprint(ctx context.Context, client ProbeClient) (Detection, error) {
	response, err := probe(ctx, client, versionPath, MaxFingerprintBodyBytes)
	if err != nil {
		return Detection{}, err
	}
	if err := fingerprintStatusError(response.StatusCode); err != nil {
		return Detection{}, err
	}
	if response.StatusCode != 200 || !validVLLMVersion(response.Body) {
		return Detection{Provider: KindVLLM}, nil
	}
	return Detection{
		Matched:    true,
		Provider:   KindVLLM,
		Confidence: ConfidenceHigh,
		Source:     EvidenceVersionEndpoint,
		Code:       EvidenceVLLMVersionJSON,
		Summary:    "vLLM version contract matched",
	}, nil
}

func (llamaCPPAdapter) Fingerprint(ctx context.Context, client ProbeClient) (Detection, error) {
	response, err := probe(ctx, client, propsPath, MaxFingerprintBodyBytes)
	if err != nil {
		return Detection{}, err
	}
	if err := fingerprintStatusError(response.StatusCode); err != nil {
		return Detection{}, err
	}
	if response.StatusCode != 200 || !validLlamaProps(response.Body) {
		return Detection{Provider: KindLlamaCPP}, nil
	}
	return Detection{
		Matched:    true,
		Provider:   KindLlamaCPP,
		Confidence: ConfidenceHigh,
		Source:     EvidencePropsEndpoint,
		Code:       EvidenceLlamaPropsJSON,
		Summary:    "llama.cpp properties contract matched",
	}, nil
}

func (genericOpenAIAdapter) Fingerprint(ctx context.Context, client ProbeClient) (Detection, error) {
	response, err := probe(ctx, client, modelsPath, MaxModelsBodyBytes)
	if err != nil {
		return Detection{}, err
	}
	if err := fingerprintStatusError(response.StatusCode); err != nil {
		return Detection{}, err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return Detection{Provider: KindGenericOpenAI}, nil
	}
	if _, err := parseModels(response.Body); err != nil {
		return Detection{Provider: KindGenericOpenAI}, nil
	}
	return Detection{
		Matched:    true,
		Provider:   KindGenericOpenAI,
		Confidence: ConfidenceLow,
		Source:     EvidenceModelsEndpoint,
		Code:       EvidenceOpenAIModels,
		Summary:    "OpenAI models contract matched",
	}, nil
}

func validVLLMVersion(document []byte) bool {
	object, ok := decodeObject(document)
	if !ok {
		return false
	}
	versionDocument, exists := object["version"]
	if !exists || firstNonSpace(versionDocument) != '"' {
		return false
	}
	var version string
	if json.Unmarshal(versionDocument, &version) != nil || len(version) == 0 || len(version) > 128 {
		return false
	}
	return versionPattern.MatchString(version)
}

func validLlamaProps(document []byte) bool {
	object, ok := decodeObject(document)
	if !ok {
		return false
	}
	if string(object["role"]) == `"router"` {
		// Router /props contains dummy generation settings, not an active slot.
		// Match the native router contract without storing its model paths or UI config.
		var settings map[string]json.RawMessage
		var maxInstances *int64 // zero means unlimited; null is not a number
		autoload := string(object["models_autoload"])
		return json.Unmarshal(object["max_instances"], &maxInstances) == nil &&
			maxInstances != nil && *maxInstances >= 0 && *maxInstances <= (1<<31)-1 &&
			(autoload == "true" || autoload == "false") &&
			json.Unmarshal(object["default_generation_settings"], &settings) == nil &&
			string(settings["n_ctx"]) == "0"
	}
	return llamaModelSlotContext(object, "") > 0
}

func llamaSlotContext(document []byte, modelID string) int64 {
	object, ok := decodeObject(document)
	if !ok || string(object["role"]) == `"router"` {
		return 0
	}
	return llamaModelSlotContext(object, modelID)
}

func llamaModelSlotContext(object map[string]json.RawMessage, modelID string) int64 {
	totalSlots, ok := positiveBoundedInteger(object["total_slots"], 1_000_000)
	if !ok || totalSlots < 1 {
		return 0
	}
	if alias, exists := object["model_alias"]; exists && modelID != "" {
		var name string
		if json.Unmarshal(alias, &name) != nil || name != modelID {
			return 0
		}
	}
	settings, ok := object["default_generation_settings"]
	if !ok || firstNonSpace(settings) != '{' {
		return 0
	}
	var settingsObject map[string]json.RawMessage
	if json.Unmarshal(settings, &settingsObject) != nil || settingsObject == nil {
		return 0
	}
	nCtx, ok := positiveBoundedInteger(settingsObject["n_ctx"], (1<<31)-1)
	if !ok {
		return 0
	}
	return nCtx // Already slot_n_ctx in llama.cpp; do not divide by total_slots.
}

func positiveBoundedInteger(document json.RawMessage, maximum int64) (int64, bool) {
	if len(document) == 0 {
		return 0, false
	}
	var value int64
	if json.Unmarshal(document, &value) != nil {
		return 0, false
	}
	return value, value >= 0 && value <= maximum
}

func (vllmAdapter) CheckHealth(ctx context.Context, client ProbeClient) (HealthObservation, error) {
	response, err := probeForHealth(ctx, client, healthPath, MaxFingerprintBodyBytes)
	if err != nil || response == nil {
		return observationFromProbeError(ctx, err)
	}
	if classified, done := classifyCommonStatus(response.StatusCode, KindVLLM); done {
		return classified, nil
	}
	if response.StatusCode >= 200 && response.StatusCode <= 299 {
		return successObservation(), nil
	}
	return hardObservation(ReasonUnexpectedStatus), nil
}

func (llamaCPPAdapter) CheckHealth(ctx context.Context, client ProbeClient) (HealthObservation, error) {
	response, err := probeForHealth(ctx, client, healthPath, MaxFingerprintBodyBytes)
	if err != nil || response == nil {
		return observationFromProbeError(ctx, err)
	}
	if classified, done := classifyCommonStatus(response.StatusCode, KindLlamaCPP); done {
		return classified, nil
	}
	if response.StatusCode != 200 {
		return hardObservation(ReasonUnexpectedStatus), nil
	}
	object, ok := decodeObject(response.Body)
	if !ok {
		return hardObservation(ReasonInvalidResponse), nil
	}
	var status string
	statusDocument, exists := object["status"]
	if !exists || json.Unmarshal(statusDocument, &status) != nil || status != "ok" {
		return hardObservation(ReasonInvalidResponse), nil
	}
	return successObservation(), nil
}

func (genericOpenAIAdapter) CheckHealth(ctx context.Context, client ProbeClient) (HealthObservation, error) {
	response, err := probeForHealth(ctx, client, modelsPath, MaxModelsBodyBytes)
	if err != nil || response == nil {
		return observationFromProbeError(ctx, err)
	}
	if classified, done := classifyCommonStatus(response.StatusCode, KindGenericOpenAI); done {
		return classified, nil
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return hardObservation(ReasonUnexpectedStatus), nil
	}
	if _, err := parseModels(response.Body); err != nil {
		return hardObservation(ReasonInvalidResponse), nil
	}
	return successObservation(), nil
}

func (adapter vllmAdapter) DiscoverModels(ctx context.Context, client ProbeClient) (Discovery, error) {
	return discoverSingleCapacity(ctx, client, adapter.Kind())
}

func (adapter llamaCPPAdapter) DiscoverModels(ctx context.Context, client ProbeClient) (Discovery, error) {
	list, err := discoverModels(ctx, client, adapter.Kind())
	if err != nil || len(list.Models) != 1 {
		return list, err // A router's global properties cannot describe multiple models.
	}
	props, err := probe(ctx, client, propsPath, MaxFingerprintBodyBytes)
	if contextErr := probeContextError(ctx); contextErr != nil {
		return Discovery{}, contextErr
	}
	if err == nil && props.StatusCode == 200 {
		model := &list.Models[0]
		model.RuntimeContextWindow = llamaSlotContext(props.Body, model.ID)
		if model.RuntimeContextWindow > 0 {
			object, _ := decodeObject(props.Body)
			slots, _ := positiveBoundedInteger(object["total_slots"], 1_000_000)
			model.ReportedConcurrency = int(min(slots, 1024))
			var caps struct {
				Levels []string `json:"reasoning_effort_levels"`
			}
			if json.Unmarshal(object["chat_template_caps"], &caps) == nil && len(caps.Levels) <= 10 {
				for _, level := range caps.Levels {
					switch level {
					case "none", "minimal", "low", "medium", "high", "xhigh", "max":
						model.ReasoningLevels = append(model.ReasoningLevels, level)
					}
				}
			}
		}
	}
	return list, nil // Optional properties must not hide an otherwise available model.
}

func (adapter genericOpenAIAdapter) DiscoverModels(ctx context.Context, client ProbeClient) (Discovery, error) {
	return discoverModels(ctx, client, adapter.Kind())
}

func discoverModels(ctx context.Context, client ProbeClient, kind Kind) (Discovery, error) {
	response, err := probe(ctx, client, modelsPath, MaxModelsBodyBytes)
	if err != nil {
		return Discovery{}, err
	}
	switch {
	case response.StatusCode == 401 || response.StatusCode == 403:
		return Discovery{}, newError(CodeAuthenticationFailed)
	case response.StatusCode == 429:
		return Discovery{}, newError(CodeOverloaded)
	case response.StatusCode < 200 || response.StatusCode > 299:
		return Discovery{}, newError(CodeUnexpectedStatus)
	}
	return parseModelListing(response.Body, kind)
}

func probe(ctx context.Context, client ProbeClient, path string, bodyLimit int64) (HTTPResponse, error) {
	if client == nil || ctx == nil {
		return HTTPResponse{}, newError(CodeProbeFailed)
	}
	if err := probeContextError(ctx); err != nil {
		return HTTPResponse{}, err
	}
	response, err := client.Get(ctx, path, bodyLimit)
	if contextErr := probeContextError(ctx); contextErr != nil {
		return HTTPResponse{}, contextErr
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return HTTPResponse{}, newError(CodeProbeCanceled)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return HTTPResponse{}, newError(CodeProbeTimeout)
		}
		if code, ok := CodeOf(err); ok {
			switch code {
			case CodeProbeTimeout, CodeProbeCanceled, CodeProbeTLSFailed,
				CodeDestinationDenied, CodeRedirectForbidden, CodeResponseTooLarge:
				return HTTPResponse{}, newError(code)
			}
		}
		return HTTPResponse{}, newError(CodeProbeFailed)
	}
	if int64(len(response.Body)) > bodyLimit {
		return HTTPResponse{}, newError(CodeResponseTooLarge)
	}
	return response, nil
}

func probeContextError(ctx context.Context) error {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return newError(CodeProbeCanceled)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return newError(CodeProbeTimeout)
	default:
		return nil
	}
}

// probeForHealth preserves no upstream error. A non-cancellation error is a
// hard health signal; cancellation remains an error so shutdown cannot write
// a synthetic failure to persistent health state.
func probeForHealth(ctx context.Context, client ProbeClient, path string, bodyLimit int64) (*HTTPResponse, error) {
	response, err := probe(ctx, client, path, bodyLimit)
	if err != nil {
		return nil, err
	}
	return &response, nil
}

func observationFromProbeError(ctx context.Context, err error) (HealthObservation, error) {
	if code, ok := CodeOf(err); ok {
		switch code {
		case CodeProbeCanceled:
			return HealthObservation{}, err
		case CodeProbeTimeout:
			return hardObservation(ReasonTimeout), nil
		case CodeResponseTooLarge, CodeInvalidResponse:
			return hardObservation(ReasonInvalidResponse), nil
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return hardObservation(ReasonTimeout), nil
	}
	return hardObservation(ReasonTransportFailure), nil
}

// A fingerprint endpoint that is absent or explicitly unimplemented is a
// normal mismatch. Authentication and overload responses are actionable, and
// other 5xx responses indicate a broken upstream rather than evidence for the
// next provider in the detection order.
func fingerprintStatusError(status int) error {
	switch {
	case status == 401 || status == 403:
		return newError(CodeAuthenticationFailed)
	case status == 429:
		return newError(CodeOverloaded)
	case status >= 500 && status <= 599 && status != 501:
		return newError(CodeUnexpectedStatus)
	default:
		return nil
	}
}

func classifyCommonStatus(status int, kind Kind) (HealthObservation, bool) {
	switch {
	case status == 429:
		return HealthObservation{Signal: HealthSoftOverload, Reason: ReasonOverloaded}, true
	case status == 401 || status == 403:
		return hardObservation(ReasonAuthenticationFailed), true
	case kind == KindLlamaCPP && status == 503:
		return hardObservation(ReasonLoading), true
	case status >= 500 && status <= 599:
		return hardObservation(ReasonUpstreamServerError), true
	default:
		return HealthObservation{}, false
	}
}

func successObservation() HealthObservation {
	return HealthObservation{Signal: HealthSuccess, Reason: ReasonProbeOK}
}

func hardObservation(reason HealthReason) HealthObservation {
	return HealthObservation{Signal: HealthHardFailure, Reason: reason}
}
