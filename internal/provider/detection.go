package provider

import "context"

// AutoDetect evaluates strong fingerprints before the generic low-confidence
// OpenAI-compatible fallback. The order is a frozen security contract.
func AutoDetect(ctx context.Context, client ProbeClient) (Detection, error) {
	ordered := []Adapter{
		NewSGLangAdapter(),
		NewVLLMAdapter(),
		NewLlamaCPPAdapter(),
		NewGenericOpenAIAdapter(),
	}
	for _, adapter := range ordered {
		detection, err := adapter.Fingerprint(ctx, client)
		if err != nil {
			return Detection{}, err
		}
		if detection.Matched {
			return detection, nil
		}
	}
	return Detection{}, newError(CodeDetectionInconclusive)
}

// SelectProvider applies automatic evidence without allowing it to override a
// non-auto administrator choice. A zero Detection means no optional evidence
// was collected for a manual selection.
func SelectProvider(configured Kind, evidence Detection) (Selection, error) {
	selection := Selection{Configured: configured}
	switch configured {
	case KindAuto:
		if !validDetection(evidence) {
			return Selection{}, newError(CodeDetectionInconclusive)
		}
		selection.Effective = evidence.Provider
		selection.Evidence = evidence
		return selection, nil
	case KindVLLM, KindLlamaCPP, KindSGLang, KindLMStudio, KindOllama, KindGenericOpenAI:
		selection.Effective = configured
		if validDetection(evidence) {
			selection.Evidence = evidence
			selection.Mismatch = evidence.Provider != configured
		}
		return selection, nil
	default:
		return Selection{}, newError(CodeInvalidProvider)
	}
}

func validDetection(detection Detection) bool {
	if !detection.Matched {
		return false
	}
	switch detection.Provider {
	case KindSGLang:
		return detection.Confidence == ConfidenceHigh && detection.Source == EvidenceModelInfoEndpoint &&
			detection.Code == EvidenceSGLangModelInfoJSON && detection.Summary == "SGLang model information contract matched"
	case KindVLLM:
		return (detection.Confidence == ConfidenceHigh || detection.Confidence == ConfidenceMedium) &&
			detection.Source == EvidenceVersionEndpoint && detection.Code == EvidenceVLLMVersionJSON &&
			detection.Summary == "vLLM version contract matched"
	case KindLlamaCPP:
		return (detection.Confidence == ConfidenceHigh || detection.Confidence == ConfidenceMedium) &&
			detection.Source == EvidencePropsEndpoint && detection.Code == EvidenceLlamaPropsJSON &&
			detection.Summary == "llama.cpp properties contract matched"
	case KindGenericOpenAI:
		return (detection.Confidence == ConfidenceLow || detection.Confidence == ConfidenceMedium) &&
			detection.Source == EvidenceModelsEndpoint && detection.Code == EvidenceOpenAIModels &&
			detection.Summary == "OpenAI models contract matched"
	default:
		return false
	}
}
