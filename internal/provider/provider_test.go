package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeCall struct {
	path  string
	limit int64
}

type fakeResult struct {
	response HTTPResponse
	err      error
}

type fakeProbeClient struct {
	mu      sync.Mutex
	results map[string]fakeResult
	calls   []fakeCall
}

func (client *fakeProbeClient) Get(_ context.Context, path string, limit int64) (HTTPResponse, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.calls = append(client.calls, fakeCall{path: path, limit: limit})
	result, exists := client.results[path]
	if !exists {
		return HTTPResponse{StatusCode: 404}, nil
	}
	result.response.Body = append([]byte(nil), result.response.Body...)
	return result.response, result.err
}

func (client *fakeProbeClient) observedCalls() []fakeCall {
	client.mu.Lock()
	defer client.mu.Unlock()
	return append([]fakeCall(nil), client.calls...)
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	document, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func fakeWith(path string, status int, body []byte) *fakeProbeClient {
	return &fakeProbeClient{results: map[string]fakeResult{
		path: {response: HTTPResponse{StatusCode: status, Body: body}},
	}}
}

func TestContractFixturesMatchFrozenAdapters(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		adapter    Adapter
		path       string
		fixture    string
		confidence Confidence
	}{
		{name: "vllm v0.27.1", adapter: NewVLLMAdapter(), path: versionPath, fixture: "vllm_version_v0.27.1.json", confidence: ConfidenceHigh},
		{name: "llama.cpp 10bf611e", adapter: NewLlamaCPPAdapter(), path: propsPath, fixture: "llama_props_10bf611e.json", confidence: ConfidenceHigh},
		{name: "generic OpenAI", adapter: NewGenericOpenAIAdapter(), path: modelsPath, fixture: "openai_models_minimal.json", confidence: ConfidenceLow},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := fakeWith(test.path, 200, fixture(t, test.fixture))
			detection, err := test.adapter.Fingerprint(context.Background(), client)
			if err != nil {
				t.Fatal(err)
			}
			if !detection.Matched || detection.Provider != test.adapter.Kind() || detection.Confidence != test.confidence {
				t.Fatalf("unexpected detection: %+v", detection)
			}
			if strings.Contains(detection.Summary, "0.8.5") || strings.Contains(detection.Summary, "fixture") {
				t.Fatalf("summary must be fixed rather than upstream-derived: %q", detection.Summary)
			}
		})
	}
}

func TestLlamaHealthFixture(t *testing.T) {
	t.Parallel()
	client := fakeWith(healthPath, 200, fixture(t, "llama_health_10bf611e.json"))
	observation, err := NewLlamaCPPAdapter().CheckHealth(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	assertObservation(t, observation, HealthSuccess, ReasonProbeOK)
}

func TestAutoDetectUsesFrozenOrderAndConfidence(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		results   map[string]fakeResult
		want      Kind
		wantCalls []fakeCall
	}{
		{
			name: "vllm wins immediately",
			results: map[string]fakeResult{
				versionPath: {response: HTTPResponse{StatusCode: 200, Body: fixture(t, "vllm_version_v0.27.1.json")}},
			},
			want:      KindVLLM,
			wantCalls: []fakeCall{{versionPath, MaxFingerprintBodyBytes}},
		},
		{
			name: "llama after vllm mismatch",
			results: map[string]fakeResult{
				versionPath: {response: HTTPResponse{StatusCode: 404}},
				propsPath:   {response: HTTPResponse{StatusCode: 200, Body: fixture(t, "llama_props_10bf611e.json")}},
			},
			want: KindLlamaCPP,
			wantCalls: []fakeCall{
				{versionPath, MaxFingerprintBodyBytes},
				{propsPath, MaxFingerprintBodyBytes},
			},
		},
		{
			name: "generic low confidence fallback",
			results: map[string]fakeResult{
				versionPath: {response: HTTPResponse{StatusCode: 404}},
				propsPath:   {response: HTTPResponse{StatusCode: 404}},
				modelsPath:  {response: HTTPResponse{StatusCode: 200, Body: fixture(t, "openai_models_minimal.json")}},
			},
			want: KindGenericOpenAI,
			wantCalls: []fakeCall{
				{versionPath, MaxFingerprintBodyBytes},
				{propsPath, MaxFingerprintBodyBytes},
				{modelsPath, MaxModelsBodyBytes},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeProbeClient{results: test.results}
			detection, err := AutoDetect(context.Background(), client)
			if err != nil {
				t.Fatal(err)
			}
			if detection.Provider != test.want {
				t.Fatalf("provider = %q, want %q", detection.Provider, test.want)
			}
			test.wantCalls = append([]fakeCall{{modelInfoPath, MaxFingerprintBodyBytes}, {legacyModelInfoPath, MaxFingerprintBodyBytes}}, test.wantCalls...)
			if !reflect.DeepEqual(client.observedCalls(), test.wantCalls) {
				t.Fatalf("calls = %#v, want %#v", client.observedCalls(), test.wantCalls)
			}
		})
	}
}

