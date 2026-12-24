package backoffice

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// The answers of the Admin API, with the fields of api/openapi/admin.yaml. Decimal numbers are text.

// Organization is an organization.
type Organization struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	Slug         string    `json:"slug"`
	Type         string    `json:"type"`
	Status       string    `json:"status"`
	Country      *string   `json:"country"`
	BillingEmail *string   `json:"billing_email"`
	Limits       Limits    `json:"limits"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Limits are the limits of an organization. nil means the default of the platform.
type Limits struct {
	RPMLimit              *int64     `json:"rpm_limit"`
	TPMLimit              *int64     `json:"tpm_limit"`
	MaxConcurrentRequests *int64     `json:"max_concurrent_requests"`
	UpdatedBy             *uuid.UUID `json:"updated_by"`
	UpdatedAt             *time.Time `json:"updated_at"`
}

// User is a user of the platform.
type User struct {
	ID              uuid.UUID  `json:"id"`
	Email           string     `json:"email"`
	EmailVerifiedAt *time.Time `json:"email_verified_at"`
	DisplayName     *string    `json:"display_name"`
	Status          string     `json:"status"`
	MFAEnabled      bool       `json:"mfa_enabled"`
	LastLoginAt     *time.Time `json:"last_login_at"`
	CreatedAt       time.Time  `json:"created_at"`
}

// Wallet is a wallet with its balance.
type Wallet struct {
	ID                        uuid.UUID `json:"id"`
	OrgID                     uuid.UUID `json:"org_id"`
	Currency                  string    `json:"currency"`
	BalanceMicros             int64     `json:"balance_micros"`
	ReservedMicros            int64     `json:"reserved_micros"`
	AvailableMicros           int64     `json:"available_micros"`
	NonRefundableMicros       int64     `json:"non_refundable_micros"`
	LowBalanceThresholdMicros *int64    `json:"low_balance_threshold_micros"`
	Status                    string    `json:"status"`
	CreatedAt                 time.Time `json:"created_at"`
	UpdatedAt                 time.Time `json:"updated_at"`
}

// LedgerEntry is an entry on the account of a wallet.
type LedgerEntry struct {
	ID                       uuid.UUID  `json:"id"`
	TransactionID            uuid.UUID  `json:"transaction_id"`
	Type                     string     `json:"type"`
	Direction                string     `json:"direction"`
	AmountMicros             int64      `json:"amount_micros"`
	Currency                 string     `json:"currency"`
	WalletBalanceAfterMicros int64      `json:"wallet_balance_after_micros"`
	IdempotencyKey           string     `json:"idempotency_key"`
	ReferenceType            string     `json:"reference_type"`
	ReferenceID              *uuid.UUID `json:"reference_id"`
	ReversesTransactionID    *uuid.UUID `json:"reverses_transaction_id"`
	ApprovalRequestID        *uuid.UUID `json:"approval_request_id"`
	CreatedBy                *uuid.UUID `json:"created_by"`
	PostedAt                 time.Time  `json:"posted_at"`
}

// InferenceRequest is a request of the Inference API with its usage and its charge.
type InferenceRequest struct {
	ID                     uuid.UUID       `json:"id"`
	OrgID                  uuid.UUID       `json:"org_id"`
	APIKeyID               uuid.UUID       `json:"api_key_id"`
	AttemptID              uuid.UUID       `json:"attempt_id"`
	Model                  string          `json:"model"`
	ModelID                uuid.UUID       `json:"model_id"`
	ProviderModelID        uuid.UUID       `json:"provider_model_id"`
	GatewayProfileID       uuid.UUID       `json:"gateway_profile_id"`
	GatewayInstance        *string         `json:"gateway_instance"`
	ServedProvider         *string         `json:"served_provider"`
	ServedModel            *string         `json:"served_model"`
	Endpoint               string          `json:"endpoint"`
	Stream                 bool            `json:"stream"`
	BillingMode            string          `json:"billing_mode"`
	Status                 string          `json:"status"`
	Outcome                *string         `json:"outcome"`
	HTTPStatus             *int64          `json:"http_status"`
	ErrorType              *string         `json:"error_type"`
	ErrorCode              *string         `json:"error_code"`
	UpstreamStatus         *int64          `json:"upstream_status"`
	UpstreamRetries        *int64          `json:"upstream_retries"`
	FaultDomain            *string         `json:"fault_domain"`
	TerminationCause       *string         `json:"termination_cause"`
	SettleAfter            *time.Time      `json:"settle_after"`
	SettleAttempts         int64           `json:"settle_attempts"`
	StartedAt              time.Time       `json:"started_at"`
	FirstByteAt            *time.Time      `json:"first_byte_at"`
	CompletedAt            *time.Time      `json:"completed_at"`
	DurationMS             *int64          `json:"duration_ms"`
	TTFBMS                 *int64          `json:"ttfb_ms"`
	InputTokens            *int64          `json:"input_tokens"`
	OutputTokens           *int64          `json:"output_tokens"`
	CachedReadTokens       *int64          `json:"cached_read_tokens"`
	CachedWriteTokens      *int64          `json:"cached_write_tokens"`
	ReasoningTokens        *int64          `json:"reasoning_tokens"`
	TotalTokens            *int64          `json:"total_tokens"`
	UsageSource            *string         `json:"usage_source"`
	Estimated              *bool           `json:"estimated"`
	EstimationDetail       json.RawMessage `json:"estimation_detail"`
	OutputCap              *int64          `json:"output_cap"`
	HoldMicros             *int64          `json:"hold_micros"`
	ChargeMicros           *int64          `json:"charge_micros"`
	OverageMicros          *int64          `json:"overage_micros"`
	Currency               *string         `json:"currency"`
	ListPriceUSD           *string         `json:"list_price_usd"`
	FXRate                 *string         `json:"fx_rate"`
	ProviderCostUSD        *string         `json:"provider_cost_usd"`
	AbsorbedCostUSD        *string         `json:"absorbed_cost_usd"`
	ProviderPriceVersionID *uuid.UUID      `json:"provider_price_version_id"`
	ModelPriceVersionID    *uuid.UUID      `json:"model_price_version_id"`
	FXRateID               *uuid.UUID      `json:"fx_rate_id"`
	LedgerTransactionID    *uuid.UUID      `json:"ledger_transaction_id"`
}

// OrganizationDetail is one organization with its members and its wallet.
type OrganizationDetail struct {
	Organization
	Members []Member `json:"members"`
	Wallet  *Wallet  `json:"wallet"`
}

// Member is a user in an organization.
type Member struct {
	UserID      uuid.UUID `json:"user_id"`
	Email       string    `json:"email"`
	DisplayName *string   `json:"display_name"`
	Role        string    `json:"role"`
	CreatedAt   time.Time `json:"created_at"`
}

// UserDetail is one user with the organizations.
type UserDetail struct {
	User
	Organizations []Membership `json:"organizations"`
}

// Membership is an organization of a user.
type Membership struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Slug   string    `json:"slug"`
	Type   string    `json:"type"`
	Status string    `json:"status"`
	Role   string    `json:"role"`
}

// WalletDetail is one wallet with its open holds.
type WalletDetail struct {
	Wallet
	OpenHoldsCount  int64 `json:"open_holds_count"`
	OpenHoldsMicros int64 `json:"open_holds_micros"`
}
