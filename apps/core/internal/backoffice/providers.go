package backoffice

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// Provider is a provider that the configuration of the gateway declares.
type Provider struct {
	ID                  uuid.UUID `json:"id"`
	Slug                string    `json:"slug"`
	DisplayName         string    `json:"display_name"`
	GatewayProviderName string    `json:"gateway_provider_name"`
	Kind                string    `json:"kind"`
	Status              string    `json:"status"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// fields are what staff write.
func (p Provider) fields() map[string]any {
	return map[string]any{"slug": p.Slug, "display_name": p.DisplayName, "gateway_provider_name": p.GatewayProviderName, "kind": p.Kind, "status": p.Status}
}

// UpdatedProvider is a provider after a change, with the ids of the routes that the change stopped.
type UpdatedProvider struct {
	Provider
	StoppedRoutes []uuid.UUID `json:"stopped_routes"`
}

// NewProvider is the body of POST /providers.
type NewProvider struct {
	Slug                string `json:"slug"`
	DisplayName         string `json:"display_name"`
	GatewayProviderName string `json:"gateway_provider_name"`
	Kind                string `json:"kind"`
}

// ProviderChange is the body of PATCH /providers/{id}. The name in the gateway is not in it: another
// provider of the gateway is another provider here, about which nothing is verified.
type ProviderChange struct {
	DisplayName webapi.Field[string] `json:"display_name"`
	Status      webapi.Field[string] `json:"status"`
}

const providerColumns = "id, slug, display_name, gateway_provider_name, kind, status, created_at, updated_at"

func providerTarget(id uuid.UUID) target { return target{kind: "provider", id: id.String()} }

// Providers lists the providers.
func (s *Service) Providers(ctx context.Context, status string, page webapi.Page) (webapi.List[Provider], error) {
	rows, _ := s.pool.Query(ctx, "SELECT "+providerColumns+" FROM providers WHERE id < $1 AND ($2 = '' OR status = $2) ORDER BY id DESC LIMIT $3",
		page.Before, status, page.Limit+1)
	found, err := pgx.CollectRows(rows, pgx.RowToStructByName[Provider])
	if err != nil {
		return webapi.List[Provider]{}, fmt.Errorf("list the providers: %w", err)
	}
	return webapi.ListOf(found, page, func(p Provider) uuid.UUID { return p.ID }), nil
}

// Provider returns one provider.
func (s *Service) Provider(ctx context.Context, id uuid.UUID) (Provider, error) {
	return within(ctx, s, func(tx pgx.Tx) (Provider, error) { return provider(ctx, tx, id, "") })
}

func provider(ctx context.Context, tx pgx.Tx, id uuid.UUID, lock string) (Provider, error) {
	return exactlyOne(ctx, tx, "a provider", pgx.RowToStructByName[Provider], "SELECT "+providerColumns+" FROM providers WHERE id = $1 "+lock, id)
}

// CreateProvider stores a provider.
func (s *Service) CreateProvider(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, in NewProvider) (Provider, error) {
	var check problem.Check
	check.That(providerName.MatchString(in.Slug), "slug", "Must have up to 64 characters of a-z, 0-9, _ and -, and begin with a letter or a digit.")
	checkName(&check, &in.DisplayName)
	check.That(providerName.MatchString(in.GatewayProviderName), "gateway_provider_name",
		"Must have up to 64 characters of a-z, 0-9, _ and -, and begin with a letter or a digit.")
	checkOne(&check, "kind", in.Kind, "builtin", "custom")
	if err := check.Err(); err != nil {
		return Provider{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (p Provider, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return p, err
		}
		rows, _ := tx.Query(ctx, `INSERT INTO providers (id, slug, display_name, gateway_provider_name, kind, status)
		                          VALUES ($1, $2, $3, $4, $5, 'active') RETURNING `+providerColumns,
			ids.New(), in.Slug, in.DisplayName, in.GatewayProviderName, in.Kind)
		p, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Provider])
		if err != nil {
			return p, refused("store a provider", err)
		}
		return p, created(ctx, tx, c, session, claim, audit.ProviderCreated, providerTarget(p.ID), p, p.fields())
	})
}

// UpdateProvider renames, disables or enables a provider. Disabling stops its routes; enabling starts none.
func (s *Service) UpdateProvider(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID, in ProviderChange) (UpdatedProvider, error) {
	var check problem.Check
	given(&check, "display_name", in.DisplayName, func(string) { checkName(&check, in.DisplayName.Value) })
	given(&check, "status", in.Status, func(status string) { checkOne(&check, "status", status, "active", "disabled") })
	if err := check.Err(); err != nil {
		return UpdatedProvider{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (u UpdatedProvider, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return u, err
		}
		old, err := provider(ctx, tx, id, "FOR NO KEY UPDATE")
		if err != nil {
			return u, err
		}
		u = UpdatedProvider{Provider: old, StoppedRoutes: []uuid.UUID{}}
		if in.DisplayName.Set && *in.DisplayName.Value != old.DisplayName {
			if _, err := tx.Exec(ctx, "UPDATE providers SET display_name = $2, updated_at = now() WHERE id = $1", id, *in.DisplayName.Value); err != nil {
				return u, fmt.Errorf("rename a provider: %w", err)
			}
		}
		if in.Status.Set && *in.Status.Value != old.Status {
			rows, _ := tx.Query(ctx, "SELECT id FROM provider_models WHERE provider_id = $1 ORDER BY id FOR NO KEY UPDATE", id)
			models, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return u, fmt.Errorf("lock the models of a provider: %w", err)
			}
			active, err := activeRoutes(ctx, tx, models)
			if err != nil {
				return u, err
			}
			if _, err := tx.Exec(ctx, "UPDATE providers SET status = $2, updated_at = now() WHERE id = $1", id, *in.Status.Value); err != nil {
				return u, fmt.Errorf("set the status of a provider: %w", err)
			}
			if u.StoppedRoutes, err = stopped(ctx, tx, active); err != nil {
				return u, err
			}
		}
		if u.Provider, err = provider(ctx, tx, id, ""); err != nil {
			return u, err
		}
		before, after := changes(old.fields(), u.fields())
		if len(after) == 0 {
			return u, nil
		}
		return u, updated(ctx, tx, c, session, audit.ProviderUpdated, providerTarget(id), before, after, "", u.StoppedRoutes)
	})
}