func TestAutoDetectInconclusive(t *testing.T) {
	t.Parallel()
	client := &fakeProbeClient{results: map[string]fakeResult{
		versionPath: {response: HTTPResponse{StatusCode: 200, Body: []byte(`{"version":1}`)}},
		propsPath:   {response: HTTPResponse{StatusCode: 200, Body: []byte(`{"total_slots":1}`)}},
		modelsPath:  {response: HTTPResponse{StatusCode: 200, Body: []byte(`{"data":null}`)}},
	}}
	_, err := AutoDetect(context.Background(), client)
	assertErrorCode(t, err, CodeDetectionInconclusive)
}

func TestAutoDetectStopsOnSanitizedProbeError(t *testing.T) {
	t.Parallel()
	secret := "Bearer secret-at-http://10.1.2.3"
	client := &fakeProbeClient{results: map[string]fakeResult{
		versionPath: {err: errors.New(secret)},
	}}
	_, err := AutoDetect(context.Background(), client)
	assertErrorCode(t, err, CodeProbeFailed)
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "10.1.2.3") {
		t.Fatalf("error leaks upstream detail: %q", err)
	}
	if len(client.observedCalls()) != 3 {
		t.Fatalf("transport error should stop detection, calls: %#v", client.observedCalls())
	}
}

func TestSelectProviderNeverOverridesManualChoice(t *testing.T) {
	t.Parallel()
	evidence := Detection{
		Matched: true, Provider: KindVLLM, Confidence: ConfidenceHigh,
		Source: EvidenceVersionEndpoint, Code: EvidenceVLLMVersionJSON,
		Summary: "vLLM version contract matched",
	}
	selection, err := SelectProvider(KindLlamaCPP, evidence)
	if err != nil {
		t.Fatal(err)
	}
	if selection.Effective != KindLlamaCPP || !selection.Mismatch {
		t.Fatalf("manual selection was not preserved: %+v", selection)
	}

	selection, err = SelectProvider(KindVLLM, evidence)
	if err != nil {
		t.Fatal(err)
	}
	if selection.Effective != KindVLLM || selection.Mismatch {
		t.Fatalf("matching manual selection is wrong: %+v", selection)
	}

	selection, err = SelectProvider(KindGenericOpenAI, Detection{})
	if err != nil || selection.Effective != KindGenericOpenAI || selection.Mismatch {
		t.Fatalf("manual selection must work without evidence: selection=%+v err=%v", selection, err)
	}
	selection, err = SelectProvider(KindGenericOpenAI, Detection{
		Matched: true, Provider: KindVLLM, Confidence: ConfidenceHigh,
		Source: EvidenceVersionEndpoint, Code: EvidenceVLLMVersionJSON,
		Summary: "attacker-controlled secret",
	})
	if err != nil || selection.Effective != KindGenericOpenAI || selection.Evidence != (Detection{}) {
		t.Fatalf("invalid evidence must be dropped without overriding manual choice: selection=%+v err=%v", selection, err)
	}
}

