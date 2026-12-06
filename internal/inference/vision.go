package inference

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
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
	maximumImagePixels        = 16 << 20
)

type imageInput struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type videoInput struct {
	URL string `json:"url"`
}
type userPart struct {
	Video *videoInput `json:"video_url,omitempty"`
	Type  string      `json:"type"`
	Text  *string     `json:"text,omitempty"`
	Image *imageInput `json:"image_url,omitempty"`
}

type chatMedia struct {
	imageCount, videos, encodedBytes, estimatedTokens int
}

func (media *chatMedia) validUserContent(raw json.RawMessage) bool {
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
			if p.Text == nil || p.Image != nil || p.Video != nil {
				return false
			}
		case "image_url":
			if p.Video != nil || p.Text != nil || p.Image == nil || !media.addImage(*p.Image) {
				return false
			}
		case "video_url":
			if p.Text != nil || p.Image != nil || p.Video == nil || !media.addVideo(p.Video.URL) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (media *chatMedia) addImage(input imageInput) bool {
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
	media.imageCount++
	media.encodedBytes += len(data)
	// The encoder-specific Token count comes from upstream usage. Reserve
	// approximate visual patches separately from the JSON text.
	media.estimatedTokens += ((cfg.Width + 15) / 16) * ((cfg.Height + 15) / 16)
	return true
}

func (media *chatMedia) addVideo(url string) bool {
	data, ok := strings.CutPrefix(url, "data:video/mp4;base64,")
	if !ok {
		return false
	}
	reader := base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(data))
	var header [16]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil || string(header[4:8]) != "ftyp" {
		return false
	}
	box := binary.BigEndian.Uint32(header[:4])
	rest, err := io.Copy(io.Discard, reader)
	if err != nil || box < 16 || int64(box) > rest+16 {
		return false
	}
	media.videos++
	media.encodedBytes += len(data)
	// Compressed bytes are only an admission estimate; actual usage comes from the engine.
	media.estimatedTokens += (len(data) + 3) / 4
	return true
}

// Chat templates commonly accept media only in user turns. Preserve the tool
// result ID and keep parallel results together before adding their attachments.
func projectToolMedia(messages []chatMessage) []chatMessage {
	var out []chatMessage
	var attachments []userPart
	flush := func() {
		if len(attachments) != 0 {
			raw, _ := json.Marshal(attachments)
			out = append(out, chatMessage{Role: "user", Content: raw})
			attachments = nil
		}
	}
	for i, m := range messages {
		if m.Role != "tool" {
			flush()
		} else if len(m.Content) > 0 && m.Content[0] == '[' {
			var parts []userPart
			if json.Unmarshal(m.Content, &parts) == nil {
				for _, part := range parts {
					if part.Image != nil {
						if out == nil {
							out = append(make([]chatMessage, 0, len(messages)+1), messages[:i]...)
						}
						label := "Tool result " + m.ToolCallID + ":"
						attachments = append(attachments, userPart{Type: "text", Text: &label})
						attachments = append(attachments, parts...)
						m.Content = jsonString("See attached tool result.")
						break
					}
				}
			}
		}
		if out != nil {
			out = append(out, m)
		}
	}
	if out == nil {
		return messages
	}
	flush()
	return out
}
