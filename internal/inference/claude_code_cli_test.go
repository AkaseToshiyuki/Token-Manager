package inference

import (
	"bufio"
	"bytes"
	"context"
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
	for _, mode := range []string{"tools", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			work := t.TempDir()
			fixture := filepath.Join(work, "fixture.txt")
			const marker = "LOCAL_FIXTURE_ONLY_7358"
			if err := os.WriteFile(fixture, []byte(marker), 0600); err != nil {
				t.Fatal(err)
			}
			var turns atomic.Int32
			started, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model    string
					Stream   bool
					Tools    []struct{ Function struct{ Name string } }
					Messages []chatMessage
				}
				decodeErr := json.NewDecoder(r.Body).Decode(&req)
				readAdvertised := false
				for _, tool := range req.Tools {
					readAdvertised = readAdvertised || tool.Function.Name == toolName
				}
				if decodeErr != nil || req.Model != "physical/model" || !req.Stream || !readAdvertised || client != "cline" && len(req.Tools) != 1 {
					t.Error("unexpected request, tool, or upstream model")
					w.WriteHeader(400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				n := turns.Add(1)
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
					_, _ = io.WriteString(w, wire(frame, toolUsage, "[DONE]"))
					return
				}
				var tool, user, prior bool
				for _, m := range req.Messages {
					user = user || m.Role == "user" && strings.Contains(string(m.Content), "Read the supplied local synthetic fixture")
					tool = tool || m.Role == "tool" && m.ToolCallID == "call_fixture" && strings.Contains(string(m.Content), marker)
					prior = prior || m.Role == "assistant" && len(m.ToolCalls) == 1 && m.ToolCalls[0].ID == "call_fixture" && m.ToolCalls[0].Function.Name == toolName
				}
				if n != 2 || !user || !tool || !prior {
					t.Errorf("unexpected followup: turns=%d user=%t result=%t prior=%t", n, user, tool, prior)
					w.WriteHeader(400)
					return
				}
				_, _ = io.WriteString(w, wire(`{"id":"stream","choices":[{"index":0,"delta":{"role":"assistant","content":"finished"}}]}`, `{"id":"stream","choices":[{"index":0,"delta":{"content":" fixture"},"finish_reason":"stop"}]}`, toolUsage, "[DONE]"))
			}))
			defer up.Close()
			svc, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
			if err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("unix", filepath.Join(work, listenerName))
			if err != nil {
				t.Fatal(err)
			}
			gw := &http.Server{Handler: server.NewAnthropicHandler(fixtureAuth{}, svc)}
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
			var result bool
			scan := bufio.NewScanner(&output)
			scan.Buffer(make([]byte, 4096), 1<<20)
			for scan.Scan() {
				var evt struct {
					Type, Result string
					Failed       bool `json:"is_error"`
					Part         struct{ Text string }
					Text         string
					FinishReason string
				}
				if json.Unmarshal(scan.Bytes(), &evt) == nil && (evt.Type == "result" && !evt.Failed && evt.Result == "finished fixture" || client == "opencode" && evt.Type == "text" && evt.Part.Text == "finished fixture" || client == "cline" && evt.Type == "run_result" && evt.FinishReason != "error" && evt.Text == "finished fixture") {
					result = true
				}
			}
			if err != nil || turns.Load() != 2 || !result || scan.Err() != nil {
				t.Fatalf("CLI turn/result mismatch: turns=%d result=%t err=%v scan=%v", turns.Load(), result, err, scan.Err())
			}
		})
	}
}