func TestSelectProviderAutoRequiresCanonicalEvidence(t *testing.T) {
	t.Parallel()
	valid := Detection{
		Matched: true, Provider: KindGenericOpenAI, Confidence: ConfidenceLow,
		Source: EvidenceModelsEndpoint, Code: EvidenceOpenAIModels,
		Summary: "OpenAI models contract matched",
	}
	selection, err := SelectProvider(KindAuto, valid)
	if err != nil || selection.Effective != KindGenericOpenAI {
		t.Fatalf("valid selection: %+v, %v", selection, err)
	}

	invalid := []Detection{
		{},
		{Matched: true, Provider: KindAuto, Confidence: ConfidenceHigh},
		{Matched: true, Provider: KindGenericOpenAI, Confidence: ConfidenceHigh, Source: EvidenceModelsEndpoint, Code: EvidenceOpenAIModels},
		{Matched: true, Provider: KindVLLM, Confidence: ConfidenceHigh, Source: EvidencePropsEndpoint, Code: EvidenceVLLMVersionJSON},
		{Matched: true, Provider: KindVLLM, Confidence: ConfidenceHigh, Source: EvidenceVersionEndpoint, Code: EvidenceVLLMVersionJSON, Summary: "upstream-derived"},
	}
	for _, evidence := range invalid {
		if _, err := SelectProvider(KindAuto, evidence); errorCode(err) != CodeDetectionInconclusive {
			t.Fatalf("evidence %+v returned %v", evidence, err)
		}
	}
	if _, err := SelectProvider(Kind("other"), valid); errorCode(err) != CodeInvalidProvider {
		t.Fatalf("invalid provider returned %v", err)
	}
}

func TestSelectProviderAcceptsReservedMediumConfidence(t *testing.T) {
	t.Parallel()
	evidence := Detection{
		Matched: true, Provider: KindLlamaCPP, Confidence: ConfidenceMedium,
		Source: EvidencePropsEndpoint, Code: EvidenceLlamaPropsJSON,
		Summary: "llama.cpp properties contract matched",
	}
	selection, err := SelectProvider(KindAuto, evidence)
	if err != nil || selection.Effective != KindLlamaCPP {
		t.Fatalf("medium-confidence evidence rejected: %+v, %v", selection, err)
	}
}

func TestAdapterFor(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{KindVLLM, KindLlamaCPP, KindGenericOpenAI} {
		adapter, ok := AdapterFor(kind)
		if !ok || adapter.Kind() != kind {
			t.Fatalf("AdapterFor(%q) = %v, %v", kind, adapter, ok)
		}
	}
	if adapter, ok := AdapterFor(KindAuto); ok || adapter != nil {
		t.Fatalf("auto is not an adapter: %v, %v", adapter, ok)
	}
}

func TestProviderHealthClassification(t *testing.T) {
	t.Parallel()
	validModels := fixture(t, "openai_models_minimal.json")
	tests := []struct {
		name    string
		adapter Adapter
		path    string
		status  int
		body    []byte
		signal  HealthSignal
		reason  HealthReason
	}{
		{name: "llama ok", adapter: NewLlamaCPPAdapter(), path: healthPath, status: 200, body: []byte(`{"status":"ok"}`), signal: HealthSuccess, reason: ReasonProbeOK},
		{name: "llama loading", adapter: NewLlamaCPPAdapter(), path: healthPath, status: 503, body: []byte(`private body`), signal: HealthHardFailure, reason: ReasonLoading},
		{name: "llama malformed", adapter: NewLlamaCPPAdapter(), path: healthPath, status: 200, body: []byte(`{"status":"ready"}`), signal: HealthHardFailure, reason: ReasonInvalidResponse},
		{name: "llama must be exactly 200", adapter: NewLlamaCPPAdapter(), path: healthPath, status: 204, signal: HealthHardFailure, reason: ReasonUnexpectedStatus},
		{name: "vllm empty 200", adapter: NewVLLMAdapter(), path: healthPath, status: 200, signal: HealthSuccess, reason: ReasonProbeOK},
		{name: "vllm empty 204", adapter: NewVLLMAdapter(), path: healthPath, status: 204, signal: HealthSuccess, reason: ReasonProbeOK},
		{name: "generic valid models", adapter: NewGenericOpenAIAdapter(), path: modelsPath, status: 200, body: validModels, signal: HealthSuccess, reason: ReasonProbeOK},
		{name: "generic invalid models", adapter: NewGenericOpenAIAdapter(), path: modelsPath, status: 200, body: []byte(`{"data":null}`), signal: HealthHardFailure, reason: ReasonInvalidResponse},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			observation, err := test.adapter.CheckHealth(context.Background(), fakeWith(test.path, test.status, test.body))
			if err != nil {
				t.Fatal(err)
			}
			assertObservation(t, observation, test.signal, test.reason)
		})
	}
}

