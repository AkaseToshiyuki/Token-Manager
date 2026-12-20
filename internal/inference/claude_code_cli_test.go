package inference

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

// Opt-in: a real Claude Code installation, isolated from personal profiles
// and internet access. The only advertised tool is Read; the fixed upstream
// can request only the one synthetic local text file created in this test.
func TestClaudeCodeCLI(t *testing.T) {
	binary := os.Getenv("TOKENMANAGER_CLAUDE_CLI")
	if binary == "" {
		t.Skip("set TOKENMANAGER_CLAUDE_CLI to an absolute Linux Claude Code binary")
	}
	runCodingCLI(t, "claude", binary, "")
}

func TestOpenCodeCLI(t *testing.T) {
	binary, wrapper := os.Getenv("TOKENMANAGER_OPENCODE_CLI"), os.Getenv("TOKENMANAGER_SOCKET_WRAPPER")
	if binary == "" || wrapper == "" {
		t.Skip("set TOKENMANAGER_OPENCODE_CLI and TOKENMANAGER_SOCKET_WRAPPER")
	}
	runCodingCLI(t, "opencode", binary, wrapper)
}

func TestClineCLI(t *testing.T) {
	binary, wrapper := os.Getenv("TOKENMANAGER_CLINE_CLI"), os.Getenv("TOKENMANAGER_SOCKET_WRAPPER")
	if binary == "" || wrapper == "" {
		t.Skip("set TOKENMANAGER_CLINE_CLI and TOKENMANAGER_SOCKET_WRAPPER")
	}
	runCodingCLI(t, "cline", binary, wrapper)
}

