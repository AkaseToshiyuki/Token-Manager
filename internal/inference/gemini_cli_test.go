package inference

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

// Real Gemini CLI, client-side protocol bridge, real gateway auth/dispatch and a
// deterministic loopback model. Only its synthetic workspace file is requested.
func TestInstalledGeminiCLI(t *testing.T) {
	cli := os.Getenv("TOKENMANAGER_GEMINI_CLI")
	if cli == "" {
		t.Skip("set TOKENMANAGER_GEMINI_CLI to the 0.72.0 bundle/gemini.js on Linux")
	}
	var turns atomic.Int32
	var cancelMode atomic.Bool
	started, aborted := make(chan struct{}, 1), make(chan struct{}, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || !req.Stream || req.Model != "physical/model" || req.TopK == nil || *req.TopK != 64 {
			t.Error("Gemini input did not reach authorized model with requested sampling")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if cancelMode.Load() {
			_, _ = io.WriteString(w, wire(`{"id":"stream","choices":[{"index":0,"delta":{"content":"first"}}]}`))
			w.(http.Flusher).Flush()
			started <- struct{}{}
			<-r.Context().Done()
			aborted <- struct{}{}
			return
		}
		if turns.Add(1) == 1 {
			declared := false
			for _, tool := range req.Tools {
				declared = declared || tool.Function.Name == "read_file"
			}
			if !declared {
				t.Error("real client did not declare read_file")
			}
			_, _ = io.WriteString(w, wire(`{"id":"stream","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"function","id":"call_local","function":{"name":"read_file","arguments":"{\"file_path\":\"fixture.txt\"}"}}]},"finish_reason":"tool_calls"}]}`, toolUsage, "[DONE]"))
			return
		}
		var assistant, result bool
		for _, m := range req.Messages {
			assistant = assistant || m.Role == "assistant" && len(m.ToolCalls) == 1 && m.ToolCalls[0].ID == "call_local"
			result = result || m.Role == "tool" && m.ToolCallID == "call_local" && strings.Contains(string(m.Content), "LOCAL_GEMINI_MARKER_303")
		}
		if !assistant || !result {
			t.Errorf("tool history/result mismatch: history=%t result=%t", assistant, result)
			w.WriteHeader(400)
			return
		}
		_, _ = io.WriteString(w, wire(`{"id":"stream","choices":[{"index":0,"delta":{"content":"gemini fixture "}}]}`, `{"id":"stream","choices":[{"index":0,"delta":{"content":"complete"},"finish_reason":"stop"}]}`, toolUsage, "[DONE]"))
	}))
	defer up.Close()
	svc, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(server.NewOpenAIHandler(fixtureAuth{}, nil, svc))
	defer gateway.Close()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	const boot = `import {createGeminiBridge,listenGeminiBridge} from "./scripts/gemini_bridge.mjs";const s=createGeminiBridge({upstream:process.argv[1]});console.log(await listenGeminiBridge(s,0));`
	bridge := exec.CommandContext(ctx, node, "--input-type=module", "-e", boot, gateway.URL+"/v1")
	bridge.Dir = "../.."
	out, err := bridge.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bridge.Process.Kill(); _ = bridge.Wait() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal("bridge not listening", err)
	}
	port, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || port < 1 || port > 65535 {
		t.Fatal("invalid bridge port")
	}
	cmd := exec.CommandContext(ctx, "python3", "-I", "../../scripts/gemini_cli_fixture.py", node, cli, strconv.Itoa(port), t.TempDir())
	if summary, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Gemini fixture after %d Chat calls: %v: %s", turns.Load(), err, summary)
	}
	if turns.Load() != 2 {
		t.Fatalf("expected two mock model calls, got %d", turns.Load())
	}
	cancelMode.Store(true)
	interrupt := exec.CommandContext(ctx, "python3", "-I", "../../scripts/gemini_cli_fixture.py", node, cli, strconv.Itoa(port), t.TempDir(), "cancel")
	if err := interrupt.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = interrupt.Process.Kill(); _ = interrupt.Wait() }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("mock stream never started")
	}
	if err := interrupt.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-aborted:
	case <-time.After(5 * time.Second):
		t.Fatal("real CLI interrupt did not propagate to mock model")
	}
}