func TestCommonHealthStatusClassification(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status int
		signal HealthSignal
		reason HealthReason
	}{
		{status: 429, signal: HealthSoftOverload, reason: ReasonOverloaded},
		{status: 401, signal: HealthHardFailure, reason: ReasonAuthenticationFailed},
		{status: 403, signal: HealthHardFailure, reason: ReasonAuthenticationFailed},
		{status: 500, signal: HealthHardFailure, reason: ReasonUpstreamServerError},
		{status: 599, signal: HealthHardFailure, reason: ReasonUpstreamServerError},
		{status: 404, signal: HealthHardFailure, reason: ReasonUnexpectedStatus},
	}
	for _, adapter := range []Adapter{NewVLLMAdapter(), NewLlamaCPPAdapter(), NewGenericOpenAIAdapter()} {
		for _, test := range tests {
			name := fmt.Sprintf("%s/%d", adapter.Kind(), test.status)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				path := healthPath
				if adapter.Kind() == KindGenericOpenAI {
					path = modelsPath
				}
				observation, err := adapter.CheckHealth(context.Background(), fakeWith(path, test.status, []byte(`not logged`)))
				if err != nil {
					t.Fatal(err)
				}
				assertObservation(t, observation, test.signal, test.reason)
			})
		}
	}
}

func TestHealthTransportAndBoundFailuresAreSafe(t *testing.T) {
	t.Parallel()
	client := &fakeProbeClient{results: map[string]fakeResult{
		healthPath: {err: errors.New("secret response at http://internal.example")},
	}}
	observation, err := NewVLLMAdapter().CheckHealth(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	assertObservation(t, observation, HealthHardFailure, ReasonTransportFailure)

	oversized := make([]byte, MaxFingerprintBodyBytes+1)
	observation, err = NewVLLMAdapter().CheckHealth(context.Background(), fakeWith(healthPath, 200, oversized))
	if err != nil {
		t.Fatal(err)
	}
	assertObservation(t, observation, HealthHardFailure, ReasonInvalidResponse)
}

func TestClassifiedProbeFailuresPreserveSafeHealthMeaning(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		code   ErrorCode
		reason HealthReason
	}{
		{name: "timeout", code: CodeProbeTimeout, reason: ReasonTimeout},
		{name: "TLS", code: CodeProbeTLSFailed, reason: ReasonTransportFailure},
		{name: "destination", code: CodeDestinationDenied, reason: ReasonTransportFailure},
		{name: "redirect", code: CodeRedirectForbidden, reason: ReasonTransportFailure},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeProbeClient{results: map[string]fakeResult{
				healthPath: {err: NewProbeFailure(test.code)},
			}}
			observation, err := NewVLLMAdapter().CheckHealth(context.Background(), client)
			if err != nil {
				t.Fatal(err)
			}
			assertObservation(t, observation, HealthHardFailure, test.reason)
		})
	}

	if got := errorCode(NewProbeFailure(CodeAuthenticationFailed)); got != CodeProbeFailed {
		t.Fatalf("non-probe code escaped constructor: %q", got)
	}
}

func TestCanceledHealthProbeIsNotAHealthSignal(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := &fakeProbeClient{results: map[string]fakeResult{healthPath: {err: context.Canceled}}}
	observation, err := NewVLLMAdapter().CheckHealth(ctx, client)
	assertErrorCode(t, err, CodeProbeCanceled)
	if observation != (HealthObservation{}) {
		t.Fatalf("cancellation must not synthesize health: %+v", observation)
	}
}

