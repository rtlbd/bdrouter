package backoffice

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// requestQuery reads a request with its usage, which exists once the request is settled. Decimal
// numbers go out as text without the zeros at the end.
const requestQuery = `
	SELECT r.id, r.org_id, r.api_key_id, r.attempt_id, m.slug AS model, r.model_id, r.provider_model_id, r.gateway_profile_id,
	       r.gateway_instance, r.served_provider, r.served_model, r.endpoint, r.stream, r.billing_mode, r.status, r.outcome,
	       r.http_status, r.error_type, r.error_code, r.upstream_status, r.upstream_retries, r.fault_domain, r.termination_cause,
	       r.settle_after, r.settle_attempts, r.started_at, r.first_byte_at, r.completed_at, r.duration_ms, r.ttfb_ms, r.output_cap,
	       u.input_tokens, u.output_tokens, u.cached_read_tokens, u.cached_write_tokens, u.reasoning_tokens, u.total_tokens,
	       u.usage_source, u.estimated, u.estimation_detail, u.hold_micros, u.charge_micros, u.overage_micros, u.currency,
	       trim_scale(u.list_price_usd)::text AS list_price_usd, trim_scale(x.rate)::text AS fx_rate,
	       trim_scale(u.provider_cost_usd)::text AS provider_cost_usd, trim_scale(u.absorbed_cost_usd)::text AS absorbed_cost_usd,
	       u.provider_price_version_id, u.model_price_version_id, u.fx_rate_id, u.ledger_transaction_id
	  FROM inference_requests r
	  JOIN models m ON m.id = r.model_id
	  LEFT JOIN usage_records u ON u.request_id = r.id
	  LEFT JOIN fx_rates x ON x.id = u.fx_rate_id `

// ListRequests returns requests. With OrgID, APIKeyID or AttemptID it is audited as a view of the
// organization that they belong to.
func (s *Service) ListRequests(ctx context.Context, c webapi.Client, session staff.Session, f RequestFilter, page webapi.Page) (webapi.List[InferenceRequest], error) {
	return within(ctx, s, func(tx pgx.Tx) (list webapi.List[InferenceRequest], _ error) {
		rows, _ := tx.Query(ctx, requestQuery+`
			 WHERE r.id < $1 AND ($2::uuid IS NULL OR r.org_id = $2) AND ($3::uuid IS NULL OR r.api_key_id = $3)
			   AND ($4::uuid IS NULL OR r.model_id = $4) AND ($5::uuid IS NULL OR r.provider_model_id = $5)
			   AND ($6::uuid IS NULL OR r.attempt_id = $6)
			   AND ($7 = '' OR r.status = $7) AND ($8 = '' OR r.outcome = $8) AND ($9 = '' OR r.error_code = $9)
			   AND ($10::timestamptz IS NULL OR r.started_at >= $10) AND ($11::timestamptz IS NULL OR r.started_at < $11)
			 ORDER BY r.id DESC LIMIT $12`,
			page.Before, f.OrgID, f.APIKeyID, f.ModelID, f.ProviderModelID, f.AttemptID, f.Status, f.Outcome, f.ErrorCode, f.From, f.To, page.Limit+1)
		found, err := pgx.CollectRows(rows, pgx.RowToStructByName[InferenceRequest])
		if err != nil {
			return list, fmt.Errorf("list the requests: %w", err)
		}
		list = webapi.ListOf(found, page, func(r InferenceRequest) uuid.UUID { return r.ID })
		return list, organizationsViewed(ctx, tx, c, session, f.OrgID, f.APIKeyID, f.AttemptID, filters(map[string]bool{
			"org_id": f.OrgID != nil, "api_key_id": f.APIKeyID != nil, "attempt_id": f.AttemptID != nil, "model_id": f.ModelID != nil,
			"provider_model_id": f.ProviderModelID != nil, "status": f.Status != "", "outcome": f.Outcome != "", "error_code": f.ErrorCode != "",
			"from": f.From != nil, "to": f.To != nil,
		}))
	})
}

// Request returns one request by the id that the customer got in x-request-id.
func (s *Service) Request(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID) (InferenceRequest, error) {
	return within(ctx, s, func(tx pgx.Tx) (InferenceRequest, error) {
		rows, _ := tx.Query(ctx, requestQuery+"WHERE r.id = $1", id)
		r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[InferenceRequest])
		if errors.Is(err, pgx.ErrNoRows) {
			return r, problem.NotFound
		}
		if err != nil {
			return r, fmt.Errorf("read a request: %w", err)
		}
		return r, write(ctx, tx, c, session, audit.RequestViewed, target{kind: "inference_request", id: id.String(), orgID: &r.OrgID}, nil, nil)
	})
}
