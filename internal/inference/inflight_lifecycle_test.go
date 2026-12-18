package inference

// 在途追踪的全终态移除回归：每条推理终态路径结束后，tracker 必须为空。
// 注册点唯一（proxyInference 取得租约后），本文件对各协议与失败形态
// 逐条断言「结束后无残留」。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const chatStreamBody = `{"model":"logical/chat","stream":true,"messages":[{"role":"user","content":"fixture"}]}`
const chatJSONBody = `{"model":"logical/chat","messages":[{"role":"user","content":"fixture"}]}`
const claudeStreamBody = `{"model":"logical/chat","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"fixture"}]}`
const claudeJSONBody = `{"model":"logical/chat","max_tokens":64,"messages":[{"role":"user","content":"fixture"}]}`
const responsesJSONBody = `{"model":"logical/chat","input":"fixture","store":false}`

func sseChatResponse() string {
	return wire(
		`{"id":"stream","model":"physical/model","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}`,
		`{"id":"stream","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"id":"stream","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`,
		"[DONE]",
	)
}

func upstreamChatJSON() string {
	return `{"id":"chatcmpl-1","model":"physical/model","choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`
}

// waitForInflightCount 轮询等待 tracker 记录数到位（注册发生在租约后）。
func waitForInflightCount(t *testing.T, service *Service, want int) []InflightSnapshot {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		snapshots := service.Inflight().Snapshot()
		if len(snapshots) == want {
			return snapshots
		}
		if time.Now().After(deadline) {
			t.Fatalf("inflight count = %d, want %d (snapshots: %+v)", len(snapshots), want, snapshots)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func assertInflightEmpty(t *testing.T, service *Service) {
	t.Helper()
	if remaining := service.Inflight().Snapshot(); len(remaining) != 0 {
		t.Fatalf("inflight records leaked after terminal path: %+v", remaining)
	}
}

func TestInflightLifecycleChatStreamSuccess(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseChatResponse()))
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}}, chatStreamBody)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", response.Code, response.Body.String())
	}
	assertInflightEmpty(t, service)
}

func TestInflightLifecycleChatJSONSuccess(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(upstreamChatJSON()))
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}}, chatJSONBody)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", response.Code, response.Body.String())
	}
	assertInflightEmpty(t, service)
}

func TestInflightLifecycleClaudeJSONAndStreamSuccess(t *testing.T) {
	for name, body := range map[string]string{"json": claudeJSONBody, "stream": claudeStreamBody} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(body, `"stream":true`) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte(sseChatResponse()))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(upstreamChatJSON()))
			}))
			defer upstream.Close()
			service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
			if err != nil {
				t.Fatal(err)
			}
			response := serveClaudeMessage(service, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}}, body)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d body %s", response.Code, response.Body.String())
			}
			assertInflightEmpty(t, service)
		})
	}
}

func TestInflightLifecycleResponsesSuccess(t *testing.T) {
	// responses 转发器恒以 SSE 消费上游（对客户端再按请求形态转 JSON）。
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseChatResponse()))
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/responses", strings.NewReader(responsesJSONBody))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	service.ServeResponses(response, request, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}})
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", response.Code, response.Body.String())
	}
	assertInflightEmpty(t, service)
}

// 上游 5xx 后换目标重试：旧 attempt 不新开记录（复用同一 track），
// 成功或最终失败后都只剩一次注销。
func TestInflightLifecycleRetryThenSuccess(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		requests++
		first := requests == 1
		mu.Unlock()
		if first {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(upstreamChatJSON()))
	}))
	defer upstream.Close()
	// 两个目标指向同一上游：无论轮转先选谁，首个 attempt 都撞 500，
	// 重试换另一后端后成功，形态与真实重试一致。
	fakeCatalog := inferenceCatalogForURL(upstream.URL)
	fakeCatalog.dispatch.Targets = append(fakeCatalog.dispatch.Targets, catalog.DispatchTarget{
		PhysicalModelID: "physical-1", BackendID: "backend-2", BackendRevision: 1,
		BaseURL: upstream.URL, UpstreamModelID: "physical/model", Weight: 1, MaxConcurrency: 1,
	})
	retryCatalog := &dualBackendCatalog{}
	retryCatalog.dispatch = fakeCatalog.dispatch
	service, err := NewService(retryCatalog, scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}}, chatJSONBody)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", response.Code, response.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if requests != 2 {
		t.Fatalf("upstream requests = %d, want 2 (retry did not happen)", requests)
	}
	assertInflightEmpty(t, service)
}

func TestInflightLifecycleUpstreamFailureNoRetry(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}}, chatJSONBody)
	if response.Code == http.StatusOK {
		t.Fatalf("expected failure, body %s", response.Body.String())
	}
	assertInflightEmpty(t, service)
}

// dualBackendCatalog 放开 fake 凭据仓仅认 backend-1 的限制，供重试路径使用。
type dualBackendCatalog struct {
	fakeInferenceCatalog
}

func (fake *dualBackendCatalog) WithEnabledCredentialAtRevision(
	_ context.Context,
	backendID string,
	revision int64,
	callback func(catalog.CredentialType, []byte) error,
) error {
	if (backendID != "backend-1" && backendID != "backend-2") || revision != 1 {
		return catalog.ErrStaleProbeResult
	}
	return callback(catalog.CredentialNone, nil)
}