func TestProbeDiscardsResponseWhenClientIgnoresCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := fakeWith(healthPath, 200, nil)
	observation, err := NewVLLMAdapter().CheckHealth(ctx, client)
	assertErrorCode(t, err, CodeProbeCanceled)
	if observation != (HealthObservation{}) || len(client.observedCalls()) != 0 {
		t.Fatalf("pre-canceled context reached client or produced health: observation=%+v calls=%#v", observation, client.observedCalls())
	}
}

func TestExpiredDeadlineIsHardTimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	client := fakeWith(healthPath, 200, nil)
	observation, err := NewVLLMAdapter().CheckHealth(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	assertObservation(t, observation, HealthHardFailure, ReasonTimeout)
	if len(client.observedCalls()) != 0 {
		t.Fatalf("expired context reached client: %#v", client.observedCalls())
	}
}

func TestAllAdaptersUseUnifiedModelDiscovery(t *testing.T) {
	t.Parallel()
	want := []Model{{ID: "Qwen2.5-7B-Instruct", OwnedBy: "fixture-owner"}, {ID: "Case-Sensitive-Model"}}
	for _, adapter := range []Adapter{NewVLLMAdapter(), NewLlamaCPPAdapter(), NewGenericOpenAIAdapter()} {
		t.Run(string(adapter.Kind()), func(t *testing.T) {
			t.Parallel()
			client := fakeWith(modelsPath, 200, fixture(t, "openai_models_minimal.json"))
			discovery, err := adapter.DiscoverModels(context.Background(), client)
			if err != nil {
				t.Fatal(err)
			}
			if !discovery.Complete || !reflect.DeepEqual(discovery.Models, want) {
				t.Fatalf("discovery = %#v, want %#v", discovery, want)
			}
			if calls := client.observedCalls(); !reflect.DeepEqual(calls, []fakeCall{{modelsPath, MaxModelsBodyBytes}}) {
				t.Fatalf("calls = %#v", calls)
			}
		})
	}
}

func TestDiscoveryStatusErrors(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]ErrorCode{
		401: CodeAuthenticationFailed,
		403: CodeAuthenticationFailed,
		429: CodeOverloaded,
		404: CodeUnexpectedStatus,
		500: CodeUnexpectedStatus,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			_, err := NewVLLMAdapter().DiscoverModels(context.Background(), fakeWith(modelsPath, status, []byte("sensitive body")))
			assertErrorCode(t, err, want)
			if strings.Contains(err.Error(), "sensitive") {
				t.Fatalf("error leaks body: %q", err)
			}
		})
	}
}

func TestDiscoveryRejectsInvalidContractsAtomically(t *testing.T) {
	t.Parallel()
	longID := strings.Repeat("x", maxModelIDBytes+1)
	longOwner := strings.Repeat("o", maxOwnedByBytes+1)
	tests := map[string]string{
		"top-level array":       `[]`,
		"missing data":          `{}`,
		"null data":             `{"data":null}`,
		"wrong data type":       `{"data":{}}`,
		"non-object item":       `{"data":["model"]}`,
		"missing id":            `{"data":[{}]}`,
		"empty id":              `{"data":[{"id":""}]}`,
		"id wrong type":         `{"data":[{"id":7}]}`,
		"id too long":           `{"data":[{"id":"` + longID + `"}]}`,
		"owned_by wrong type":   `{"data":[{"id":"a","owned_by":7}]}`,
		"owned_by null":         `{"data":[{"id":"a","owned_by":null}]}`,
		"owned_by too long":     `{"data":[{"id":"a","owned_by":"` + longOwner + `"}]}`,
		"duplicate model id":    `{"data":[{"id":"a"},{"id":"a"}]}`,
		"case-sensitive exact":  `{"data":[{"id":"A"},{"id":"A"}]}`,
		"trailing document":     `{"data":[]} {"data":[]}`,
		"duplicate top member":  `{"data":[],"data":[]}`,
		"duplicate item member": `{"data":[{"id":"a","id":"b"}]}`,
	}
	for name, document := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			discovery, err := NewVLLMAdapter().DiscoverModels(context.Background(), fakeWith(modelsPath, 200, []byte(document)))
			assertErrorCode(t, err, CodeInvalidResponse)
			if discovery.Complete || len(discovery.Models) != 0 {
				t.Fatalf("partial discovery escaped: %+v", discovery)
			}
		})
	}
}

