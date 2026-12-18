package server

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"
)

// 已收到连接但未发出任何请求的对端（例如客户端连接池中未使用的拨号连接）
// 在 net/http 中停在 StateNew；Shutdown 会等待它直到读超时。管理面优雅关闭
// 必须不等这种零请求连接，在期限内完成。
func TestShutdownDoesNotWaitForRequestlessConnections(t *testing.T) {
	listener, err := New(Options{
		Name:    "shutdown-probe",
		Address: "127.0.0.1:0",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		}),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := listener.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// 一条承载过真实请求、由客户端池保持的 keep-alive 连接。
	response, err := http.Get("http://" + listener.Address() + "/probe")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()

	// 一条只拨号不发请求的连接：复现客户端连接池拨号竞态下的 StateNew 残留。
	idle, err := net.Dial("tcp", listener.Address())
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	time.Sleep(100 * time.Millisecond)

	// 一条发送了半个请求头的连接：服务端已开始读请求（StateActive）。
	partial, err := net.Dial("tcp", listener.Address())
	if err != nil {
		t.Fatal(err)
	}
	defer partial.Close()
	_, _ = partial.Write([]byte("GET /probe HTTP/1.1\r\nHost: x\r\n"))
	time.Sleep(100 * time.Millisecond)

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := listener.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown with requestless connection: %v", err)
	}
	select {
	case err := <-listener.Done():
		if err != nil {
			t.Fatalf("serve exited with error: %v", err)
		}
	default:
	}
}

func TestStopReleasesBoundSocketBeforeServeRegisters(t *testing.T) {
	for _, mode := range []string{"rollback", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			l, err := New(Options{Name: mode, Address: "127.0.0.1:0", Handler: http.NewServeMux()})
			if err != nil {
				t.Fatal(err)
			}
			bound, err := net.Listen("tcp", l.address)
			if err != nil {
				t.Fatal(err)
			}
			defer bound.Close()
			// Start has bound the socket, but its Serve goroutine has not run yet.
			l.listener, l.started = bound, true
			if mode == "rollback" {
				err = l.Close()
			} else {
				err = l.Shutdown(context.Background())
			}
			if err != nil {
				t.Fatal(err)
			}
			rebound, err := net.Listen("tcp", bound.Addr().String())
			if err != nil {
				t.Fatalf("port not released: %v", err)
			}
			rebound.Close()
		})
	}
}
