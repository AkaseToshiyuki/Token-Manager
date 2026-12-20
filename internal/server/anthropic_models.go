package server

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

// Unknown model-specific properties stay null. A protocol alias doesn't imply
// capabilities or output budgets of a particular Claude release.
type anthropicModel struct {
	Type           string     `json:"type"`
	ID             string     `json:"id"`
	DisplayName    string     `json:"display_name"`
	CreatedAt      time.Time  `json:"created_at"`
	MaxInputTokens *int64     `json:"max_input_tokens"`
	MaxTokens      *int64     `json:"max_tokens"`
	Lifecycle      string     `json:"lifecycle"`
	DeprecatedAt   *time.Time `json:"deprecated_at"`
	RetiresAt      *time.Time `json:"retires_at"`
	Line           *string    `json:"line"`
	Capabilities   any        `json:"capabilities"`
}

type anthropicModelList struct {
	Data    []anthropicModel `json:"data"`
	FirstID *string          `json:"first_id"`
	LastID  *string          `json:"last_id"`
	HasMore bool             `json:"has_more"`
}

func anthropicModelInfo(m catalog.RoutableLogicalModel, aliases map[string]string) anthropicModel {
	out := anthropicModel{Type: "model", ID: cmp.Or(aliases[m.Name], m.Name), DisplayName: m.Name,
		CreatedAt: time.UnixMilli(m.CreatedAt).UTC(), Lifecycle: "active"}
	if m.ContextLength > 0 {
		out.MaxInputTokens = &m.ContextLength
	}
	return out
}

type modelQuery struct {
	limit         int
	before, after string
	active        bool
}

func parseModelQuery(raw string, detail bool) (modelQuery, bool) {
	q := modelQuery{limit: 20, active: true}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return q, false
	}
	for k, v := range values {
		if k == "beta" && len(v) == 1 && v[0] == "true" {
			continue
		}
		if detail || (k != "lifecycle[]" && len(v) != 1) || v[0] == "" {
			return q, false
		}
		switch k {
		case "limit":
			n, err := strconv.ParseUint(v[0], 10, 16)
			if err != nil || n < 1 || n > 1000 {
				return q, false
			}
			q.limit = int(n)
		case "after_id":
			q.after = v[0]
		case "before_id":
			q.before = v[0]
		case "lifecycle[]":
			if len(v) > 3 {
				return q, false
			}
			for _, stage := range v {
				if stage != "active" && stage != "deprecated" && stage != "retired" {
					return q, false
				}
			}
			q.active = slices.Contains(v, "active")
		default:
			return q, false
		}
	}
	return q, (q.before == "" || q.after == "") && len(q.before) <= 128 && len(q.after) <= 128
}

func (q modelQuery) page(models []catalog.RoutableLogicalModel, aliases map[string]string) (anthropicModelList, bool) {
	if !q.active {
		models = nil
	}
	// The catalog is also used by the OpenAI listener. Sort a private copy.
	models = slices.Clone(models)
	slices.SortFunc(models, func(a, b catalog.RoutableLogicalModel) int {
		if diff := cmp.Compare(b.CreatedAt, a.CreatedAt); diff != 0 {
			return diff
		}
		return cmp.Compare(a.Name, b.Name)
	})
	start, end := 0, len(models)
	if cursor := cmp.Or(q.before, q.after); cursor != "" {
		pos := slices.IndexFunc(models, func(m catalog.RoutableLogicalModel) bool { return cmp.Or(aliases[m.Name], m.Name) == cursor })
		if pos < 0 {
			return anthropicModelList{}, false
		}
		if q.before != "" {
			end = pos
		} else {
			start = pos + 1
		}
	}
	result := anthropicModelList{HasMore: end-start > q.limit}
	if q.before != "" {
		start = max(0, end-q.limit)
	} else {
		end = min(end, start+q.limit)
	}
	result.Data = make([]anthropicModel, end-start)
	for i, m := range models[start:end] {
		result.Data[i] = anthropicModelInfo(m, aliases)
	}
	if n := len(result.Data); n > 0 {
		result.FirstID = &result.Data[0].ID
		result.LastID = &result.Data[n-1].ID
	}
	return result, true
}

func anthropicModelHandler(models InferenceModelCatalog, aliases map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := RequestID(r.Context()); id != "" {
			w.Header().Set("request-id", id)
		}
		detail := r.URL.Path != "/v1/models"
		query, ok := parseModelQuery(r.URL.RawQuery, detail)
		if !ok {
			writeAnthropicError(w, r, 400, "invalid_request_error", "Invalid model query.")
			return
		}
		principal, ok := r.Context().Value(anthropicPrincipalKey{}).(apikey.Principal)
		if !ok || models == nil {
			writeAnthropicError(w, r, 500, "api_error", "Model catalog unavailable.")
			return
		}
		available, err := models.ListRoutableLogicalModels(r.Context(), principal.ModelGrants)
		if err != nil {
			writeAnthropicError(w, r, 500, "api_error", "Model catalog unavailable.")
			return
		}
		if detail {
			name := r.PathValue("name")
			for _, m := range available {
				if name != "" && (name == m.Name || name == aliases[m.Name]) {
					writeJSON(w, 200, anthropicModelInfo(m, aliases))
					return
				}
			}
			writeAnthropicError(w, r, 404, "not_found_error", "Model not found.")
			return
		}
		result, ok := query.page(available, aliases)
		if !ok {
			writeAnthropicError(w, r, 400, "invalid_request_error", "Invalid model query.")
			return
		}
		writeJSON(w, 200, result)
	})
}
