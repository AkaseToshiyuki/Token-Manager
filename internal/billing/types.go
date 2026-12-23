package billing

import (
	"context"
	"errors"
)

type Status string

const (
	StatusActive   Status = "active"
	StatusArchived Status = "archived"
)

type ModelRate struct {
	LogicalModelID string `json:"logical_model_id"`
	InputRate      int64  `json:"input_rate"`
	OutputRate     int64  `json:"output_rate"`
	// CachedInputRate 为可空缓存命中输入费率：null 继承版本默认，
	// 0 表示命中免费。
	CachedInputRate *int64 `json:"cached_input_rate"`
}

type Version struct {
	ID                     string      `json:"id"`
	PlanID                 string      `json:"plan_id"`
	Version                int64       `json:"version"`
	AllowEstimated         bool        `json:"allow_estimated"`
	DefaultInputRate       int64       `json:"default_input_rate"`
	DefaultOutputRate      int64       `json:"default_output_rate"`
	DefaultCachedInputRate *int64      `json:"default_cached_input_rate"`
	ModelRates             []ModelRate `json:"model_rates"`
	CreatedAt              int64       `json:"created_at"`
}

type Plan struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Currency   string    `json:"currency"`
	Status     Status    `json:"status"`
	Revision   int64     `json:"revision"`
	Versions   []Version `json:"versions"`
	CreatedAt  int64     `json:"created_at"`
	UpdatedAt  int64     `json:"updated_at"`
	ArchivedAt *int64    `json:"archived_at"`
}

type VersionInput struct {
	AllowEstimated         bool
	DefaultInputRate       int64
	DefaultOutputRate      int64
	DefaultCachedInputRate *int64
	ModelRates             []ModelRate
}

// PlanPatchInput 是价格方案改名/归档/恢复的补丁输入；币种不在其中，
// 价格方案币种创建后永久不可变（accepted_at 快照与历史账本依赖它）。
type PlanPatchInput struct {
	Name   *string
	Status *Status
	// Revision 为 CAS 乐观锁：必须等于服务端当前 revision，冲突返回
	// ErrRevisionConflict，成功后 revision 严格 +1。
	Revision int64
}

type CreatePlanInput struct {
	Name     string
	Currency string
	Version  VersionInput
}

type Assignment struct {
	ID               string `json:"id"`
	APIKeyID         string `json:"api_key_id"`
	APIKeyName       string `json:"api_key_name"`
	APIKeyPrefix     string `json:"api_key_prefix"`
	PricingVersionID string `json:"pricing_version_id"`
	PlanID           string `json:"plan_id"`
	PlanName         string `json:"plan_name"`
	PlanVersion      int64  `json:"plan_version"`
	Currency         string `json:"currency"`
	ValidFrom        int64  `json:"valid_from"`
}

// Subject is a read-only historical billing identity, not an API Key capability.
type Subject struct {
	LastUsageAt int64  `json:"last_usage_at"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Prefix      string `json:"prefix"`
	Status      string `json:"status"`
}

type InvoiceStatus string

const InvoiceStatusFinalized InvoiceStatus = "finalized"

type InvoiceLine struct {
	LogicalModelID     string `json:"logical_model_id"`
	LogicalModelName   string `json:"logical_model_name"`
	PricingVersionID   string `json:"pricing_version_id"`
	PricingPlanName    string `json:"pricing_plan_name"`
	PricingPlanVersion int64  `json:"pricing_plan_version"`
	UsageAccuracy      string `json:"usage_accuracy"`
	RequestCount       int64  `json:"request_count"`
	InputTokens        int64  `json:"input_tokens"`
	OutputTokens       int64  `json:"output_tokens"`
	TotalTokens        int64  `json:"total_tokens"`
	CachedInputTokens  int64  `json:"cached_input_tokens"`
	// CachedInputRate 为可空缓存命中输入费率快照；迁移前账本生成的明细为 null。
	CachedInputRate   *int64 `json:"cached_input_rate"`
	CachedInputAmount int64  `json:"cached_input_amount"`
	InputRate         int64  `json:"input_rate"`
	OutputRate        int64  `json:"output_rate"`
	InputAmount       int64  `json:"input_amount"`
	OutputAmount      int64  `json:"output_amount"`
	TotalAmount       int64  `json:"total_amount"`
}

type Invoice struct {
	NetAmount         int64         `json:"net_amount"`
	Voided            bool          `json:"voided"`
	AdjustmentCount   int           `json:"adjustment_count"`
	Adjustments       []Adjustment  `json:"adjustments,omitempty"`
	ID                string        `json:"id"`
	APIKeyID          string        `json:"api_key_id"`
	APIKeyName        string        `json:"api_key_name"`
	APIKeyPrefix      string        `json:"api_key_prefix"`
	Currency          string        `json:"currency"`
	PeriodStart       int64         `json:"period_start"`
	PeriodEnd         int64         `json:"period_end"`
	Status            InvoiceStatus `json:"status"`
	RequestCount      int64         `json:"request_count"`
	InputTokens       int64         `json:"input_tokens"`
	OutputTokens      int64         `json:"output_tokens"`
	TotalTokens       int64         `json:"total_tokens"`
	CachedInputTokens int64         `json:"cached_input_tokens"`
	InputAmount       int64         `json:"input_amount"`
	OutputAmount      int64         `json:"output_amount"`
	TotalAmount       int64         `json:"total_amount"`
	CreatedByAdminID  string        `json:"created_by_admin_id"`
	CreatedAt         int64         `json:"created_at"`
	FinalizedAt       int64         `json:"finalized_at"`
	Lines             []InvoiceLine `json:"lines,omitempty"`
}

type GenerateInvoiceInput struct {
	APIKeyID    string
	Currency    string
	PeriodStart int64
	PeriodEnd   int64
}

type AuditMetadata struct {
	ActorAdminID string
	RequestID    string
	RemoteAddr   string
}

type auditContextKey struct{}

func WithAuditMetadata(ctx context.Context, metadata AuditMetadata) context.Context {
	return context.WithValue(ctx, auditContextKey{}, metadata)
}

var (
	ErrInvalidInput      = errors.New("invalid billing input")
	ErrNotFound          = errors.New("billing resource not found")
	ErrSettlementPending = errors.New("invoice period has unsettled requests")
	ErrConflict          = errors.New("billing resource conflict")
	ErrRevisionConflict  = errors.New("billing revision conflict")
	ErrNoChanges         = errors.New("billing mutation has no changes")
	ErrForbidden         = errors.New("billing mutation requires owner attribution")
	// ErrPlanInUse 表示价格方案的版本仍被计费历史（billing_ledger、
	// invoice_items、price_assignments）引用，拒绝物理删除，应改用归档。
	ErrPlanInUse = errors.New("pricing plan is referenced by billing history")
	// ErrImmutableField 表示请求试图修改创建后永久不可变的字段（币种）。
	ErrImmutableField = errors.New("billing immutable field cannot be changed")
	// ErrVersionSuperseded 表示手动指派指向了某方案的非最新版本：0.2.10
	// 起新版本创建即自动前移全部活跃指派，旧版本不再接受新指派。
	ErrVersionSuperseded = errors.New("pricing version is superseded by a newer version")
)
