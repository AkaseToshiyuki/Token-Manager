package app

import (
	"context"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"testing"
	"time"
)

func TestStartupRecoversQueuedRequest(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	a, err := New(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"INSERT INTO logical_models(id,name,enabled,revision,created_at,updated_at) VALUES ('logical-1','unit',1,1,1,1)",
		"INSERT INTO api_keys(id,name,public_id,priority,status,revision,created_at,updated_at) VALUES ('key-1','Unit','AbCdEfGhIjKlMnOp',3,'active',1,1,1)",
	} {
		if _, err = a.store.DB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	accepted := time.Now()
	req, err := a.metering.BeginRequest(ctx, metering.BeginRequestInput{APIKeyID: "key-1", APIKeyRevision: 1, Protocol: metering.ProtocolOpenAI, Endpoint: metering.EndpointChatCompletions, LogicalModelID: "logical-1", AcceptedAt: accepted, QuotaReservedTokens: 512})
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if err = restarted.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var status string
	if err = restarted.store.DB().QueryRow("SELECT status FROM logical_requests WHERE id=?", req.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	pending := restarted.schedulerBroker.QueueSnapshot().Waiting
	_, tokens, err := restarted.metering.UsageTotals(ctx, "key-1", accepted.Add(-time.Hour), accepted.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("application_ready=%t actual_waiters=%d persisted_request=%s quota_baseline=%d", restarted.Ready(), pending, status, tokens)
	if status != "failed" || tokens != 0 || pending != 0 {
		t.Error("orphaned pre-dispatch request remains queued after startup")
	}
}
