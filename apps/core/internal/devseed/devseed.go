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
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

const (
	orgSlug    = "dev-seed"
	userEmail  = "dev-only-customer@example.invalid"
	staffEmail = "dev-only-staff@example.invalid"
	currency   = "BDT"

	providerInputUSD  = "2.00" // per 1,000,000 tokens, like the next three
	providerOutputUSD = "8.00"
	listInputUSD      = "2.50"
	listOutputUSD     = "10.00"
	fxRate            = "125.0000"  // BDT per USD, without a spread
	creditMicros      = 500_000_000 // 500 BDT

	source = "ILLUSTRATIVE development seed"

	// pepperVersion is the default of API_KEY_PEPPER_VERSION, which the seed does not read.
	pepperVersion = 1
)

// Run creates the fixtures if they do not exist yet and always issues a new API key, so
// that a lost key needs no reset. The connection has the role bdrouter_owner: the fixtures are of
// customers and of staff, and no role of a running process may write both.
func Run(ctx context.Context, conn *pgx.Conn, pepper config.Secret) (apikeys.Key, error) {
	key := apikeys.Generate()
	err := run(ctx, conn, func(s *seeder) {
		orgID := s.organization()
		s.exec(`INSERT INTO api_keys (id, org_id, created_by, name, key_prefix, secret_hash, pepper_version, last4, scopes)
		        VALUES ($1, $2, $3, 'Development seed', $4, $5, $6, $7, '{inference,models.read}')`,
			ids.New(), orgID, s.user(orgID),
			key.Prefix(), key.Hash(pepper), pepperVersion, key.Last4())
	})
	if err != nil {
		return apikeys.Key{}, err
	}
	return key, nil
}

// Credit gives an organization that signed up the same goodwill credit that the seeded one has,
// once for each call: before Phase 5 there is no other way to a balance. It creates the fixtures
// if they do not exist yet, because the credit needs somebody who approved it.
func Credit(ctx context.Context, conn *pgx.Conn, orgID uuid.UUID) error {
	return run(ctx, conn, func(s *seeder) {
		s.organization()
		s.credit(orgID, s.staff())
	})
}

func run(ctx context.Context, conn *pgx.Conn, seed func(*seeder)) error {
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		s := seeder{ctx: ctx, tx: tx}
		// Two runs at the same time must not both create the fixtures.
		s.exec("SELECT pg_advisory_xact_lock(hashtext('bdrouter development seed'))")
		seed(&s)
		return s.err
	})
	if err != nil {
		return fmt.Errorf("seed the database: %w", err)
	}
	return nil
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
	// The seeded staff user is disabled: an active one that nobody can use would count when
	// Core decides whether a single person operates the platform.
	s.exec("UPDATE staff_users SET status = 'disabled' WHERE email = $1 AND status <> 'disabled'", staffEmail)
	if s.err != nil {
		return uuid.Nil
	}
	var id uuid.UUID
	s.err = s.tx.QueryRow(s.ctx, "SELECT id FROM organizations WHERE slug = $1", orgSlug).Scan(&id)
	if s.err == nil {
		s.repair()
	}
	if !errors.Is(s.err, pgx.ErrNoRows) {
		return id
	}
	s.err = nil

	id = ids.New()
	s.exec("INSERT INTO organizations (id, name, slug) VALUES ($1, 'Development seed', $2)", id, orgSlug)
	staffID := ids.New()
	// "!" is not a password hash, so no password matches it.
	s.exec(`INSERT INTO staff_users (id, email, password_hash, role, status)
	        VALUES ($1, $2, '!', 'owner', 'disabled')`, staffID, staffEmail)
	s.catalog(staffID)
	s.fxRate(staffID)
	if s.err == nil {
		s.err = wallet.Open(s.ctx, s.tx, id)
	}
	s.credit(id, staffID)
	return id
}

// staff returns the seeded staff user.
func (s *seeder) staff() (id uuid.UUID) {
	if s.err == nil {
		s.err = s.tx.QueryRow(s.ctx, "SELECT id FROM staff_users WHERE email = $1", staffEmail).Scan(&id)
	}
	return id
}

