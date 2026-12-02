package inference

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

// Unlike the tool-result smoke, this test carries a finished ordinary
// assistant reply through two more user turns using the installed DSH SDK.
func TestDSHConversationReplay(t *testing.T) {
	modules := os.Getenv("TOKENMANAGER_DSH_MODULES")
	if modules == "" {
		t.Skip("set TOKENMANAGER_DSH_MODULES to DSH's node_modules")
	}
	for _, field := range []string{"none", "reasoning_content", "reasoning", "reasoning_text", "reasoning_details"} {
		t.Run(field, func(t *testing.T) {
			var value any = "fixture"
			if field == "reasoning_details" {
				value = []any{map[string]any{"type": "reasoning.text", "text": "fixture"}}
			}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Messages []map[string]any }
				if json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("invalid upstream request")
					w.WriteHeader(400)
					return
				}
				for _, m := range req.Messages {
					if m["role"] == "assistant" && (m["content"] != "mock answer" || field != "none" && !reflect.DeepEqual(m[field], value)) {
						t.Error("ordinary history was changed in transit")
						w.WriteHeader(400)
						return
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				delta := map[string]any{"role": "assistant", "content": "mock answer"}
				if field != "none" {
					delta[field] = value
				}
				raw, err := json.Marshal(map[string]any{"id": "stream", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": "stop"}}})
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = w.Write([]byte(wire(string(raw), toolUsage, "[DONE]")))
			}))
			defer up.Close()
			service, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
			if err != nil {
				t.Fatal(err)
			}
			gw := httptest.NewServer(server.NewOpenAIHandler(fixtureAuth{}, nil, service))
			defer gw.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "node", "../../scripts/dsh_followup_smoke.mjs", modules, gw.URL, field)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("DSH three-turn replay: %v %s", err, out)
			}
		})
	}
}
