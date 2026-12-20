package inference

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Only Desktop's dedicated, versioned server tool opts in. A function named
// web_search remains a client tool and can never trigger gateway egress.
func (r claudeRequest) searchOnly() bool {
	return len(r.Tools) == 1 && r.Tools[0].Type == "web_search_20250305"
}

func webSearchFunction() chatTool {
	return chatTool{Type: "function", Function: functionDefinition{
		Name: "web_search", Description: "Search the web for the requested topic. Use one concise query.",
		Parameters: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`),
	}}
}

type localSearch struct {
	endpoint string
	client   *http.Client
}

func newLocalSearch(port uint16) *localSearch {
	if port < 1024 {
		return nil
	}
	return &localSearch{
		endpoint: "http://127.0.0.1:" + strconv.Itoa(int(port)) + "/search",
		client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{MaxConnsPerHost: 8, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 32 << 10}},
	}
}

type searchHit struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"content"`
}

type searchResult struct {
	content any
	text    string
}

func searchError(code string) searchResult {
	return searchResult{content: map[string]string{"type": "web_search_tool_result_error", "error_code": code}}
}

func (s *localSearch) run(ctx context.Context, query string) searchResult {
	body := url.Values{"q": {query}, "format": {"json"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, strings.NewReader(body))
	if err != nil {
		return searchError("unavailable")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.client.Do(req)
	if err != nil {
		return searchError("unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode == 429 {
		return searchError("too_many_requests")
	}
	if res.StatusCode != 200 {
		return searchError("unavailable")
	}
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	defer clear(raw)
	var doc struct {
		Results []searchHit `json:"results"`
	}
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &doc) != nil || doc.Results == nil {
		return searchError("unavailable")
	}
	results := make([]map[string]string, 0, 10)
	var text strings.Builder
	for _, hit := range doc.Results {
		u, err := url.Parse(hit.URL)
		if err != nil || strings.ContainsAny(hit.URL, " \t\r\n") || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || len(hit.URL) > 2048 {
			continue
		}
		title := []rune(strings.TrimSpace(hit.Title))
		title = title[:min(len(title), 240)]
		snippet := []rune(strings.TrimSpace(hit.Snippet))
		snippet = snippet[:min(len(snippet), 600)]
		results = append(results, map[string]string{"type": "web_search_result", "url": hit.URL, "title": string(title)})
		text.WriteString(string(title) + "\n" + hit.URL + "\n" + string(snippet) + "\n\n")
		if len(results) == 10 {
			break
		}
	}
	return searchResult{content: results, text: strings.TrimSpace(text.String())}
}

type claudeResponder struct {
	search   func(string) searchResult
	requests int
}

func (c *claudeResponder) executeSearch(name string, input json.RawMessage) searchResult {
	var args struct {
		Query string `json:"query"`
	}
	if name != "web_search" || !strictValue(input, &args) || strings.TrimSpace(args.Query) == "" || len(args.Query) > 2048 {
		return searchError("invalid_tool_input")
	}
	c.requests++
	return c.search(args.Query)
}

func (c claudeResponder) searchUsage(counts map[string]int64) map[string]any {
	usage := map[string]any{"server_tool_use": map[string]int{"web_search_requests": c.requests}}
	for k, v := range counts {
		usage[k] = v
	}
	return usage
}

func searchID(id string) string { return "srvtoolu_" + strings.TrimPrefix(claudeMessageID(id), "msg_") }

func serverSearchUse(id string, input json.RawMessage) claudeUse {
	return claudeUse{Type: "server_tool_use", Name: "web_search", ID: searchID(id), Input: input}
}
func (result searchResult) block(id string) map[string]any {
	return map[string]any{"type": "web_search_tool_result", "tool_use_id": searchID(id), "content": result.content}
}

func (s *claudeStreamState) finishSearch() error {
	if len(s.calls) != 1 {
		return errInvalidUpstreamResponse
	}
	call := s.calls[0]
	input, ok := toolInput(call.arguments.String())
	if !ok {
		return errInvalidUpstreamResponse
	}
	if err := s.closeBlock(); err != nil {
		return err
	}
	result := s.executeSearch(call.name, input)
	if err := s.write("content_block_start", map[string]any{"type": "content_block_start", "index": s.blockIndex, "content_block": result.block(call.id)}); err != nil {
		return err
	}
	if err := s.closeBlock(); err != nil {
		return err
	}
	if result.text == "" {
		return nil
	}
	s.textOpened = false
	if err := s.ensureTextBlock(); err != nil {
		return err
	}
	if err := s.write("content_block_delta", map[string]any{"type": "content_block_delta", "index": s.blockIndex, "delta": map[string]string{"type": "text_delta", "text": result.text}}); err != nil {
		return err
	}
	return s.closeBlock()
}
