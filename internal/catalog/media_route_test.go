package catalog

import (
	"errors"
	"testing"
)

func TestMediaCountsFilterWithinSelectedPool(t *testing.T) {
	small := DispatchTarget{PhysicalModelID: "small", PolicyJSON: `{"capabilities":{"vision":true,"video":true},"max_images":16,"max_videos":1}`}
	large := DispatchTarget{PhysicalModelID: "large", PolicyJSON: `{"capabilities":{"vision":true,"video":true},"max_images":18,"max_videos":2}`}
	text := DispatchTarget{PhysicalModelID: "text", PolicyJSON: `{"capabilities":{"vision":false,"video":false}}`, MetadataJSON: `{"capabilities":{"vision":{"state":"supported"},"video":{"state":"supported"}}}`}
	imageOnly := DispatchTarget{PhysicalModelID: "image", MetadataJSON: `{"capabilities":{"vision":{"state":"supported"}}}`}
	for _, tc := range []struct {
		name           string
		pool           []DispatchTarget
		rules          []RouteRule
		images, videos int
		want           string
		err            error
	}{
		{"mixed", []DispatchTarget{text, imageOnly, small}, nil, 16, 1, "small", nil},
		{"larger target", []DispatchTarget{small, large}, nil, 17, 2, "large", nil},
		{"ignore legacy image limit", []DispatchTarget{small, large}, []RouteRule{{Capabilities: []string{"vision"}, TargetIDs: []string{"small"}}}, 257, 0, "small", nil},
		{"backend decides", []DispatchTarget{imageOnly}, nil, 300, 0, "image", nil},
		{"video still limited", []DispatchTarget{small}, nil, 257, 2, "", ErrVideoLimit},
		{"video count", []DispatchTarget{small}, nil, 0, 2, "", ErrVideoLimit},
		{"text only", []DispatchTarget{text}, nil, 1, 0, "", ErrVisionUnavailable},
		{"no video", []DispatchTarget{imageOnly}, nil, 1, 1, "", ErrVideoUnavailable},
		{"text retained", []DispatchTarget{text}, nil, 0, 0, "text", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := (DispatchModel{Targets: tc.pool, Rules: tc.rules}).ResolveRules(RouteRequest{ImageCount: tc.images, VideoCount: tc.videos})
			if !errors.Is(err, tc.err) || err == nil && (len(out.Targets) != 1 || out.Targets[0].PhysicalModelID != tc.want) {
				t.Fatalf("targets %v error %v", out.Targets, err)
			}
		})
	}
}
