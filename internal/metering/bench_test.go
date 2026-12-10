package metering

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// 0.2.10 性能审计基准：推理请求的计量 INSERT 热路径（BeginRequest →
// BeginAttempt → MarkFirstToken → Finalize）单请求成本。事务内仅做
// 索引化的最小写入（logical_requests/attempts/usage/hold 释放），
// 无可延迟到请求外的同步工作；此基准用于守护该结论。
func BenchmarkRequestMeteringHotPath(b *testing.B) {
	fixture := newMeteringFixture(b)
	ctx := context.Background()
	clock := fixture.clock
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		accepted := clock.Add(-10 * time.Millisecond)
		request, err := fixture.repository.BeginRequest(ctx, BeginRequestInput{
			APIKeyID: "key-1", APIKeyRevision: 1, Protocol: ProtocolOpenAI,
			Endpoint: EndpointChatCompletions, LogicalModelID: "logical-1", Priority: 3,
			AcceptedAt: accepted,
		})
		if err != nil {
			b.Fatal(err)
		}
		attempt, err := fixture.repository.BeginAttempt(ctx, BeginAttemptInput{
			RequestID: request.ID, BackendID: "backend-1", BackendRevision: 1, PhysicalModelID: "physical-1",
		})
		if err != nil {
			b.Fatal(err)
		}
		*clock = clock.Add(10 * time.Millisecond)
		first := *clock
		if err := fixture.repository.MarkFirstToken(ctx, request.ID, attempt.ID, first); err != nil {
			b.Fatal(err)
		}
		*clock = clock.Add(60 * time.Millisecond)
		if err := fixture.repository.Finalize(ctx, FinalizeInput{
			RequestID: request.ID, AttemptID: attempt.ID, Status: StatusSucceeded,
			HTTPStatus: 200, FirstTokenAt: &first, CompletedAt: *clock,
			Usage:          &Usage{InputTokens: 5, OutputTokens: 2, Source: UsageUpstream, Accuracy: UsageExact},
			TimingAccuracy: TimingExact,
		}); err != nil {
			b.Fatal(err)
		}
	}
	fmt.Println("iterations:", b.N)
}
