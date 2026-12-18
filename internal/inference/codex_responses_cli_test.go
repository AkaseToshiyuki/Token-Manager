package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

type codexFixtureDirectory struct{}

func (codexFixtureDirectory) ListRoutableLogicalModels(_ context.Context, g []string) ([]catalog.RoutableLogicalModel, error) {
	if len(g) == 1 && g[0] == "logical-1" {
		return []catalog.RoutableLogicalModel{{ID: g[0], Name: "logical/chat", ContextLength: 8192}}, nil
	}
	return nil, nil
}

// The only upstream is a fixed loopback text fixture. It never asks the actual CLI
// to invoke a tool. The throwaway client profile is separate from the user's.
func TestInstalledCodexResponses(t *testing.T) {
	exe := os.Getenv("TOKENMANAGER_CODEX_CLI")
	if exe == "" {
		t.Skip("set TOKENMANAGER_CODEX_CLI to the installed executable")
	}
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c chatRequest
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&c) != nil || !c.Stream || c.Model != "physical/model" || len(c.Tools) == 0 {
			t.Error("unexpected coding client translation")
			w.WriteHeader(400)
			return
		}
		n := calls.Add(1)
		if n == 2 {
			history := false
			for _, m := range c.Messages {
				if m.Role == "assistant" && strings.Contains(string(m.Content), "synthetic-result-1") {
					history = true
				}
			}
			if !history {
				t.Error("resumed CLI lost assistant history")
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, wire(fmt.Sprintf(`{"id":"fixed","choices":[{"index":0,"delta":{"role":"assistant","content":"synthetic-result-%d"},"finish_reason":"stop"}]}`, n), `{"id":"fixed","choices":[],"usage":{"prompt_tokens":31,"completion_tokens":4}}`, "[DONE]"))
	}))
	defer up.Close()
	s, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Release the saturated route only after the installed client has
	// received the first real SSE heartbeat.
	policy := scheduler.DefaultQueuePolicy()
	policy.HeartbeatSeconds = 1
	s.broker.ApplyQueueLimits(1, 16, 1048576, policy)
	held, err := s.broker.TryAcquire(schedulerCandidates(inferenceCatalogForURL(up.URL).dispatch), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	var heartbeat atomic.Bool
	base := server.NewOpenAIHandler(fixtureAuth{}, codexFixtureDirectory{}, s)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base.ServeHTTP(&heartbeatObserver{w, func() { heartbeat.Store(true); held.Release() }}, r)
	}))
	defer gw.Close()
	profile, work := filepath.Join(t.TempDir(), "profile"), t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "CODEX_HOME=" + profile, "TOKENMANAGER_API_KEY=fixture", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "ALL_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,localhost"}
	generate := exec.Command("node", "../../scripts/codex_profile.mjs", profile)
	generate.Env = append(env, "TOKENMANAGER_BASE_URL="+gw.URL+"/v1", "TOKENMANAGER_MODEL=logical/chat")
	if out, err := generate.CombinedOutput(); err != nil {
		t.Fatalf("profile: %v %s", err, out)
	}
	args := []string{"--no-daemon", "-a", "never", "exec", "--skip-git-repo-check", "-s", "read-only", "-C", work, "--json"}
	for i, extra := range [][]string{{"Respond without tools."}, {"resume", "--last", "Continue without tools."}} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, exe, append(append([]string(nil), args...), extra...)...)
		cmd.Dir = work
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil || !bytes.Contains(out, []byte(fmt.Sprintf("synthetic-result-%d", i+1))) {
			t.Fatalf("%s synthetic turn %d: %v; %s", filepath.Base(exe), i+1, err, out)
		}
	}
	if !heartbeat.Load() {
		t.Fatal("no heartbeat")
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream attempts=%d, want 2", calls.Load())
	}
}

func TestInstalledCodexResponsesToolReplay(t *testing.T) {
	exe := os.Getenv("TOKENMANAGER_CODEX_CLI")
	if exe == "" {
		t.Skip("set TOKENMANAGER_CODEX_CLI to the installed executable")
	}
	var calls atomic.Int32
	stopped := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c chatRequest
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&c) != nil {
			t.Error("wrong upstream request")
			w.WriteHeader(400)
			return
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 3 {
			io.WriteString(w, wire(`{"id":"z","choices":[{"delta":{"content":"cancel-ready"}}]}`))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				close(stopped)
			case <-time.After(10 * time.Second):
				t.Error("Codex did not cancel upstream")
			}
			return
		}
		if n == 1 {
			declared := false
			for _, tool := range c.Tools {
				if tool.Function.Name == "fixture_lookup" {
					declared = true
				}
			}
			if !declared {
				t.Error("missing fixture declaration")
			}
			io.WriteString(w, wire(`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_fixture","type":"function","function":{"name":"fixture_lookup","arguments":"{\"n\":"}}]}}]}`, `{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"3}"}}]},"finish_reason":"tool_calls"}]}`, `{"id":"x","choices":[],"usage":{"prompt_tokens":8,"completion_tokens":4}}`, "[DONE]"))
			return
		}
		a, b := false, false
		for _, m := range c.Messages {
			for _, call := range m.ToolCalls {
				if call.ID == "call_fixture" && call.Function.Name == "fixture_lookup" && call.Function.Arguments == `{"n":3}` {
					a = true
				}
			}
			if m.Role == "tool" && m.ToolCallID == "call_fixture" && strings.Contains(string(m.Content), "synthetic-value-six") {
				b = true
			}
		}
		if !a || !b {
			t.Error("host result or original function arguments lost")
		}
		io.WriteString(w, wire(`{"id":"y","choices":[{"index":0,"delta":{"content":"synthetic-done"},"finish_reason":"stop"}]}`, `{"id":"y","choices":[],"usage":{"prompt_tokens":17,"completion_tokens":2}}`, "[DONE]"))
	}))
	defer up.Close()
	s, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	gw := httptest.NewServer(server.NewOpenAIHandler(fixtureAuth{}, codexFixtureDirectory{}, s))
	defer gw.Close()
	profile, work := t.TempDir(), t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 22*time.Second)
	defer cancel()
	script, err := filepath.Abs("../../scripts/codex_dynamic_tool_smoke.mjs")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "node", script, exe, gw.URL, work)
	cmd.Dir = work
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "CODEX_HOME=" + profile, "TM_FIXTURE_KEY=fixture", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "ALL_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,localhost"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("isolated Codex dynamic fixture (attempts %d): %v %s", calls.Load(), err, out)
	} else {
		t.Log(strings.TrimSpace(string(out)))
	}
	if calls.Load() != 3 {
		t.Fatalf("upstream attempts=%d, want 3 including interrupted turn", calls.Load())
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("actual CLI interruption did not reach upstream")
	}
}

type heartbeatObserver struct {
	http.ResponseWriter
	notify func()
}

func (w *heartbeatObserver) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *heartbeatObserver) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if err == nil && bytes.HasPrefix(p, []byte(": keep-alive")) {
		w.notify()
	}
	return n, err
}
