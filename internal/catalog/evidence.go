package catalog

import (
	"context"
	"database/sql"
	"fmt"
)

const (
	maximumProviderEvidencePerProbe = 8
	maximumEvidenceSummaryBytes     = 256

	evidenceSummaryVLLM    = "vLLM version contract matched"
	evidenceSummaryLlama   = "llama.cpp properties contract matched"
	evidenceSummaryGeneric = "OpenAI models contract matched"
)

func validateProviderEvidence(
	configured Provider,
	snapshot VerifiedProbeSnapshot,
) ([]ProviderEvidence, error) {
	if len(snapshot.ProviderEvidence) > maximumProviderEvidencePerProbe {
		return nil, fmt.Errorf("%w: provider evidence exceeds the supported count", ErrInvalidInput)
	}
	observedAt := snapshot.ObservedAt.UTC().UnixMilli()
	evidence := make([]ProviderEvidence, len(snapshot.ProviderEvidence))
	seen := make(map[string]struct{}, len(snapshot.ProviderEvidence))
	matchedAutomatic := false
	for index, item := range snapshot.ProviderEvidence {
		itemObservedAt := item.ObservedAt.UTC().UnixMilli()
		if item.ObservedAt.IsZero() || itemObservedAt < 0 || itemObservedAt != observedAt {
			return nil, fmt.Errorf("%w: provider evidence must share the probe observation time", ErrInvalidInput)
		}
		if item.ExpiresAt != nil && item.ExpiresAt.UTC().UnixMilli() <= itemObservedAt {
			return nil, fmt.Errorf("%w: provider evidence expiry must follow observation", ErrInvalidInput)
		}
		if len(item.Summary) == 0 || len(item.Summary) > maximumEvidenceSummaryBytes || !validCanonicalEvidence(item) {
			return nil, fmt.Errorf("%w: provider evidence is not canonical", ErrInvalidInput)
		}
		key := fmt.Sprintf("%s\x00%s\x00%s\x00%s", item.Provider, item.Source, item.Code, item.Confidence)
		if _, duplicate := seen[key]; duplicate {
			return nil, fmt.Errorf("%w: duplicate provider evidence", ErrInvalidInput)
		}
		seen[key] = struct{}{}
		if item.Provider == snapshot.EffectiveProvider && item.Confidence == snapshot.ProviderConfidence {
			matchedAutomatic = true
		}
		copyItem := item
		copyItem.ObservedAt = item.ObservedAt.UTC()
		if item.ExpiresAt != nil {
			expiresAt := item.ExpiresAt.UTC()
			copyItem.ExpiresAt = &expiresAt
		}
		evidence[index] = copyItem
	}
	if configured == ProviderAuto && !matchedAutomatic {
		return nil, fmt.Errorf("%w: automatic provider requires matching evidence", ErrInvalidInput)
	}
	return evidence, nil
}

func validCanonicalEvidence(item ProviderEvidence) bool {
	switch {
	case item.Provider == ProviderSGLang && item.Source == EvidenceSourceModelInfo &&
		item.Code == EvidenceCodeSGLangModelInfo && item.Confidence == ConfidenceHigh &&
		item.Summary == "SGLang model information contract matched":
		return true
	case item.Provider == ProviderVLLM &&
		item.Source == EvidenceSourceVersion &&
		item.Code == EvidenceCodeVLLMVersion &&
		item.Confidence == ConfidenceHigh &&
		item.Summary == evidenceSummaryVLLM:
		return true
	case item.Provider == ProviderLlamaCPP &&
		item.Source == EvidenceSourceProps &&
		item.Code == EvidenceCodeLlamaCPPProps &&
		item.Confidence == ConfidenceHigh &&
		item.Summary == evidenceSummaryLlama:
		return true
	case item.Provider == ProviderGenericOpenAI &&
		item.Source == EvidenceSourceModels &&
		item.Code == EvidenceCodeGenericModels &&
		item.Confidence == ConfidenceLow &&
		item.Summary == evidenceSummaryGeneric:
		return true
	default:
		return false
	}
}

func insertProviderEvidence(
	ctx context.Context,
	tx *sql.Tx,
	backendID string,
	revision int64,
	evidence []ProviderEvidence,
) error {
	for _, item := range evidence {
		var expiresAt any
		if item.ExpiresAt != nil {
			expiresAt = item.ExpiresAt.UTC().UnixMilli()
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO provider_evidence (
    backend_id, provider, evidence_source, evidence_code, confidence,
    observed_at, expires_at, summary, backend_revision
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			backendID, item.Provider, item.Source, item.Code, item.Confidence,
			item.ObservedAt.UTC().UnixMilli(), expiresAt, item.Summary, revision)
		if err != nil {
			return fmt.Errorf("persist Backend provider evidence: %w", err)
		}
	}
	return nil
}

func carryProviderEvidenceRevision(
	ctx context.Context,
	tx *sql.Tx,
	backendID string,
	oldRevision int64,
	newRevision int64,
) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO provider_evidence (
    backend_id, provider, evidence_source, evidence_code, confidence,
    observed_at, expires_at, summary, backend_revision
)
SELECT
    backend_id, provider, evidence_source, evidence_code, confidence,
    observed_at, expires_at, summary, ?
FROM provider_evidence
WHERE backend_id = ? AND backend_revision = ?`, newRevision, backendID, oldRevision)
	if err != nil {
		return fmt.Errorf("carry Backend provider evidence: %w", err)
	}
	return nil
}
