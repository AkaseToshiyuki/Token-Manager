package provider

import (
	"bytes"
	"encoding/json"
)

const (
	maxModelIDBytes = 512
	maxOwnedByBytes = 256
)

func parseModels(document []byte) (Discovery, error) {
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
		models = append(models, Model{ID: id, OwnedBy: ownedBy})
	}
	return Discovery{Complete: true, Models: models}, nil
}

func firstNonSpace(document []byte) byte {
	trimmed := bytes.TrimSpace(document)
	if len(trimmed) == 0 {
		return 0
	}
	return trimmed[0]
}
