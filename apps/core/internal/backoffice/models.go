package backoffice

import (
	"context"
	"fmt"
	"reflect"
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

// Model is what customers ask for by its slug.
type Model struct {
	ID          uuid.UUID `json:"id"`
	Slug        string    `json:"slug"`
	DisplayName string    `json:"display_name"`
	Description *string   `json:"description"`
	Family      *string   `json:"family"`
	Modality    string    `json:"modality"`
	Visibility  string    `json:"visibility"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// fields are what staff write.
func (m Model) fields() map[string]any {
	return map[string]any{
		"slug": m.Slug, "display_name": m.DisplayName, "description": m.Description, "family": m.Family,
		"modality": m.Modality, "visibility": m.Visibility, "status": m.Status,
	}
}

// ModelDetail is one model with its routes. The Admin API adds the price in force, which belongs to
// another package.
type ModelDetail struct {
	Model
	Routes []Route  `json:"routes"`
	Unmet  []string `json:"unmet"`
}

// NewModel is the body of POST /models.
type NewModel struct {
	Slug        string  `json:"slug"`
	DisplayName string  `json:"display_name"`
	Description *string `json:"description"`
	Family      *string `json:"family"`
	Modality    string  `json:"modality"`
	Visibility  string  `json:"visibility"`
}

// ModelChange is the body of PATCH /models/{id}. The slug and the modality never change.
type ModelChange struct {
	DisplayName webapi.Field[string] `json:"display_name"`
	Description webapi.Field[string] `json:"description"`
	Family      webapi.Field[string] `json:"family"`
	Visibility  webapi.Field[string] `json:"visibility"`
	Status      webapi.Field[string] `json:"status"`
}

// ModelFilter selects models. An empty field selects all.
type ModelFilter struct{ Status, Modality, Visibility string }

const (
	modelColumns       = "id, slug, display_name, description, family, modality, visibility, status, created_at, updated_at"
	longestSlug        = 128
	longestDescription = 2000
	longestFamily      = 100
)

func modelTarget(id uuid.UUID) target { return target{kind: "model", id: id.String()} }

// Models lists the models, also those that customers do not see.
func (s *Service) Models(ctx context.Context, f ModelFilter, page webapi.Page) (webapi.List[Model], error) {
	rows, _ := s.pool.Query(ctx, "SELECT "+modelColumns+` FROM models
		 WHERE id < $1 AND ($2 = '' OR status = $2) AND ($3 = '' OR modality = $3) AND ($4 = '' OR visibility = $4)
		 ORDER BY id DESC LIMIT $5`, page.Before, f.Status, f.Modality, f.Visibility, page.Limit+1)
	found, err := pgx.CollectRows(rows, pgx.RowToStructByName[Model])
	if err != nil {
		return webapi.List[Model]{}, fmt.Errorf("list the models: %w", err)
	}
	return webapi.ListOf(found, page, func(m Model) uuid.UUID { return m.ID }), nil
}

// Model returns one model with its routes, and with what keeps it from being served.
func (s *Service) Model(ctx context.Context, id uuid.UUID) (ModelDetail, error) {
	return within(ctx, s, func(tx pgx.Tx) (d ModelDetail, err error) {
		if d.Model, err = model(ctx, tx, id, ""); err != nil {
			return d, err
		}
		rows, _ := tx.Query(ctx, routeQuery+"WHERE r.model_id = $1 ORDER BY r.id DESC", id)
		if d.Routes, err = pgx.CollectRows(rows, scanRoute); err != nil {
			return d, fmt.Errorf("read the routes of a model: %w", err)
		}
		d.Unmet, err = unmet(ctx, tx, "SELECT model_unmet($1)", id)
		return d, err
	})
}

func model(ctx context.Context, tx pgx.Tx, id uuid.UUID, lock string) (Model, error) {
	return exactlyOne(ctx, tx, "a model", pgx.RowToStructByName[Model], "SELECT "+modelColumns+" FROM models WHERE id = $1 "+lock, id)
}

// unmet asks the database what keeps a route or a model from starting.
func unmet(ctx context.Context, tx pgx.Tx, sql string, id uuid.UUID) (words []string, _ error) {
	if err := tx.QueryRow(ctx, sql, id).Scan(&words); err != nil {
		return nil, fmt.Errorf("read the activation rule: %w", err)
	}
	return words, nil
}

// CreateModel stores a model as a draft. Its slug is used for good.
func (s *Service) CreateModel(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, in NewModel) (Model, error) {
	var check problem.Check
	check.That(len(in.Slug) <= longestSlug && modelSlug.MatchString(in.Slug), "slug",
		"Must have one or two parts, joined by a slash, of a-z and 0-9 with a single dot, _ or - inside, and at most 128 characters.")
	checkName(&check, &in.DisplayName)
	in.Description = checkOptional(&check, "description", in.Description, longestDescription)
	in.Family = checkOptional(&check, "family", in.Family, longestFamily)
	checkOne(&check, "modality", in.Modality, modalities...)
	checkOne(&check, "visibility", in.Visibility, "public", "private")
	if err := check.Err(); err != nil {
		return Model{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (m Model, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return m, err
		}
		rows, _ := tx.Query(ctx, `INSERT INTO models (id, slug, display_name, description, family, modality, visibility)
		                          VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+modelColumns,
			ids.New(), in.Slug, in.DisplayName, in.Description, in.Family, in.Modality, in.Visibility)
		m, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Model])
		if err != nil {
			return m, refused("store a model", err)
		}
		return m, created(ctx, tx, c, session, claim, audit.ModelCreated, modelTarget(m.ID), m, m.fields())
	})
}