func TestDiscoveryBoundaries(t *testing.T) {
	t.Parallel()
	validID := strings.Repeat("i", maxModelIDBytes)
	validOwner := strings.Repeat("o", maxOwnedByBytes)
	discovery, err := parseModels([]byte(`{"data":[{"id":"` + validID + `","owned_by":"` + validOwner + `"},{"id":"case"},{"id":"CASE"}]}`))
	if err != nil || !discovery.Complete || len(discovery.Models) != 3 {
		t.Fatalf("valid boundary rejected: %+v, %v", discovery, err)
	}

	buildModels := func(count int) []byte {
		var builder strings.Builder
		builder.WriteString(`{"data":[`)
		for index := 0; index < count; index++ {
			if index > 0 {
				builder.WriteByte(',')
			}
			fmt.Fprintf(&builder, `{"id":"m%d"}`, index)
		}
		builder.WriteString(`]}`)
		return []byte(builder.String())
	}
	exactLimit, err := parseModels(buildModels(MaxDiscoveredModels))
	if err != nil || len(exactLimit.Models) != MaxDiscoveredModels {
		t.Fatalf("exact model limit rejected: count=%d err=%v", len(exactLimit.Models), err)
	}

	_, err = parseModels(buildModels(MaxDiscoveredModels + 1))
	assertErrorCode(t, err, CodeInvalidResponse)
}

func TestDiscoveryExtractsOnlyAllowlistedContextWindow(t *testing.T) {
	t.Parallel()
	discovery, err := parseModels([]byte(`{"data":[
        {"id":"vllm","max_model_len":32768,"private":"ignored"},
        {"id":"generic","context_length":8192},
        {"id":"llama","meta":{"n_ctx_train":4096,"secret":"ignored"}},
        {"id":"invalid","max_model_len":"huge","meta":{"n_ctx_train":0}}
    ]}`))
	if err != nil || len(discovery.Models) != 4 {
		t.Fatalf("context metadata discovery = %+v, %v", discovery, err)
	}
	want := []int64{32768, 8192, 4096}
	for index, expected := range want {
		if discovery.Models[index].ContextWindowTokens == nil ||
			*discovery.Models[index].ContextWindowTokens != expected {
			t.Fatalf("model %d context = %+v, want %d", index, discovery.Models[index], expected)
		}
	}
	if discovery.Models[3].ContextWindowTokens != nil {
		t.Fatalf("invalid context metadata accepted: %+v", discovery.Models[3])
	}
}

func TestDiscoveryRejectsOversizedBodyEvenIfClientViolatesInterface(t *testing.T) {
	t.Parallel()
	oversized := make([]byte, MaxModelsBodyBytes+1)
	_, err := NewGenericOpenAIAdapter().DiscoverModels(context.Background(), fakeWith(modelsPath, 200, oversized))
	assertErrorCode(t, err, CodeResponseTooLarge)
}

func TestStrictJSONRejectsInvalidUTF8AndExcessiveDepth(t *testing.T) {
	t.Parallel()
	invalidUTF8 := []byte{'{', '"', 'd', 'a', 't', 'a', '"', ':', '[', '"', 0xff, '"', ']', '}'}
	_, err := parseModels(invalidUTF8)
	assertErrorCode(t, err, CodeInvalidResponse)

	deep := []byte(strings.Repeat("[", maxJSONDepth+2) + "0" + strings.Repeat("]", maxJSONDepth+2))
	if validateStrictJSON(deep) == nil {
		t.Fatal("excessive nesting accepted")
	}
}

