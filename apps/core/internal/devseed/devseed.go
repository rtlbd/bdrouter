// Package devseed fills a development database with what one chat request needs: an
// organization with credit, an API key, and one model served by the mock upstream.
//
// Every price, rate and amount is ILLUSTRATIVE. The list price and the exchange rate are
// those of the canonical worked example in docs/BILLING_DESIGN.md, section 4.3, which
// gives no provider price.
package devseed

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

const (
	orgSlug  = "dev-seed"
	currency = "BDT"

	providerInputUSD  = "2.00" // per 1,000,000 tokens, like the next three
	providerOutputUSD = "8.00"
	listInputUSD      = "2.50"
	listOutputUSD     = "10.00"
	fxRate            = "125.0000"  // BDT per USD, without a spread
	creditMicros      = 500_000_000 // 500 BDT

	source = "ILLUSTRATIVE development seed"
)

// Run creates the fixtures if they do not exist yet and always issues a new API key, so
// that a lost key needs no reset. The connection needs only the role bdrouter_app.
func Run(ctx context.Context, conn *pgx.Conn, pepper config.Secret) (apikeys.Key, error) {
	key := apikeys.Generate()
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		s := seeder{ctx: ctx, tx: tx}
		// Two runs at the same time must not both create the fixtures.
		s.exec("SELECT pg_advisory_xact_lock(hashtext('bdrouter development seed'))")
		orgID := s.organization()
		s.exec(`INSERT INTO api_keys (id, org_id, created_by, name, key_prefix, secret_hash, pepper_version, last4, scopes)
		        VALUES ($1, $2, $3, 'Development seed', $4, $5, $6, $7, '{inference,models.read}')`,
			ids.New(), orgID, uuid.Nil, // no users table yet, so created_by names nobody
			key.Prefix(), key.Hash(pepper), apikeys.PepperVersion, key.Last4())
		return s.err
	})
	if err != nil {
		return apikeys.Key{}, fmt.Errorf("seed the database: %w", err)
	}
	return key, nil
}

// seeder executes statements until one fails.
type seeder struct {
	ctx context.Context
	tx  pgx.Tx
	err error
}

func (s *seeder) exec(sql string, args ...any) {
	if s.err == nil {
		_, s.err = s.tx.Exec(s.ctx, sql, args...)
	}
}

// organization returns the seeded organization and creates it, with everything else, when
// it is missing.
func (s *seeder) organization() uuid.UUID {
	if s.err != nil {
		return uuid.Nil
	}
	var id uuid.UUID
	s.err = s.tx.QueryRow(s.ctx, "SELECT id FROM organizations WHERE slug = $1", orgSlug).Scan(&id)
	if !errors.Is(s.err, pgx.ErrNoRows) {
		return id
	}
	s.err = nil

	id = ids.New()
	s.exec("INSERT INTO organizations (id, name, slug) VALUES ($1, 'Development seed', $2)", id, orgSlug)
	staffID := ids.New()
	// "!" is not a password hash, so no password matches it.
	s.exec(`INSERT INTO staff_users (id, email, password_hash, role)
	        VALUES ($1, 'dev-only-staff@example.invalid', '!', 'owner')`, staffID)
	s.catalog(staffID)
	s.fxRate(staffID)
	s.wallet(id, staffID)
	return id
}

// approve records an approved request and returns its id. The seed has a single staff
// user, who both requests and approves, hence single_operator.
func (s *seeder) approve(staffID uuid.UUID, kind, subjectType string, subjectID uuid.UUID, payload map[string]string) uuid.UUID {
	id := ids.New()
	s.exec(`INSERT INTO approval_requests (id, kind, subject_type, subject_id, payload, amount_micros, currency,
	                                       reason, status, requested_by, decided_by, decided_at, single_operator)
	        VALUES ($1, $2, $3, $4, $5::jsonb, ($5::jsonb ->> 'amount_micros')::bigint, $5::jsonb ->> 'currency',
	                $6, 'approved', $7, $7, now(), true)`,
		id, kind, subjectType, subjectID, payload, source, staffID)
	return id
}