// UpdateModel changes a model or its status. It starts only with an active route that is fit.
func (s *Service) UpdateModel(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID, in ModelChange) (Model, error) {
	var check problem.Check
	given(&check, "display_name", in.DisplayName, func(string) { checkName(&check, in.DisplayName.Value) })
	in.Description.Value = checkOptional(&check, "description", in.Description.Value, longestDescription)
	in.Family.Value = checkOptional(&check, "family", in.Family.Value, longestFamily)
	given(&check, "visibility", in.Visibility, func(v string) { checkOne(&check, "visibility", v, "public", "private") })
	given(&check, "status", in.Status, func(v string) { checkOne(&check, "status", v, "draft", "active", "deprecated", "disabled") })
	if err := check.Err(); err != nil {
		return Model{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (m Model, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return m, err
		}
		old, err := model(ctx, tx, id, "FOR NO KEY UPDATE")
		if err != nil {
			return m, err
		}
		m = old
		if in.DisplayName.Set {
			m.DisplayName = *in.DisplayName.Value
		}
		if in.Description.Set {
			m.Description = in.Description.Value
		}
		if in.Family.Set {
			m.Family = in.Family.Value
		}
		if in.Visibility.Set {
			m.Visibility = *in.Visibility.Value
		}
		if in.Status.Set {
			m.Status = *in.Status.Value
		}
		if reflect.DeepEqual(m, old) {
			return m, nil
		}
		switch {
		case m.Status == old.Status:
		case m.Status == "deprecated" && old.Status != "active": // a deprecated model is served
			return m, problem.Conflict.With("Only an active model can become deprecated.")
		case m.Status == "active":
			if _, err := tx.Exec(ctx, "SELECT FROM model_routes WHERE model_id = $1 AND status = 'active' FOR NO KEY UPDATE", id); err != nil {
				return m, fmt.Errorf("lock the route of a model: %w", err)
			}
			words, err := unmet(ctx, tx, "SELECT model_unmet($1)", id)
			if err != nil {
				return m, err
			}
			if len(words) > 0 {
				return m, problem.Unmet(words)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE models SET display_name = $2, description = $3, family = $4, visibility = $5, status = $6, updated_at = now()
		                            WHERE id = $1`, id, m.DisplayName, m.Description, m.Family, m.Visibility, m.Status); err != nil {
			return m, refused("change a model", err)
		}
		if m, err = model(ctx, tx, id, ""); err != nil {
			return m, err
		}
		before, after := changes(old.fields(), m.fields())
		return m, updated(ctx, tx, c, session, audit.ModelUpdated, modelTarget(id), before, after, "", nil)
	})
}