// GetDispatchModel 委托内嵌 fake 的静态派发表（dualBackendCatalog 只为
// 放开凭据仓的后端白名单）。

// 客户端中断：tracker 中曾可见该请求，断开后移除。
func TestInflightLifecycleClientDisconnect(t *testing.T) {
	upstreamStarted := make(chan struct{})
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	upstreamDone := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		defer close(upstreamDone)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: " + `{"id":"stream","model":"physical/model","choices":[{"index":0,"delta":{"content":"par"}}]}` + "\n\n"))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(upstreamStarted)
		<-release
	}))
	defer upstream.Close()
	defer finish()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/chat/completions", strings.NewReader(chatStreamBody)).
		WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	done := make(chan int, 1)
	go func() {
		response := httptest.NewRecorder()
		service.ServeChat(response, request, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}})
		done <- response.Code
	}()

	select {
	case <-upstreamStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream did not receive request")
	}
	record := waitForInflightCount(t, service, 1)[0]
	if want := int64((len(chatStreamBody) + 3) / 4); record.InputObserved || record.InputTokens != want {
		t.Errorf("inflight input = %d (observed %v), want estimate %d", record.InputTokens, record.InputObserved, want)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeChat did not return after client disconnect")
	}
	finish() // 先松开上游 handler，再等它退出
	select {
	case <-upstreamDone:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream handler did not return")
	}
	assertInflightEmpty(t, service)
}

// panic 传播路径：forward 闭包 panic 时 proxyInference 的 defer 仍会注销。
func TestInflightLifecyclePanicRemovesRecord(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(upstreamChatJSON()))
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	principal := apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}}
	request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/chat/completions", strings.NewReader(chatJSONBody))
	request.Header.Set("Content-Type", "application/json")

	func() {
		defer func() {
			if recovered := recover(); recovered == nil {
				t.Fatal("expected forward panic to propagate")
			}
		}()
		service.proxyInference(
			httptest.NewRecorder(), request, principal, "logical/chat", 1, tokenEstimate{input: 1, output: 9}, service.now(),
			metering.ProtocolOpenAI, metering.EndpointChatCompletions, false, false, &chatRequest{}, "",
			func(catalog.DispatchTarget) ([]byte, error) { panic("boom") },
			func(http.ResponseWriter, upstreamhttp.StreamingResponse, string, func() time.Time, *InflightRecord) (responseObservation, error) {
				return responseObservation{}, nil
			},
			func(http.ResponseWriter, *http.Request, int, string, string) {},
		)
	}()
	assertInflightEmpty(t, service)
}

// 请求体验证失败：在注册之前返回，tracker 从未出现该请求。
func TestInflightLifecyclePlaceholder400NeverRegisters(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("upstream should not be reached")
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}}, "")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", response.Code)
	}
	assertInflightEmpty(t, service)
}

// 目录解析失败：发生在租约之前，无注册。
func TestInflightLifecycleCatalogRejectNeverRegisters(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("upstream should not be reached")
	}))
	defer upstream.Close()
	fake := inferenceCatalogForURL(upstream.URL)
	fake.dispatchErr = catalog.ErrLogicalModelUnavailable
	service, err := NewService(fake, scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}}, chatJSONBody)
	if response.Code == http.StatusOK {
		t.Fatalf("expected rejection, body %s", response.Body.String())
	}
	assertInflightEmpty(t, service)
}

// 队列饱和路径的结构性排除证据：注册点唯一且位于租约取得之后
// （service.go proxyInference 内 track == nil 分支），queue_full /
// queue_timeout / 目录错误全部在其之前 return。此处补一条直接证据：
// 目标饱和时请求进入队列等待，取消后 tracker 为空。
func TestInflightLifecycleSaturatedTargetCancelNeverRegisters(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("upstream should not be reached while saturated")
	}))
	defer upstream.Close()
	broker := scheduler.NewBroker()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), broker, Options{})
	if err != nil {
		t.Fatal(err)
	}
	// 直接占满唯一目标（MaxConcurrency=1），占住期间服务请求只能排队。
	candidates := schedulerCandidates(inferenceCatalogForURL(upstream.URL).dispatch)
	lease, err := broker.AcquireForSession(context.Background(), candidates, 1, 3, "holder", "")
	if err != nil {
		t.Fatalf("holder lease: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/chat/completions", strings.NewReader(chatJSONBody)).
		WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	done := make(chan int, 1)
	go func() {
		response := httptest.NewRecorder()
		service.ServeChat(response, request, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{"logical-1"}})
		done <- response.Code
	}()
	// 等待者已入队（broker 有 1 个 waiter）后取消客户端请求。
	deadline := time.Now().Add(2 * time.Second)
	for {
		if len(broker.Waiters()) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiter never queued: %+v", broker.Waiters())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
		// 取消发生在租约取得之前：处理器直接返回且不写响应体
		// （recorder 默认 200），关键断言是 tracker 无残留。
	case <-time.After(5 * time.Second):
		t.Fatal("ServeChat did not return after cancel")
	}
	lease.Release()
	assertInflightEmpty(t, service)
}
