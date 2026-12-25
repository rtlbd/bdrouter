// Package billing opens and closes the money side of inference requests. Each function is
// one short transaction, or one statement, that no caller can interrupt: a customer who
// disconnects must not stop a settlement.
//
// A request is closed inline, in the process that served it, whenever its usage is known. What
// that process cannot close keeps its hold; the worker and the sweeper close it later
// (deferred.go). All of them pass the same gate, so at most one of them succeeds (ADR-17).
package billing

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// Outcome says how a request ended. The database fixes the list.
type Outcome string

// The outcomes.
const (
	OutcomeSuccess         Outcome = "success"
	OutcomeUpstreamError   Outcome = "upstream_error"
	OutcomeGatewayError    Outcome = "gateway_error"
	OutcomePlatformError   Outcome = "platform_error"
	OutcomeClientCancelled Outcome = "client_cancelled"
	OutcomeTimeout         Outcome = "timeout"
	OutcomeContentFiltered Outcome = "content_filtered"
	OutcomeAbandoned       Outcome = "abandoned" // the hold expired; only the sweeper records it
)

// AttemptTimeout bounds one try of a transaction. So a reservation that did not see drain mode begin is
// visible, or has failed, after this time: the package control waits for it.
const AttemptTimeout = 5 * time.Second

// Closing a request is tried again after a pause, which doubles each time, as long as the
// next try starts within retryFor of the first one. A database that restarts refuses
// connections at once, so counting tries instead would give up within a second.
const (
	firstPause = 250 * time.Millisecond
	retryFor   = 10 * time.Second
)

// Billing runs the transactions on the database "bdrouter".
type Billing struct {
	pool     *pgxpool.Pool
	instance string // names this process as the owner of its holds
}

// New returns the billing of one Core process.
func New(pool *pgxpool.Pool) *Billing {
	return &Billing{pool: pool, instance: ids.New().String()}
}

// Request is a request that asks for admission.
type Request struct {
	ID               uuid.UUID
	AttemptID        uuid.UUID
	OrgID            uuid.UUID
	APIKeyID         uuid.UUID
	ModelID          uuid.UUID
	ProviderModelID  uuid.UUID
	GatewayProfileID uuid.UUID
	GatewayInstance  string
	Stream           bool
	WalletID         uuid.UUID
	Quote            pricing.Quote
	Lease            time.Duration
	Expiry           time.Duration
}

// Result is what the request row records when the answer to the customer is known. Zero
// values are stored as null.
type Result struct {
	Outcome        Outcome
	HTTPStatus     int // 0 when the customer has gone and gets no answer
	ErrorType      string
	ErrorCode      string
	FaultDomain    aigateway.FaultDomain
	UpstreamStatus int
	// UpstreamRetries is known from evidence only.
	UpstreamRetries int
	Served          aigateway.ServedRoute
	// FirstByte is the time from admission to the first output, measured by the serving
	// process. It is 0 when there was no output, and for a request without streaming.
	FirstByte time.Duration
}

// Wallet returns the wallet of an organization.
func (b *Billing) Wallet(ctx context.Context, orgID uuid.UUID) (wallet.Wallet, error) {
	return wallet.OfOrg(ctx, b.pool, orgID)
}

// ErrDraining says that drain mode is on, so nothing is admitted.
var ErrDraining = errors.New("drain mode is on")

