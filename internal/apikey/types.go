package apikey

import "errors"

type Scope string

const (
	ScopeOpenAI Scope = "openai"
	ScopeClaude Scope = "claude"
)

const MaximumManagementInteger int64 = 9_007_199_254_740_991
const MaximumExpiryMillis int64 = 253_402_300_799_999

type Status string

const (
	StatusActive  Status = "active"
	StatusRevoked Status = "revoked"
)

// Limits are configuration snapshots. Nil means unlimited; non-nil values
// must be positive. Enforcement is implemented by the scheduling slice.
type Limits struct {
	MaxConcurrency    *int64
	RequestsPerMinute *int64
	TokensPerMinute   *int64
	DailyTokenLimit   *int64
	MonthlyTokenLimit *int64
}

// Resource is safe for ordinary management responses. PublicID, digest,
// envelope metadata, ciphertext, and raw key are intentionally absent.
type Resource struct {
	ID          string
	Name        string
	Prefix      string
	Priority    int
	Status      Status
	Paused      bool
	Scopes      []Scope
	ModelGrants []string
	ExpiresAt   *int64
	Limits      Limits
	Revision    int64
	CreatedAt   int64
	UpdatedAt   int64
	RevokedAt   *int64
}

type CreateInput struct {
	Name        string
	Priority    int
	Scopes      []Scope
	ModelGrants []string
	ExpiresAt   *int64
	Limits      Limits
}

// UpdateInput is a complete replacement of mutable API Key configuration.
// HTTP PATCH adapters can merge omitted fields with the current Resource.
type UpdateInput = CreateInput

// Issued owns Raw. The caller must Clear it immediately after writing the
// no-store creation, rotation, or reveal response.
type Issued struct {
	Resource Resource
	Raw      []byte
}

// Principal is the immutable inference authorization snapshot. It contains
// no raw key, public id, digest, or encrypted credential material.
type Principal struct {
	GroupID         string
	APIKeyID        string
	Revision        int64
	Priority        int
	Scopes          []Scope
	ModelGrants     []string
	Limits          Limits
	AuthenticatedAt int64
}

type AuditMetadata struct {
	ActorAdminID string
	RequestID    string
	RemoteAddr   string
}

var (
	ErrNotFound         = errors.New("API Key not found")
	ErrConflict         = errors.New("API Key conflict")
	ErrRevisionConflict = errors.New("API Key revision conflict")
	ErrNoChanges        = errors.New("API Key update has no changes")
	ErrRevealForbidden  = errors.New("API Key cannot be revealed")
	// Purge 语义错误（0.2.9）：清除仅允许已撤销且无财务/请求留痕的 Key。
	ErrNotRevoked     = errors.New("API Key is not revoked")
	ErrKeyHasBilling  = errors.New("API Key has billing history")
	ErrKeyHasRequests = errors.New("API Key has retained request records")
)

// RevokedKey 是已撤销 Key 的精简视图：供管理面板评估与执行数据清除。
type RevokedKey struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Prefix    string `json:"prefix"`
	RevokedAt *int64 `json:"revoked_at"`
	Purgeable bool   `json:"purgeable"`
	BlockedBy string `json:"blocked_by"`
}