// catalog creates one model, the provider model that serves it, their route and prices.
// The verification flags and the probe time are fixtures: they describe the mock upstream,
// whose behaviour the tests control, and say nothing about any real provider.
func (s *seeder) catalog(staffID uuid.UUID) {
	providerID, providerModelID, modelID := ids.New(), ids.New(), ids.New()
	s.exec(`INSERT INTO providers (id, slug, display_name, gateway_provider_name, kind, status)
	        VALUES ($1, 'mock-upstream', 'Mock upstream', 'mock-upstream', 'custom', 'active')`, providerID)
	s.exec(`INSERT INTO provider_models (id, provider_id, upstream_model_id, modality, context_window,
	                                     max_output_tokens, default_output_cap, usage_reliability, cap_verified, status)
	        VALUES ($1, $2, 'mock-chat-1', 'chat', 128000, 16384, 4096, 'verified', true, 'active')`,
		providerModelID, providerID)
	s.exec(`INSERT INTO models (id, slug, display_name, modality, status, visibility)
	        VALUES ($1, 'mock-chat-1', 'Mock chat 1', 'chat', 'active', 'public')`, modelID)
	s.exec(`INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id, status,
	                                  last_probe_at, last_probe_status)
	        SELECT $1, $2, $3, id, 'active', now(), 'development_seed'
	          FROM gateway_profiles WHERE name = 'managed-default'`,
		ids.New(), modelID, providerModelID)

	approvalID := s.approve(staffID, "price_change", "model", modelID, map[string]string{
		"provider_model_id":            providerModelID.String(),
		"provider_input_usd_per_mtok":  providerInputUSD,
		"provider_output_usd_per_mtok": providerOutputUSD,
		"list_input_usd_per_mtok":      listInputUSD,
		"list_output_usd_per_mtok":     listOutputUSD,
	})
	s.exec(`INSERT INTO provider_price_versions (id, provider_model_id, input_usd_per_mtok, output_usd_per_mtok,
	                                             effective_from, source, approval_request_id, created_by)
	        VALUES ($1, $2, $3, $4, now(), $5, $6, $7)`,
		ids.New(), providerModelID, providerInputUSD, providerOutputUSD, source, approvalID, staffID)
	s.exec(`INSERT INTO model_price_versions (id, model_id, pricing_mode, input_usd_per_mtok, output_usd_per_mtok,
	                                          effective_from, approval_request_id, created_by)
	        VALUES ($1, $2, 'fixed', $3, $4, now(), $5, $6)`,
		ids.New(), modelID, listInputUSD, listOutputUSD, approvalID, staffID)
}

func (s *seeder) fxRate(staffID uuid.UUID) {
	id := ids.New()
	approvalID := s.approve(staffID, "fx_change", "fx_rate", id, map[string]string{
		"base_currency": "USD", "quote_currency": currency, "mid_rate": fxRate, "spread_bps": "0",
	})
	s.exec(`INSERT INTO fx_rates (id, base_currency, quote_currency, mid_rate, spread_bps, rate,
	                              effective_from, source, approval_request_id, created_by)
	        VALUES ($1, 'USD', $2, $3, 0, $3, now(), $4, $5, $6)`,
		id, currency, fxRate, source, approvalID, staffID)
}

// wallet creates a wallet and posts its starting balance as a goodwill credit: the only
// posting of free credit that needs neither a payment nor an exception to an invariant.
func (s *seeder) wallet(orgID, staffID uuid.UUID) {
	walletID, accountID, transactionID := ids.New(), ids.New(), ids.New()
	s.exec(`INSERT INTO wallets (id, org_id, currency, balance_micros, non_refundable_micros)
	        VALUES ($1, $2, $3, $4, $4)`, walletID, orgID, currency, creditMicros)
	s.exec(`INSERT INTO ledger_accounts (id, kind, wallet_id, currency, normal_side)
	        VALUES ($1, 'customer_wallet', $2, $3, 'credit')`, accountID, walletID, currency)
	approvalID := s.approve(staffID, "goodwill_credit", "wallet", walletID, map[string]string{
		"amount_micros": fmt.Sprint(creditMicros), "currency": currency,
	})
	s.exec(`INSERT INTO ledger_transactions (id, type, idempotency_key, org_id, reference_type, reference_id,
	                                         description, created_by, approval_request_id)
	        VALUES ($1, 'goodwill_credit', $2, $3, 'approval_request', $4, $5, $6, $4)`,
		transactionID, "goodwill_credit:"+approvalID.String(), orgID, approvalID, source, staffID)
	s.exec(`INSERT INTO ledger_entries (id, transaction_id, account_id, direction, amount_micros, currency)
	        SELECT $1, $2, id, 'debit', $3, currency
	          FROM ledger_accounts WHERE kind = 'promo_expense' AND currency = $4`,
		ids.New(), transactionID, creditMicros, currency)
	s.exec(`INSERT INTO ledger_entries (id, transaction_id, account_id, direction, amount_micros, currency,
	                                    wallet_balance_after_micros)
	        VALUES ($1, $2, $3, 'credit', $4, $5, $4)`,
		ids.New(), transactionID, accountID, creditMicros, currency)
}