func runCodingCLI(t *testing.T, client, binary, wrapper string) {
	toolName, pathArg, listenerName := "Read", "file_path", "g.sock"
	if client == "opencode" {
		toolName, pathArg, listenerName = "read", "filePath", "T013039"
	}
	if client == "cline" {
		toolName, listenerName = "read_files", "T013039"
	}
	modes := []string{"tools", "cancel"}
	if client == "opencode" {
		modes = append(modes, "image")
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			work := t.TempDir()
			fixture := filepath.Join(work, "fixture.txt")
			const marker = "LOCAL_FIXTURE_ONLY_7358"
			if err := os.WriteFile(fixture, []byte(marker), 0600); err != nil {
				t.Fatal(err)
			}
			modelName := "physical/model"
			const pngData = "iVBORw0KGgoAAAANSUhEUgAAABAAAAAQCAIAAACQkWg2AAAAGUlEQVR4nGNkYPjPQApgIkn1qIZRDUNKAwA+MAEfWiW9ygAAAABJRU5ErkJggg=="
			if client == "opencode" {
				modelName = "GLM-5.3-Flash"
				generateOpenCodeFixtureProfile(t, work)
				if mode == "image" {
					png, err := base64.StdEncoding.DecodeString(pngData)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(work, "fixture.png"), png, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			var turns atomic.Int32
			started, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model               string
					ReasoningEffort     string        `json:"reasoning_effort"`
					ThinkingTokenBudget *int          `json:"thinking_token_budget"`
					MaxTokens           int           `json:"max_tokens"`
					StreamOptions       streamOptions `json:"stream_options"`
					Stream              bool
					Tools               []struct{ Function struct{ Name string } }
					Messages            []chatMessage
				}
				decodeErr := json.NewDecoder(r.Body).Decode(&req)
				readAdvertised := false
				for _, tool := range req.Tools {
					readAdvertised = readAdvertised || tool.Function.Name == toolName
				}
				if decodeErr != nil || req.Model != modelName || !req.Stream || !readAdvertised || client != "cline" && len(req.Tools) != 1 {
					t.Error("unexpected request, tool, or upstream model")
					w.WriteHeader(400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				n := turns.Add(1)
				if client == "opencode" && (!req.StreamOptions.IncludeUsage || req.MaxTokens < 1 || req.MaxTokens > 8192) {
					t.Error("missing usage request or output limit outside configured window")
				}
				if mode == "image" {
					imageFound := false
					for _, m := range req.Messages {
						var parts []struct {
							Type     string
							ImageURL struct{ URL string } `json:"image_url"`
						}
						if m.Role != "user" || json.Unmarshal(m.Content, &parts) != nil {
							continue
						}
						for _, p := range parts {
							imageFound = imageFound || p.Type == "image_url" && p.ImageURL.URL == "data:image/png;base64,"+pngData
						}
					}
					if !imageFound || req.ReasoningEffort != "low" || req.ThinkingTokenBudget == nil || *req.ThinkingTokenBudget != 0 {
						t.Error("image bytes or GLM off budget lost")
					}
					_, _ = io.WriteString(w, wire(`{"id":"stream","choices":[{"index":0,"delta":{"role":"assistant","content":"finished fixture"},"finish_reason":"stop"}]}`, toolUsage, "[DONE]"))
					return
				}
				if client == "opencode" && req.ReasoningEffort != "high" {
					t.Error("OpenCode default effort lost")
				}
				if mode == "cancel" {
					_, _ = io.WriteString(w, ": fixture\n\n")
					w.(http.Flusher).Flush()
					started <- struct{}{}
					<-r.Context().Done()
					canceled <- struct{}{}
					return
				}
				if n == 1 {
					args, _ := json.Marshal(map[string]string{pathArg: fixture})
					if client == "cline" {
						args, _ = json.Marshal(map[string]any{"files": []map[string]string{{"path": fixture}}})
					}
					argString, _ := json.Marshal(string(args))
					frame := fmt.Sprintf(`{"id":"stream","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_fixture","type":"function","function":{"name":%q,"arguments":%s}}]},"finish_reason":"tool_calls"}]}`, toolName, argString)
					if client == "opencode" {
						_, _ = io.WriteString(w, wire(`{"id":"stream","choices":[{"index":0,"delta":{"reasoning":"fixture reasoning"}}]}`))
					}
					_, _ = io.WriteString(w, wire(frame, toolUsage, "[DONE]"))
					return
				}
				var tool, user, prior, previousAnswer bool
				for _, m := range req.Messages {
					if client == "opencode" && m.Role == "assistant" && len(m.ToolCalls) > 0 && (m.Reasoning == nil || *m.Reasoning != "fixture reasoning") {
						t.Error("GLM reasoning was lost on OpenCode tool replay")
					}
					previousAnswer = previousAnswer || m.Role == "assistant" && string(m.Content) == `"finished fixture"`
					user = user || m.Role == "user" && strings.Contains(string(m.Content), "Read the supplied local synthetic fixture")
					tool = tool || m.Role == "tool" && m.ToolCallID == "call_fixture" && strings.Contains(string(m.Content), marker)
					prior = prior || m.Role == "assistant" && len(m.ToolCalls) == 1 && m.ToolCalls[0].ID == "call_fixture" && m.ToolCalls[0].Function.Name == toolName
				}
				if client == "opencode" && n == 3 && previousAnswer && user && tool && prior {
					_, _ = io.WriteString(w, wire(`{"id":"stream","choices":[{"index":0,"delta":{"role":"assistant","content":"resumed fixture"},"finish_reason":"stop"}]}`, toolUsage, "[DONE]"))
					return
				}
				if n != 2 || !user || !tool || !prior {
					t.Errorf("unexpected followup: turns=%d user=%t result=%t prior=%t", n, user, tool, prior)
					w.WriteHeader(400)
					return
				}
				_, _ = io.WriteString(w, wire(`{"id":"stream","choices":[{"index":0,"delta":{"role":"assistant","content":"finished"}}]}`, `{"id":"stream","choices":[{"index":0,"delta":{"content":" fixture"},"finish_reason":"stop"}]}`, toolUsage, "[DONE]"))
			}))
			defer up.Close()
			routes := inferenceCatalogForURL(up.URL)
			if client == "opencode" {
				target := &routes.dispatch.Targets[0]
				target.UpstreamModelID = modelName
				target.Provider = catalog.ProviderVLLM
				target.PolicyJSON = `{"capabilities":{"vision":true}}`
			}
			svc, err := NewService(routes, scheduler.NewBroker(), Options{})
			if err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("unix", filepath.Join(work, listenerName))
			if err != nil {
				t.Fatal(err)
			}
			gw := &http.Server{Handler: server.NewAnthropicHandler(fixtureAuth{}, nil, svc)}
			if client != "claude" {
				gw.Handler = server.NewOpenAIHandler(fixtureAuth{}, nil, svc)
			}
			go gw.Serve(ln)
			defer gw.Close()
			ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
			defer stop()
			cmd := exec.CommandContext(ctx, "python3", "-I", "../../scripts/claude_code_fixture.py", binary, work, ln.Addr().String(), mode)
			if client != "claude" {
				cmd = exec.CommandContext(ctx, "python3", "-I", "../../scripts/chat_cli_fixture.py", client, binary, work, work, wrapper, mode)
			}
			var output bytes.Buffer
			cmd.Stdout = &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			if mode == "cancel" {
				select {
				case <-started:
				case err := <-done:
					t.Fatalf("CLI ended before streaming: %v", err)
				case <-ctx.Done():
					t.Fatal("upstream never received streaming request")
				}
				if err := cmd.Process.Signal(os.Interrupt); err != nil {
					t.Fatal(err)
				}
				select {
				case <-canceled:
				case <-time.After(5 * time.Second):
					t.Fatal("client interrupt did not cancel upstream")
				}
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("client did not exit after interrupt")
				}
				return
			}
			err = <-done
			var result, usageSeen bool
			var sessionID string
			scan := bufio.NewScanner(&output)
			scan.Buffer(make([]byte, 4096), 1<<20)
			for scan.Scan() {
				var evt struct {
					Type, Result, SessionID string
					Failed                  bool `json:"is_error"`
					Part                    struct {
						Text   string
						Tokens struct{ Input, Output int }
					}
					Text         string
					FinishReason string
				}
				if json.Unmarshal(scan.Bytes(), &evt) != nil {
					continue
				}
				if evt.Type == "step_finish" && evt.Part.Tokens.Input == 7 && evt.Part.Tokens.Output == 2 {
					usageSeen = true
				}
				if evt.Type == "result" && !evt.Failed && evt.Result == "finished fixture" || client == "opencode" && evt.Type == "text" && evt.Part.Text == "finished fixture" || client == "cline" && evt.Type == "run_result" && evt.FinishReason != "error" && evt.Text == "finished fixture" {
					result = true
					sessionID = evt.SessionID
				}
			}
			if client == "opencode" && !usageSeen {
				t.Error("OpenCode did not report the fixture usage")
			}
			var expectedTurns int32 = 2
			if mode == "image" {
				expectedTurns = 1
			}
			if err != nil || turns.Load() != expectedTurns || !result || scan.Err() != nil {
				t.Fatalf("CLI turn/result mismatch: turns=%d result=%t err=%v scan=%v", turns.Load(), result, err, scan.Err())
			}
			if client == "opencode" && mode == "tools" {
				if sessionID == "" {
					t.Fatal("OpenCode did not return a session ID")
				}
				resume := exec.CommandContext(ctx, "python3", "-I", "../../scripts/chat_cli_fixture.py", client, binary, work, work, wrapper, "resume", sessionID)
				out, err := resume.Output()
				if err != nil || turns.Load() != 3 || !bytes.Contains(out, []byte(`"text":"resumed fixture"`)) {
					t.Fatalf("OpenCode session failed to resume: turns=%d err=%v", turns.Load(), err)
				}
			}
		})
	}
}

func generateOpenCodeFixtureProfile(t *testing.T, work string) {
	t.Helper()
	dir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"logical/chat","context_length":16384,"supports_vision":true}]}`)
	}))
	defer dir.Close()
	cmd := exec.Command("node", "../../scripts/opencode_glm_profile.mjs", filepath.Join(work, "opencode.json"))
	cmd.Env = append(os.Environ(), "TOKENMANAGER_MODEL=logical/chat", "TOKENMANAGER_API_KEY=fixture", "TOKENMANAGER_BASE_URL="+dir.URL+"/v1")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