// user returns the owner of the organization, who creates the keys. Nobody can log in as this
// user: to do that, sign up. A database of an earlier phase has no users, and a key there
// names nobody as its creator; tests of the migrations seed such a database.
func (s *seeder) user(orgID uuid.UUID) uuid.UUID {
	var exists bool
	if s.err == nil {
		s.err = s.tx.QueryRow(s.ctx, "SELECT to_regclass('public.users') IS NOT NULL").Scan(&exists)
	}
	if s.err != nil || !exists {
		return uuid.Nil
	}
	s.exec(`INSERT INTO users (id, email, password_hash, display_name) VALUES ($1, $2, '!', 'Development seed')
	            ON CONFLICT (email) DO NOTHING`, ids.New(), userEmail)
	s.exec(`INSERT INTO organization_members (org_id, user_id, role) SELECT $1, id, 'owner' FROM users WHERE email = $2
	            ON CONFLICT DO NOTHING`, orgID, userEmail)
	var id uuid.UUID
	if s.err == nil {
		s.err = s.tx.QueryRow(s.ctx, "SELECT id FROM users WHERE email = $1", userEmail).Scan(&id)
	}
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

// What the mock upstream can do. A test of the contract covers it.
const capabilities = `{"streaming": true, "sampling": true}`

// catalog creates one model, the provider model that serves it, their route and prices.
// The verification flags and the probe are fixtures: they describe the mock upstream,
// whose behaviour the tests control, and say nothing about any real provider.
func (s *seeder) catalog(staffID uuid.UUID) {
	providerID, providerModelID, modelID := ids.New(), ids.New(), ids.New()
	s.exec(`INSERT INTO providers (id, slug, display_name, gateway_provider_name, kind, status)
	        VALUES ($1, 'mock-upstream', 'Mock upstream', 'mock-upstream', 'custom', 'active')`, providerID)
	s.exec(`INSERT INTO provider_models (id, provider_id, upstream_model_id, modality, context_window,
	                                     max_output_tokens, default_output_cap, capabilities, status)
	        VALUES ($1, $2, 'mock-chat-1', 'chat', 128000, 16384, 4096, $3, 'active')`, providerModelID, providerID, capabilities)
	s.exec(`INSERT INTO models (id, slug, display_name, modality, status, visibility)
	        VALUES ($1, 'mock-chat-1', 'Mock chat 1', 'chat', 'draft', 'public')`, modelID)
	s.exec(`INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id, status)
	        SELECT $1, $2, $3, id, 'disabled' FROM gateway_profiles WHERE name = 'managed-default'`,
		ids.New(), modelID, providerModelID)
	s.activate()

	// After the route: a price counts for the routes that exist when it is requested.
	s.exec(`INSERT INTO provider_price_versions (id, provider_model_id, input_usd_per_mtok, output_usd_per_mtok,
	                                             effective_from, source, approval_request_id, created_by)
	        VALUES ($1, $2, $3, $4, now(), $5, $6, $7)`,
		ids.New(), providerModelID, providerInputUSD, providerOutputUSD, source,
		s.approve(staffID, "price_change", "provider_model", providerModelID, map[string]string{
			"input_usd_per_mtok": providerInputUSD, "output_usd_per_mtok": providerOutputUSD,
		}), staffID)
	s.exec(`INSERT INTO model_price_versions (id, model_id, pricing_mode, input_usd_per_mtok, output_usd_per_mtok,
	                                          effective_from, approval_request_id, created_by)
	        VALUES ($1, $2, 'fixed', $3, $4, now(), $5, $6)`,
		ids.New(), modelID, listInputUSD, listOutputUSD,
		s.approve(staffID, "price_change", "model", modelID, map[string]string{
			"pricing_mode": "fixed", "input_usd_per_mtok": listInputUSD, "output_usd_per_mtok": listOutputUSD,
		}), staffID)
}

// The rows that the seed made, by the names that it gave them.
const (
	seededProviderModel = `(SELECT pm.id FROM provider_models pm JOIN providers p ON p.id = pm.provider_id
	                         WHERE p.slug = 'mock-upstream' AND pm.upstream_model_id = 'mock-chat-1')`
	seededModel = "(SELECT id FROM models WHERE slug = 'mock-chat-1')"
)

// activate takes the way that staff take: verify the provider model, probe the route, start the route,
// start the model. Every step is a statement of its own, because the database looks at the stored row.
// It changes nothing where all of that is so already.
func (s *seeder) activate() {
	// What somebody stopped in the staff console.
	s.exec("UPDATE providers SET status = 'active', updated_at = now() WHERE slug = 'mock-upstream' AND status <> 'active'")
	s.exec("UPDATE gateway_profiles SET status = 'active' WHERE name = 'managed-default' AND status <> 'active'")
	// A new capability takes both flags back, so they come after it.
	s.exec("UPDATE provider_models SET capabilities = $1, updated_at = now() WHERE id = "+seededProviderModel+
		" AND NOT capabilities @> $1", capabilities)
	s.exec(`UPDATE provider_models SET usage_reliability = 'verified', cap_verified = true, status = 'active', updated_at = now()
	         WHERE id = ` + seededProviderModel + ` AND (usage_reliability, cap_verified, status) IS DISTINCT FROM ('verified', true, 'active')`)
	s.start()
}

// start probes and starts the route, and then the model. The database refuses that when somebody has changed
// what it rests on, for example the prices. The rest of the seed is done all the same, because the caller
// needs the new API key, and the log says why the model does not serve.
func (s *seeder) start() {
	if s.err != nil {
		return
	}
	savepoint, err := s.tx.Begin(s.ctx)
	if err != nil {
		s.err = err
		return
	}
	in := seeder{ctx: s.ctx, tx: savepoint}
	// The oldest is the one of the seed: the price does not count for a later one.
	theRoute := " WHERE id = (SELECT id FROM model_routes WHERE model_id = " + seededModel + " AND provider_model_id = " + seededProviderModel +
		" ORDER BY created_at, id LIMIT 1) AND NOT EXISTS (SELECT FROM model_routes o WHERE o.model_id = model_routes.model_id AND o.status = 'active')"
	in.exec("UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed', last_probe_error = NULL, updated_at = now()" + theRoute)
	in.exec("UPDATE model_routes SET status = 'active', updated_at = now()" + theRoute)
	in.exec("UPDATE models SET status = 'active', updated_at = now() WHERE id = " + seededModel + " AND status IN ('draft', 'disabled')")
	if in.err == nil {
		s.err = savepoint.Commit(s.ctx)
		return
	}
	s.err = savepoint.Rollback(s.ctx)
	var refusal *pgconn.PgError
	if !errors.As(in.err, &refusal) || refusal.Code != checkViolation ||
		refusal.ConstraintName != "model_routes_activation" && refusal.ConstraintName != "models_activation" {
		s.err = in.err
	} else if s.err == nil {
		slog.WarnContext(s.ctx, "the seeded model does not serve", "reason", refusal.Message)
	}
}

const checkViolation = "23514"

// repair makes a database usable again that the seed filled earlier: migration 0018 stops a route that no
// probe has passed, a test may have withdrawn the output cap, and a rate grows too old.
func (s *seeder) repair() {
	s.activate()
	if s.err != nil {
		return
	}
	// Half of the largest age, so that the new rate lasts for a while. A database before migration 0019
	// has no such setting, and a planned rate is somebody's work.
	var old bool
	s.err = s.tx.QueryRow(s.ctx, `
		SELECT coalesce((SELECT NOT EXISTS (SELECT FROM fx_rates WHERE base_currency = 'USD' AND quote_currency = $1
		                                     AND effective_from > now() - value::text::integer * interval '30 minutes')
		                   FROM system_settings WHERE key = 'fx_max_age'), false)`, currency).Scan(&old)
	if s.err == nil && old {
		s.exec(`UPDATE fx_rates SET effective_to = now()
		         WHERE base_currency = 'USD' AND quote_currency = $1 AND effective_from <= now() AND (effective_to IS NULL OR effective_to > now())`, currency)
		s.fxRate(s.staff())
	}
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

// credit posts a goodwill credit to the wallet of an organization: the only posting of free
// credit that needs neither a payment nor an exception to an invariant.
func (s *seeder) credit(orgID, staffID uuid.UUID) {
	if s.err != nil {
		return
	}
	var walletID uuid.UUID
	var balance int64
	s.err = s.tx.QueryRow(s.ctx, `
		UPDATE wallets SET balance_micros = balance_micros + $3, non_refundable_micros = non_refundable_micros + $3, updated_at = now()
		 WHERE org_id = $1 AND currency = $2 AND status = 'active' RETURNING id, balance_micros`,
		orgID, currency, creditMicros).Scan(&walletID, &balance)
	if errors.Is(s.err, pgx.ErrNoRows) {
		s.err = fmt.Errorf("organization %s has no active wallet in %s", orgID, currency)
		return
	}
	transactionID := ids.New()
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
	        SELECT $1, $2, id, 'credit', $3, currency, $4
	          FROM ledger_accounts WHERE kind = 'customer_wallet' AND wallet_id = $5`,
		ids.New(), transactionID, creditMicros, balance, walletID)
}
