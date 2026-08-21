package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

const maxJSONDepth = 64

var errStrictJSON = errors.New("invalid strict JSON")

// validateStrictJSON rejects malformed documents, trailing values, duplicate
// object members, invalid UTF-8, and adversarial nesting. Unknown members are
// otherwise allowed and ignored by the contract-specific decoders.
func validateStrictJSON(document []byte) error {
	if len(document) == 0 || !utf8.Valid(document) || !validJSONSurrogates(document) {
		return errStrictJSON
	}
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	if err := scanJSONValue(decoder, 0); err != nil {
		return errStrictJSON
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errStrictJSON
	}
	return nil
}

// encoding/json deliberately replaces lone UTF-16 surrogates with U+FFFD.
// The provider contract rejects that ambiguous representation while allowing
// valid surrogate pairs and escaped JSON control characters.
func validJSONSurrogates(document []byte) bool {
	for index := 0; index < len(document); index++ {
		if document[index] != '"' {
			continue
		}
		index++
		for index < len(document) && document[index] != '"' {
			if document[index] != '\\' {
				index++
				continue
			}
			index++
			if index >= len(document) {
				return false
			}
			if document[index] != 'u' {
				index++
				continue
			}
			value, ok := decodeHexQuad(document, index+1)
			if !ok {
				return false
			}
			index += 5
			switch {
			case value >= 0xd800 && value <= 0xdbff:
				if index+5 >= len(document) || document[index] != '\\' || document[index+1] != 'u' {
					return false
				}
				low, ok := decodeHexQuad(document, index+2)
				if !ok || low < 0xdc00 || low > 0xdfff {
					return false
				}
				index += 6
			case value >= 0xdc00 && value <= 0xdfff:
				return false
			}
		}
	}
	return true
}

func decodeHexQuad(document []byte, start int) (uint16, bool) {
	if start+4 > len(document) {
		return 0, false
	}
	var value uint16
	for _, character := range document[start : start+4] {
		value <<= 4
		switch {
		case character >= '0' && character <= '9':
			value += uint16(character - '0')
		case character >= 'a' && character <= 'f':
			value += uint16(character-'a') + 10
		case character >= 'A' && character <= 'F':
			value += uint16(character-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}

func scanJSONValue(decoder *json.Decoder, depth int) error {
	if depth > maxJSONDepth {
		return errStrictJSON
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, isDelimiter := token.(json.Delim)
	if !isDelimiter {
		return nil
	}

	switch delimiter {
	case '{':
		members := make(map[string]struct{})
		for decoder.More() {
			nameToken, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := nameToken.(string)
			if !ok {
				return errStrictJSON
			}
			if _, duplicate := members[name]; duplicate {
				return errStrictJSON
			}
			members[name] = struct{}{}
			if err := scanJSONValue(decoder, depth+1); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim('}') {
			return errStrictJSON
		}
	case '[':
		for decoder.More() {
			if err := scanJSONValue(decoder, depth+1); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim(']') {
			return errStrictJSON
		}
	default:
		return errStrictJSON
	}
	return nil
}

func decodeObject(document []byte) (map[string]json.RawMessage, bool) {
	if err := validateStrictJSON(document); err != nil {
		return nil, false
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(document, &object); err != nil || object == nil {
		return nil, false
	}
	return object, true
}
