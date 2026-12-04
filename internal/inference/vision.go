package inference

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"strings"

	_ "golang.org/x/image/webp"
)

const (
	maximumVisionRequestBytes = 16 << 20
	maximumChatImages         = 16
	maximumImagePixels        = 16 << 20
)

type imageInput struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type userPart struct {
	Type  string      `json:"type"`
	Text  *string     `json:"text,omitempty"`
	Image *imageInput `json:"image_url,omitempty"`
}

type chatImages struct {
	count, encodedBytes, estimatedTokens int
}

func (images *chatImages) validUserContent(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	if raw[0] == '"' {
		return true
	}
	var parts []userPart
	if raw[0] != '[' || !strictValue(raw, &parts) || len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		switch p.Type {
		case "text":
			if p.Text == nil || p.Image != nil {
				return false
			}
		case "image_url":
			if p.Text != nil || p.Image == nil || !images.add(*p.Image) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (images *chatImages) add(input imageInput) bool {
	if images.count >= maximumChatImages {
		return false
	}
	switch input.Detail {
	case "", "auto", "low", "high":
	default:
		return false
	}
	prefix, data, ok := strings.Cut(input.URL, ",")
	if !ok || data == "" {
		return false
	}
	var format string
	switch prefix {
	case "data:image/png;base64":
		format = "png"
	case "data:image/jpeg;base64":
		format = "jpeg"
	case "data:image/webp;base64":
		format = "webp"
	case "data:image/gif;base64":
		format = "gif"
	default:
		return false
	}
	reader := bufio.NewReader(base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(data)))
	cfg, actual, err := image.DecodeConfig(reader)
	if err != nil || actual != format || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maximumImagePixels/cfg.Height {
		return false
	}
	if _, err = io.Copy(io.Discard, reader); err != nil {
		return false
	}
	images.count++
	images.encodedBytes += len(data)
	// The encoder-specific Token count comes from upstream usage. Reserve
	// approximate visual patches separately from the JSON text.
	images.estimatedTokens += ((cfg.Width + 15) / 16) * ((cfg.Height + 15) / 16)
	return true
}
