package inference

import (
	"context"
	"database/sql"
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

// The official headless client gets a fresh profile and a single synthetic file.
// Both the gateway and the model fixture are local to the test.
func TestInstalledZCodeToolRoundTrip(t *testing.T) {
	cli := os.Getenv("TOKENMANAGER_ZCODE_BUNDLE")
	if cli == "" {
		t.Skip("set TOKENMANAGER_ZCODE_BUNDLE to the official zcode.cjs")
	}
	home, workspace := t.TempDir(), t.TempDir()
	path := filepath.Join(workspace, "sample.txt")
	const value = "fixture-78a3"
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
	const cachedUsage = `{"id":"s","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9,"prompt_cache_hit_tokens":4}}`
	var rounds atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var r chatRequest
		if json.NewDecoder(req.Body).Decode(&r) != nil || !r.Stream || len(r.Tools) == 0 || r.ReasoningEffort != "high" || r.MaxCompletionTokens == nil || *r.MaxCompletionTokens < 1 || *r.MaxCompletionTokens > 4096 {
			limit := 0
			if r.MaxCompletionTokens != nil {
				limit = *r.MaxCompletionTokens
			}
			t.Errorf("unexpected generation settings stream=%v tools=%d effort=%q limit=%d", r.Stream, len(r.Tools), r.ReasoningEffort, limit)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch rounds.Add(1) {
		case 1:
			args, _ := json.Marshal(map[string]string{"file_path": path})
			head := fmt.Sprintf(`{"id":"s","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_read","type":"function","function":{"name":"Read","arguments":%q}}]}}]}`, string(args))
			io.WriteString(w, wire(head, `{"id":"s","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, cachedUsage, "[DONE]"))
		case 2:
			found := false
			for _, msg := range r.Messages {
				if msg.Role == "tool" && msg.ToolCallID == "call_read" && strings.Contains(string(msg.Content), value) {
					found = true
				}
			}
			if !found {
				t.Error("file result or call ID lost")
				w.WriteHeader(400)
				return
			}
			io.WriteString(w, wire(fmt.Sprintf(`{"id":"s","choices":[{"index":0,"delta":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, value), cachedUsage, "[DONE]"))
		default:
			t.Error("unexpected extra model request")
			w.WriteHeader(400)
		}
	}))
	defer up.Close()
	routes := inferenceCatalogForURL(up.URL)
	routes.dispatch.Targets[0].Provider = catalog.ProviderVLLM
	routes.dispatch.Targets[0].UpstreamModelID = "GLM-5.3-Flash"
	service, err := NewService(routes, scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	gw := httptest.NewServer(server.NewOpenAIHandler(fixtureAuth{}, codexFixtureDirectory{}, service))
	defer gw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	profile := filepath.Join(home, "provider.json")
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(home, "session.sqlite")
	env := []string{"ZCODE_SESSION_DB_PATH=" + dbPath, "PATH=" + filepath.Dir(node), "HOME=" + home, "USERPROFILE=" + home, "ZCODE_DATA_BASE_DIR=" + home, "ZCODE_PERSONAL_PROVIDER_CONFIG_FILE=" + profile}
	setup := exec.CommandContext(ctx, node, "../../scripts/zcode_glm_profile.mjs", profile)
	setup.Env = append(env, "TOKENMANAGER_BASE_URL="+gw.URL+"/v1", "TOKENMANAGER_MODEL=logical/chat", "TOKENMANAGER_API_KEY=fixture")
	if err := setup.Run(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, node, cli, "--cwd", workspace, "--mode", "plan", "--json", "--no-color", "--prompt", "Read sample.txt and return its value.")
	cmd.Dir = workspace
	cmd.Env = env
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("ZCode failed: %v (rounds=%d)", err, rounds.Load())
	}
	var result struct{ Response string }
	if json.Unmarshal(output, &result) != nil || result.Response != value || rounds.Load() != 2 {
		t.Fatalf("expected the file value after two requests, got %d requests", rounds.Load())
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var matched int
	if err := db.QueryRow("SELECT count(*) FROM model_usage WHERE cache_read_input_tokens=4 AND provider_total_tokens=9").Scan(&matched); err != nil || matched != 2 {
		t.Fatalf("ZCode cache accounting: matched=%d err=%v", matched, err)
	}
}