// Reserve admits a request: it stores the request with its hold, or stores nothing and
// returns ErrDraining or wallet.ErrNotAdmitted. Its first statement asks for the drain mode, so
// that no process admits a request that began after the switch, whatever it remembers.
func (b *Billing) Reserve(ctx context.Context, r Request) error {
	attempt, cancel := detached(ctx)
	defer cancel()
	tx, err := b.pool.Begin(attempt)
	if err != nil {
		return fmt.Errorf("reserve: %w", err)
	}
	defer func() { _ = tx.Rollback(attempt) }() // does nothing after a commit
	tag, err := tx.Exec(attempt, `
		INSERT INTO inference_requests (id, org_id, api_key_id, model_id, provider_model_id, gateway_profile_id,
		                                gateway_instance, endpoint, stream, billing_mode, status, attempt_id, output_cap)
		SELECT $1, $2, $3, $4, $5, $6, $7, 'chat_completions', $10, 'managed', 'reserved', $8, $9
		 WHERE (SELECT value FROM system_settings WHERE key = 'inference_drain') = 'false'`,
		r.ID, r.OrgID, r.APIKeyID, r.ModelID, r.ProviderModelID, r.GatewayProfileID,
		r.GatewayInstance, r.AttemptID, r.Quote.OutputCap, r.Stream)
	if err != nil {
		return fmt.Errorf("insert the request: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrDraining // also without the setting
	}
	if err := wallet.Reserve(attempt, tx, wallet.Hold{
		RequestID: r.ID, WalletID: r.WalletID, Quote: r.Quote, LeaseOwner: b.instance, Lease: r.Lease, Expiry: r.Expiry,
	}); err != nil {
		return err
	}
	if err := tx.Commit(attempt); err != nil {
		// The commit may have reached the server. Nothing was dispatched, so give a hold
		// back that may exist.
		released := b.Release(ctx, r.ID, Result{
			Outcome: OutcomePlatformError, HTTPStatus: 500, ErrorType: "api_error", ErrorCode: "internal_error",
		}, nil)
		if errors.Is(released, wallet.ErrClosed) {
			released = nil // nothing was stored
		}
		return errors.Join(fmt.Errorf("commit the reservation: %w", err), released)
	}
	return nil
}

// Start marks an admitted request as dispatched. The upstream call begins after it.
func (b *Billing) Start(ctx context.Context, requestID uuid.UUID) error {
	attempt, cancel := detached(ctx)
	defer cancel()
	tag, err := b.pool.Exec(attempt,
		"UPDATE inference_requests SET status = 'in_flight' WHERE id = $1 AND status = 'reserved'", requestID)
	return changedOne(tag, err, "mark the request as dispatched")
}

// Priced is usage together with its price under the versions pinned at admission. It is
// computed before any transaction starts.
type Priced struct {
	Usage    aigateway.Usage
	Versions pricing.Versions
	Charge   pricing.Charge

	// Source says where the usage comes from. Price leaves it empty, which stands for the
	// answer itself: provider_reported, or gateway_estimated when the usage is marked so.
	Source Source
	// Estimation describes an estimated usage. It is stored with the usage record.
	Estimation *Estimation
}

// Price prices usage. It refuses counts that cannot be true.
func Price(v pricing.Versions, u aigateway.Usage) (Priced, error) {
	for _, n := range []int64{
		u.InputTokens, u.CachedReadTokens, u.CachedWriteTokens, u.OutputTokens, u.ReasoningTokens, u.TotalTokens,
	} {
		if n < 0 || n > math.MaxInt32 { // the type of the columns
			return Priced{}, ErrUsage
		}
	}
	c, err := v.Charge(u)
	return Priced{Usage: u, Versions: v, Charge: c}, err
}

// ErrUsage says that reported token counts are negative or impossibly large.
var ErrUsage = errors.New("the reported usage is not valid")

// Unknown reports whether an answer or its evidence leaves the usage open: no counts, or only
// zeros. A provider that reports none gives either; it never means that the call was free.
func Unknown(u *aigateway.Usage) bool {
	return u == nil || u.TotalTokens == 0 || u.InputTokens == 0 && u.OutputTokens == 0
}

func (p Priced) estimated() bool {
	return p.Usage.Estimated || p.Source == SourceGatewayEstimated || p.Source == SourceCoreEstimate
}

// Settle captures the charge of a request whose usage the provider reported. It returns
// wallet.ErrClosed, and has changed nothing, when the hold is no longer open. It refuses an
// estimate with ErrEstimateNotAllowed, because this charge has no limit.
func (b *Billing) Settle(ctx context.Context, requestID uuid.UUID, p Priced, r Result) (wallet.Closed, error) {
	if p.estimated() {
		return wallet.Closed{}, ErrEstimateNotAllowed
	}
	return b.settleInline(ctx, requestID, p, r)
}

func (b *Billing) settleInline(ctx context.Context, requestID uuid.UUID, p Priced, r Result) (wallet.Closed, error) {
	return b.close(ctx, func(ctx context.Context, tx pgx.Tx) (wallet.Closed, error) {
		closed, err := capture(ctx, tx, requestID, p, wallet.Inline)
		if err != nil {
			return wallet.Closed{}, err
		}
		if err := closeRequest(ctx, tx, requestID, "settled", []string{"in_flight"}, wallet.Inline, r); err != nil {
			return wallet.Closed{}, err
		}
		return closed, AddEvent(ctx, tx, TopicSettled, requestID)
	})
}

// capture wins the hold, charges the wallet and records the usage and its ledger posting.
func capture(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, p Priced, by wallet.Actor) (wallet.Closed, error) {
	closed, err := wallet.CaptureOrder(ctx, tx, wallet.Order{
		RequestID: requestID, ChargeMicros: p.Charge.Micros, CapAtHold: p.estimated(), By: by,
	})
	if err != nil {
		return wallet.Closed{}, err
	}
	ledgerID := ids.New()
	if err := recordUsage(ctx, tx, requestID, p, closed, ledgerID); err != nil {
		return wallet.Closed{}, err
	}
	if closed.ChargeMicros == 0 {
		return closed, nil
	}
	return closed, wallet.PostUsage(ctx, tx, ledgerID, requestID, closed)
}

// Release closes a request without a charge. When the provider bills usage all the same,
// absorbed holds it, and a usage record without a charge stores that cost. Release returns
// wallet.ErrClosed, and has changed nothing, when the hold is no longer open.
func (b *Billing) Release(ctx context.Context, requestID uuid.UUID, r Result, absorbed *Priced) error {
	_, err := b.close(ctx, func(ctx context.Context, tx pgx.Tx) (wallet.Closed, error) {
		closed, err := release(ctx, tx, requestID, absorbed, wallet.Inline)
		if err != nil {
			return wallet.Closed{}, err
		}
		if err := closeRequest(ctx, tx, requestID, "released", []string{"reserved", "in_flight"}, wallet.Inline, r); err != nil {
			return wallet.Closed{}, err
		}
		return closed, AddEvent(ctx, tx, TopicReleased, requestID)
	})
	return err
}

// release wins the hold, gives it back and records the cost that the platform bears.
func release(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, absorbed *Priced, by wallet.Actor) (wallet.Closed, error) {
	closed, err := wallet.ReleaseBy(ctx, tx, requestID, by)
	if err != nil || absorbed == nil {
		return closed, err
	}
	return closed, recordUsage(ctx, tx, requestID, *absorbed, closed, uuid.Nil)
}

// Cause says why the usage of a request is missing other than by the provider's omission.
// Deferred settlement must never charge an estimate for such a request, so the cause is
// stored.
type Cause string

// The causes. The database fixes the list. A customer who disconnects is not a cause, because
// Core drains every call.
const (
	// CauseBackstopTimeout: Core gave up waiting and closed the connection itself.
	CauseBackstopTimeout Cause = "core_backstop_timeout"
	// CauseIdleTimeout: a stream gave no event for longer than the gateway itself allows.
	CauseIdleTimeout Cause = "core_idle_timeout"
	// CauseShutdown: Core had to stop before the call ended.
	CauseShutdown Cause = "core_shutdown"
	// CauseConnectionLost: the connection to the gateway broke after dispatch.
	CauseConnectionLost Cause = "gateway_connection_lost"
)

// MarkTermination stores why Core is about to close the upstream connection.
func (b *Billing) MarkTermination(ctx context.Context, requestID uuid.UUID, cause Cause) error {
	attempt, cancel := detached(ctx)
	defer cancel()
	tag, err := b.pool.Exec(attempt,
		"UPDATE inference_requests SET termination_cause = $2 WHERE id = $1 AND status = 'in_flight'", requestID, cause)
	return changedOne(tag, err, "store the termination cause")
}

// recordUsage inserts the usage record of a request that this transaction closes. When
// nothing was charged, the whole provider cost is absorbed cost.
func recordUsage(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, p Priced, closed wallet.Closed, ledgerID uuid.UUID) error {
	const usdDigits = 10 // the scale of the reporting columns, which never feed a charge
	u, v := p.Usage, p.Versions
	source, estimation := p.Source, p.Estimation
	if source == "" {
		source = SourceProviderReported
		if u.Estimated {
			source = SourceGatewayEstimated
		}
	}
	if source == SourceGatewayEstimated && estimation == nil {
		// The gateway does not say which of its counts are estimates, so both are named.
		estimation = &Estimation{
			Method: MethodGatewayTokenizer, Fields: []string{"input_tokens", "output_tokens"}, UncappedMicros: p.Charge.Micros,
		}
	}
	providerCost, listPrice := p.Charge.ProviderCostUSD.StringFixed(usdDigits), p.Charge.ListPriceUSD.StringFixed(usdDigits)
	var absorbedCost *string
	ledgerTransaction := &ledgerID
	if closed.ChargeMicros == 0 {
		cost := providerCost
		providerCost, listPrice, absorbedCost, ledgerTransaction = "0", "0", &cost, nil
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO usage_records (request_id, org_id, api_key_id, model_id, provider_model_id, billing_mode,
		                           input_tokens, output_tokens, cached_read_tokens, cached_write_tokens,
		                           reasoning_tokens, total_tokens, usage_source, estimated,
		                           provider_cost_usd, absorbed_cost_usd, list_price_usd,
		                           charge_micros, hold_micros, overage_micros, currency,
		                           fx_rate_id, provider_price_version_id, model_price_version_id, ledger_transaction_id,
		                           estimation_detail)
		SELECT id, org_id, api_key_id, model_id, provider_model_id, billing_mode,
		       $2, $3, $4, $5, $6, $7, $8, $9, $10::numeric, $11::numeric, $12::numeric,
		       $13, $14, $15, $16, $17, $18, $19, $20, $21
		  FROM inference_requests WHERE id = $1`,
		requestID, u.InputTokens, u.OutputTokens, u.CachedReadTokens, u.CachedWriteTokens,
		u.ReasoningTokens, u.TotalTokens, string(source), p.estimated(), providerCost, absorbedCost, listPrice,
		closed.ChargeMicros, closed.HoldMicros, closed.OverageMicros(), closed.Currency,
		v.FXRateID, v.ProviderPriceID, v.ModelPriceID, ledgerTransaction, estimation)
	return changedOne(tag, err, "insert the usage record")
}

// closeRequest updates the request row, always as the last row of the transaction. Values that
// the result leaves out stay as Defer stored them. For the worker the outcome that Defer stored
// wins, because the claim can be older than it. The serving process also measures the duration
// and clears the termination cause, because the upstream call ended by itself after all.
func closeRequest(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, status string, from []string, by wallet.Actor, r Result) error {
	tag, err := tx.Exec(ctx, `
		UPDATE inference_requests
		   SET status = $2, outcome = CASE WHEN $13 THEN $4 ELSE coalesce(pending_outcome, $4) END,
		       settle_after = NULL, completed_at = now(),
		       http_status = coalesce(nullif($5, 0), http_status), error_type = coalesce(nullif($6, ''), error_type),
		       error_code = coalesce(nullif($7, ''), error_code), fault_domain = coalesce(nullif($8, ''), fault_domain),
		       upstream_status = coalesce(nullif($9, 0), upstream_status),
		       served_provider = coalesce(nullif($10, ''), served_provider),
		       served_model = coalesce(nullif($11, ''), served_model), ttfb_ms = coalesce(nullif($12, 0), ttfb_ms),
		       termination_cause = CASE WHEN NOT $13 THEN termination_cause END,
		       duration_ms = CASE WHEN $13 THEN `+sinceStart+` ELSE duration_ms END,
		       upstream_retries = coalesce(nullif($14, 0), upstream_retries)
		 WHERE id = $1 AND status = ANY ($3)`,
		requestID, status, from, string(r.Outcome), r.HTTPStatus, r.ErrorType, r.ErrorCode, string(r.FaultDomain),
		r.UpstreamStatus, storable(r.Served.Provider), storable(r.Served.Model), millis(r.FirstByte), by == wallet.Inline,
		min(max(r.UpstreamRetries, 0), math.MaxInt32))
	return changedOne(tag, err, "close the request")
}

// sinceStart is the age of a request in milliseconds, in the type of its column.
const sinceStart = "least(extract(epoch FROM now() - started_at) * 1000, 2147483647)::integer"

// millis rounds up, so that a measured time never becomes the zero that means "none".
func millis(d time.Duration) int64 {
	return min(int64((d+time.Millisecond-1)/time.Millisecond), math.MaxInt32)
}

// storable makes a name from the gateway fit for a text column, which cannot hold a NUL.
// The name only describes the request, so it must never stop a settlement.
func storable(name string) string {
	const maxLength = 200
	return strings.ToValidUTF8(strings.ReplaceAll(name[:min(len(name), maxLength)], "\x00", ""), "")
}

func changedOne(tag pgconn.CommandTag, err error, action string) error {
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%s: %w", action, errState)
	}
	return nil
}

// errState says that a row is not in the state that the step requires. The transaction is
// rolled back, so the hold stays.
var errState = errors.New("the request is not in the expected state")

// close runs a closing transaction. Repeating it is safe, because it does nothing unless
// it wins the hold. When a try fails without telling whether its commit succeeded and the
// next one finds the hold closed, the first one did succeed.
func (b *Billing) close(ctx context.Context, step func(context.Context, pgx.Tx) (wallet.Closed, error)) (wallet.Closed, error) {
	var closed wallet.Closed
	committing := false
	err := retry(ctx, func(ctx context.Context) error {
		err := pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
			result, err := step(ctx, tx)
			if err == nil {
				closed, committing = result, true
			}
			return err
		})
		if errors.Is(err, wallet.ErrClosed) && committing {
			return nil
		}
		return err
	})
	if err != nil {
		return wallet.Closed{}, err
	}
	return closed, nil
}

// retry repeats a step over a short interruption of the database. The step runs to its end
// even when ctx is cancelled.
func retry(ctx context.Context, step func(context.Context) error) error {
	start := time.Now()
	for pause := firstPause; ; pause *= 2 {
		attempt, cancel := detached(ctx)
		err := step(attempt)
		cancel()
		if err == nil || !Transient(err) || time.Since(start)+pause > retryFor {
			return err
		}
		time.Sleep(pause)
	}
}

func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), AttemptTimeout)
}

// Transient reports whether the same step could succeed a moment later: the database is away or
// busy. Any other error is about this one request and says nothing about the next.
func Transient(err error) bool {
	for _, final := range []error{
		wallet.ErrClosed, wallet.ErrNoAccount, errState, ErrEstimateNotAllowed, pricing.ErrOutOfRange, pricing.ErrUnavailable,
	} {
		if errors.Is(err, final) {
			return false
		}
	}
	var server *pgconn.PgError
	if !errors.As(err, &server) {
		return true // the connection failed or the attempt timed out
	}
	switch server.Code[:2] {
	case "08", "40", "53", "55", "57": // connection, rollback, resources, locks, operator intervention
		return true
	default:
		return false
	}
}