func TestStrictJSONUnicodeAndControlPolicy(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"lone high surrogate": `{"data":[{"id":"\uD800"}]}`,
		"lone low surrogate":  `{"data":[{"id":"\uDC00"}]}`,
		"mismatched pair":     `{"data":[{"id":"\uD800\u0041"}]}`,
		"raw control":         "{\"data\":[{\"id\":\"a\n b\"}]}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := parseModels([]byte(document))
			assertErrorCode(t, err, CodeInvalidResponse)
		})
	}

	discovery, err := parseModels([]byte(`{"data":[{"id":"\uD83D\uDE80"},{"id":"\u0000"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(discovery.Models) != 2 || discovery.Models[0].ID != "🚀" || discovery.Models[1].ID != "\x00" {
		t.Fatalf("valid JSON escapes were not decoded predictably: %#v", discovery.Models)
	}
}

func TestFingerprintStatusPolicy(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]ErrorCode{
		401: CodeAuthenticationFailed,
		403: CodeAuthenticationFailed,
		429: CodeOverloaded,
		500: CodeUnexpectedStatus,
		503: CodeUnexpectedStatus,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			client := fakeWith(versionPath, status, []byte(`untrusted body`))
			_, err := AutoDetect(context.Background(), client)
			assertErrorCode(t, err, want)
			if len(client.observedCalls()) != 3 {
				t.Fatalf("actionable status must stop detection: %#v", client.observedCalls())
			}
		})
	}

	client := &fakeProbeClient{results: map[string]fakeResult{
		versionPath: {response: HTTPResponse{StatusCode: 501}},
		propsPath:   {response: HTTPResponse{StatusCode: 501}},
		modelsPath:  {response: HTTPResponse{StatusCode: 200, Body: fixture(t, "openai_models_minimal.json")}},
	}}
	detection, err := AutoDetect(context.Background(), client)
	if err != nil || detection.Provider != KindGenericOpenAI {
		t.Fatalf("501 should mean unsupported fingerprint endpoint: %+v, %v", detection, err)
	}
}

func TestFingerprintContractValidation(t *testing.T) {
	t.Parallel()
	vllmInvalid := []string{
		`{}`, `{"version":1}`, `{"version":""}`, `{"version":"latest"}`,
		`{"version":"0.8.5","version":"0.8.6"}`, `{"version":"0.8.5"} trailing`,
	}
	for _, document := range vllmInvalid {
		detection, err := NewVLLMAdapter().Fingerprint(context.Background(), fakeWith(versionPath, 200, []byte(document)))
		if err != nil || detection.Matched {
			t.Fatalf("vLLM invalid document matched: %q => %+v, %v", document, detection, err)
		}
	}

	llamaInvalid := []string{
		`{}`, `{"total_slots":1}`, `{"total_slots":0,"default_generation_settings":{"n_ctx":4096}}`,
		`{"total_slots":1.5,"default_generation_settings":{"n_ctx":4096}}`,
		`{"total_slots":1,"default_generation_settings":{"n_ctx":0}}`,
		`{"total_slots":1,"default_generation_settings":{"n_ctx":"4096"}}`,
	}
	for _, document := range llamaInvalid {
		detection, err := NewLlamaCPPAdapter().Fingerprint(context.Background(), fakeWith(propsPath, 200, []byte(document)))
		if err != nil || detection.Matched {
			t.Fatalf("llama invalid document matched: %q => %+v, %v", document, detection, err)
		}
	}
}

func TestOptionalEndpointsAreNeverProbed(t *testing.T) {
	t.Parallel()
	client := fakeWith(healthPath, 200, nil)
	if _, err := NewVLLMAdapter().CheckHealth(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	for _, call := range client.observedCalls() {
		if call.path == "/slots" || call.path == "/load" || call.path == "/metrics" {
			t.Fatalf("optional endpoint was probed: %#v", call)
		}
	}
}

func assertObservation(t *testing.T, got HealthObservation, signal HealthSignal, reason HealthReason) {
	t.Helper()
	if got.Signal != signal || got.Reason != reason {
		t.Fatalf("observation = %+v, want %s/%s", got, signal, reason)
	}
}

func assertErrorCode(t *testing.T, err error, want ErrorCode) {
	t.Helper()
	if got := errorCode(err); got != want {
		t.Fatalf("error code = %q, want %q (error %v)", got, want, err)
	}
}

func errorCode(err error) ErrorCode {
	code, _ := CodeOf(err)
	return code
}
