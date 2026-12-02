package inference

import (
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

// Aider's normal local coding mode uses an edit format, not a function
// callback: validate that the real CLI actually applies the fixed file edit.
func TestAiderCLI(t *testing.T) {
	exe, wrapper := os.Getenv("TOKENMANAGER_AIDER_CLI"), os.Getenv("TOKENMANAGER_SOCKET_WRAPPER")
	if exe == "" || wrapper == "" {
		t.Skip("set TOKENMANAGER_AIDER_CLI and TOKENMANAGER_SOCKET_WRAPPER")
	}
	work := t.TempDir()
	original := "LOCAL_AIDER_FIXTURE_516"
	fixture := filepath.Join(work, "fixture.txt")
	if err := os.WriteFile(fixture, []byte(original+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	started, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "physical/model" || !req.Stream || len(req.Tools) != 0 {
			t.Error("unexpected Aider request")
			w.WriteHeader(400)
			return
		}
		turn := n.Add(1)
		raw, _ := json.Marshal(req.Messages)
		if turn < 4 && !bytes.Contains(raw, []byte(original)) {
			t.Error("missing local file context")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if turn == 4 {
			io.WriteString(w, ": fixture\n\n")
			w.(http.Flusher).Flush()
			started <- struct{}{}
			<-r.Context().Done()
			canceled <- struct{}{}
			return
		}
		if turn == 2 && !bytes.Contains(raw, []byte("first fixture reply")) {
			t.Error("restored history lost first assistant reply")
		}
		answer := map[int32]string{1: "first fixture reply", 2: "second fixture reply", 3: "fixture.txt\n```\nLOCAL_FIXED_926\n```\n"}[turn]
		if answer == "" {
			t.Error("unexpected extra call")
			w.WriteHeader(400)
			return
		}
		frame := func(s, reason string) string {
			part, _ := json.Marshal(s)
			return fmt.Sprintf(`{"id":"fixed","object":"chat.completion.chunk","created":1,"model":"physical/model","choices":[{"index":0,"delta":{"content":%s},"finish_reason":%s}]}`, part, reason)
		}
		io.WriteString(w, wire(frame(answer[:2], "null"), frame(answer[2:], `"stop"`), toolUsage, "[DONE]"))
	}))
	defer up.Close()
	s, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(work, "T013039"))
	if err != nil {
		t.Fatal(err)
	}
	gw := &http.Server{Handler: server.NewOpenAIHandler(fixtureAuth{}, nil, s)}
	go gw.Serve(ln)
	defer gw.Close()
	for i, mode := range []string{"first", "resume", "edit", "cancel"} {
		func() {
			ctx, stop := context.WithTimeout(context.Background(), 25*time.Second)
			defer stop()
			cmd := exec.CommandContext(ctx, "python3", "-I", "../../scripts/chat_cli_fixture.py", "aider", exe, work, work, wrapper, mode)
			var out bytes.Buffer
			cmd.Stdout = &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			if mode == "cancel" {
				select {
				case <-started:
				case err := <-done:
					t.Fatalf("Aider ended before stream: %v", err)
				case <-ctx.Done():
					t.Fatal("Aider did not start stream")
				}
				if err := cmd.Process.Signal(os.Interrupt); err != nil {
					t.Fatal(err)
				}
				select {
				case <-canceled:
				case <-time.After(5 * time.Second):
					t.Fatal("Aider did not cancel upstream")
				}
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("Aider did not exit after interrupt")
				}
				return
			}
			if err := <-done; err != nil || n.Load() != int32(i+1) {
				t.Fatalf("Aider %s calls=%d err=%v", mode, n.Load(), err)
			}
			if mode == "first" && !strings.Contains(out.String(), "first fixture reply") || mode == "resume" && !strings.Contains(out.String(), "second fixture reply") {
				t.Fatal("Aider did not assemble streamed text")
			}
			if mode == "edit" {
				raw, err := os.ReadFile(fixture)
				if err != nil || string(raw) != "LOCAL_FIXED_926\n" {
					t.Fatal("Aider did not apply exactly the fixture edit")
				}
			}
		}()
	}
}
