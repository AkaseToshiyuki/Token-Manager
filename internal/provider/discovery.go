package provider

import (
	"bytes"
	"encoding/json"
	"slices"
)

const (
	maxModelIDBytes = 512
	maxOwnedByBytes = 256
)

func parseModels(document []byte) (Discovery, error) {
	return parseModelListing(document, KindGenericOpenAI)
}

func parseModelListing(document []byte, kind Kind) (Discovery, error) {
	object, ok := decodeObject(document)
	if !ok {
		return Discovery{}, newError(CodeInvalidResponse)
	}
	dataDocument, exists := object["data"]
	if !exists || firstNonSpace(dataDocument) != '[' {
		return Discovery{}, newError(CodeInvalidResponse)
	}

	var items []json.RawMessage
	if err := json.Unmarshal(dataDocument, &items); err != nil || len(items) > MaxDiscoveredModels {
		return Discovery{}, newError(CodeInvalidResponse)
	}
	models := make([]Model, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, itemDocument := range items {
		if firstNonSpace(itemDocument) != '{' {
			return Discovery{}, newError(CodeInvalidResponse)
		}
		var item map[string]json.RawMessage
		if err := json.Unmarshal(itemDocument, &item); err != nil || item == nil {
			return Discovery{}, newError(CodeInvalidResponse)
		}

		var id string
		idDocument, exists := item["id"]
		if !exists || firstNonSpace(idDocument) != '"' || json.Unmarshal(idDocument, &id) != nil || len(id) < 1 || len(id) > maxModelIDBytes {
			return Discovery{}, newError(CodeInvalidResponse)
		}
		if _, duplicate := seen[id]; duplicate {
			return Discovery{}, newError(CodeInvalidResponse)
		}
		seen[id] = struct{}{}

		var ownedBy string
		if ownedByDocument, exists := item["owned_by"]; exists {
			if firstNonSpace(ownedByDocument) != '"' || json.Unmarshal(ownedByDocument, &ownedBy) != nil || len(ownedBy) > maxOwnedByBytes {
				return Discovery{}, newError(CodeInvalidResponse)
			}
		}
		model := Model{
			ID: id, OwnedBy: ownedBy, ContextWindowTokens: modelContextWindow(item),
		}
		var modalities []string
		if json.Unmarshal(item["input_modalities"], &modalities) == nil && len(modalities) > 0 {
			vision := slices.Contains(modalities, "image")
			model.VisionInput = &vision
			video := slices.Contains(modalities, "video")
			model.VideoInput = &video
		}
		if kind == KindVLLM || kind == KindSGLang {
			if value, ok := positiveBoundedInteger(item["max_model_len"], (1<<31)-1); ok {
				model.RuntimeContextWindow = value
			}
		}
		models = append(models, model)
	}
	return Discovery{Complete: true, Models: models}, nil
}

func modelContextWindow(item map[string]json.RawMessage) *int64 {
	for _, field := range []string{"max_model_len", "context_length"} {
		if value, ok := positiveBoundedInteger(item[field], (1<<31)-1); ok && value > 0 {
			return &value
		}
	}
	metadataDocument, exists := item["meta"]
	if !exists || firstNonSpace(metadataDocument) != '{' {
		return nil
	}
	var metadata map[string]json.RawMessage
	if json.Unmarshal(metadataDocument, &metadata) != nil || metadata == nil {
		return nil
	}
	if value, ok := positiveBoundedInteger(metadata["n_ctx_train"], (1<<31)-1); ok && value > 0 {
		return &value
	}
	return nil
}

func firstNonSpace(document []byte) byte {
	trimmed := bytes.TrimSpace(document)
	if len(trimmed) == 0 {
		return 0
	}
	return trimmed[0]
}
