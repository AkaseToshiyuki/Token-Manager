package metering

import (
	"errors"
	"time"
)

type Protocol string

const (
	ProtocolOpenAI Protocol = "openai"
	ProtocolClaude Protocol = "claude"
)

type Endpoint string

const (
	EndpointChatCompletions Endpoint = "chat_completions"
	EndpointMessages        Endpoint = "messages"
	EndpointResponses       Endpoint = "responses"
)

type FinalStatus string

const (
	StatusSucceeded FinalStatus = "succeeded"
	StatusFailed    FinalStatus = "failed"
	StatusCanceled  FinalStatus = "canceled"
)

type UsageSource string

const (
	UsageUpstream         UsageSource = "upstream"
	UsageTokenizer        UsageSource = "tokenizer"
	UsageObservedEstimate UsageSource = "observed_estimate"
)

type UsageAccuracy string

const (
	UsageExact     UsageAccuracy = "exact"
	UsageEstimated UsageAccuracy = "estimated"
)

type TimingAccuracy string

const (
	TimingUnknown     TimingAccuracy = "unknown"
	TimingExact       TimingAccuracy = "exact"
	TimingApproximate TimingAccuracy = "approximate"
)

type BeginRequestInput struct {
	APIKeyID            string
	APIKeyRevision      int64
	Protocol            Protocol
	Endpoint            Endpoint
	LogicalModelID      string
	Priority            int
	AcceptedAt          time.Time
	QuotaReservedTokens int64
}

type Request struct {
	ID       string
	QueuedAt time.Time
}

type RetryAttempt struct {
	ID             string
	ErrorCode      string
	UpstreamStatus *int
	CompletedAt    time.Time
}

type BeginAttemptInput struct {
	Previous        *RetryAttempt
	RequestID       string
	BackendID       string
	BackendRevision int64
	PhysicalModelID string
}

type Attempt struct {
	ID           string
	AttemptIndex int
	StartedAt    time.Time
}

type Usage struct {
	InputTokens  int64
	OutputTokens int64
	// CachedInputTokens 是提示词缓存命中读数，仅参与计费口径，
	// 计费时会被钳制到 InputTokens 内；上游未报告缓存明细时为 0。
	CachedInputTokens int64
	Source            UsageSource
	Accuracy          UsageAccuracy
}

type FinalizeInput struct {
	// Previous is set only when a failed attempt was to be retried but
	// the alternate never started. Its outcome differs from the request.
	Previous       *RetryAttempt
	RequestID      string
	AttemptID      string
	Status         FinalStatus
	HTTPStatus     int
	UpstreamStatus *int
	ErrorCode      string
	LastTokenAt    *time.Time
	FirstTokenAt   *time.Time
	CompletedAt    time.Time
	Usage          *Usage
	TimingAccuracy TimingAccuracy
}

var (
	ErrInvalidInput         = errors.New("invalid metering input")
	ErrNotFound             = errors.New("metering record not found")
	ErrInvalidTransition    = errors.New("invalid metering lifecycle transition")
	ErrFinalizationConflict = errors.New("metering finalization conflict")
)
