package metering

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

func TestOverviewUsesLiveEligibilityAndRollingWindow(t *testing.T) {
	f := newMeteringFixture(t)
	ctx := context.Background()
	now := *f.clock
	for _, accepted := range []time.Time{now.Add(-25 * time.Hour), now.Add(-24 * time.Hour), now.Add(-time.Second), now} {
		*f.clock = accepted
		_, err := f.repository.BeginRequest(ctx, BeginRequestInput{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI, Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", AcceptedAt: accepted})
		if err != nil {
			t.Fatal(err)
		}
	}
	*f.clock = now
	catalogRepo, err := catalog.NewRepository(f.database.DB(), bytes.Repeat([]byte{7}, 32), catalog.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	healthy, err := catalogRepo.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{
		Name: "Verified", BaseURL: "http://127.0.0.1:8002", ConfiguredProvider: catalog.ProviderVLLM, Credential: catalog.NoCredential(),
		Probe: catalog.VerifiedProbeSnapshot{
			ObservedAt: now, EffectiveProvider: catalog.ProviderVLLM, ProviderConfidence: catalog.ConfidenceHigh,
			HealthState: catalog.HealthHealthy, ReasonCode: "probe_ok", Models: catalog.ModelDiscoveryResult{Complete: true},
			ProviderEvidence: []catalog.ProviderEvidence{{Provider: catalog.ProviderVLLM, Source: catalog.EvidenceSourceVersion, Code: catalog.EvidenceCodeVLLMVersion, Confidence: catalog.ConfidenceHigh, ObservedAt: now, Summary: "vLLM version contract matched"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.repository.QueryOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Backends != 3 || result.HealthyBackends != 1 || result.ActiveKeys != 1 || result.Usage.Requests != 2 || result.Usage.TotalTokens != 0 || result.Usage.AverageTTFTUS != nil || result.To-result.From != int64(24*time.Hour/time.Millisecond) {
		t.Fatalf("overview=%+v", result)
	}
	if _, err := f.database.DB().ExecContext(ctx, `UPDATE api_keys SET expires_at=?, revision=revision+1 WHERE id='key-1'`, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := catalogRepo.Disable(ctx, healthy.ID, healthy.Revision); err != nil {
		t.Fatal(err)
	}
	result, err = f.repository.QueryOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.HealthyBackends != 0 || result.ActiveKeys != 0 {
		t.Fatalf("disabled backend/expired key counted: %+v", result)
	}
}
