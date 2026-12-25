package backoffice

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// What may serve a customer is decided by the database (migration 0018): route_unmet and model_unmet
// say what is missing, and triggers refuse to start what is not fit and stop what no longer is. The
// code here asks for the words and never repeats the rule.
//
// Every change takes its locks in this order: staff user, provider, provider model, model, route. The
// key of a request and the audit row come last. The locks are FOR NO KEY UPDATE, because a request of a
// customer refers to these rows, and must not wait for staff.

var (
	providerName  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`) // no slash: the gateway splits "provider/model" at the first one
	modelSlug     = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)?$`)
	upstreamModel = regexp.MustCompile(`^[!-~]{1,200}$`)
)

var modalities = []string{"chat", "embedding"}

// refusals are the constraints that a request of staff can meet, with what the caller learns.
var refusals = map[string]*problem.Error{
	"providers_slug_key":                                problem.Conflict.With("A provider has this slug."),
	"providers_gateway_provider_name_key":               problem.Conflict.With("A provider has this name in the gateway."),
	"provider_models_provider_id_fkey":                  problem.Invalid("provider_id", "There is no such provider."),
	"provider_models_provider_id_upstream_model_id_key": problem.Conflict.With("The provider has this model already."),
	"models_slug_key":                                   problem.Conflict.With("A model has this slug."),
	"model_routes_active_model_id_key":                  problem.Conflict.With("Another route of the model is active."),
}

// refused turns the refusal of a constraint or a trigger into the answer for the caller. Any other
// error is a fault, with the text of what was tried.
func refused(what string, err error) error {
	if err == nil {
		return nil
	}
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
		if refusal := refusals[pgErr.ConstraintName]; refusal != nil {
			return refusal
		}
		// The words were read before, so something has changed since. The trigger names them again.
		if pgErr.ConstraintName == "model_routes_activation" || pgErr.ConstraintName == "models_activation" {
			if _, words, found := strings.Cut(pgErr.Message, ": "); found {
				return problem.Unmet(strings.Split(words, ", "))
			}
		}
	}
	return fmt.Errorf("%s: %w", what, err)
}

// checkName checks a name for people and removes the spaces around it.
func checkName(c *problem.Check, name *string) {
	*name = strings.TrimSpace(*name)
	c.Text("display_name", *name, 1, 100)
}

// checkOptional checks a text that may be missing. An empty one is none.
func checkOptional(c *problem.Check, field string, value *string, longest int) *string {
	if value == nil {
		return nil
	}
	text := strings.TrimSpace(*value)
	c.Text(field, text, 0, longest)
	if text == "" {
		return nil
	}
	return &text
}

func checkOne(c *problem.Check, field, value string, values ...string) {
	c.That(slices.Contains(values, value), field, "Must be one of "+strings.Join(values, ", ")+".")
}

// checkID reads an id of a body. The caller asks the database whether it names anything.
func checkID(c *problem.Check, field, text string) uuid.UUID {
	id, err := uuid.Parse(text)
	c.That(err == nil && len(text) == 36, field, "Must be a UUID.") // Parse also takes other spellings
	return id
}

// given calls set with the value of a field of a PATCH request, unless it is left out. The field must
// not be null.
func given[T any](c *problem.Check, field string, f webapi.Field[T], set func(T)) {
	if f.Set && c.That(f.Value != nil, field, "Must not be null.") {
		set(*f.Value)
	}
}

// changes returns the fields that differ, as they were and as they are.
func changes(old, now map[string]any) (before, after map[string]any) {
	before, after = map[string]any{}, map[string]any{}
	for name, value := range now {
		if !reflect.DeepEqual(old[name], value) {
			before[name], after[name] = old[name], value
		}
	}
	return before, after
}

// created ends the transaction that made something: the answer for a repetition, then the audit row.
func created(ctx context.Context, tx pgx.Tx, c webapi.Client, session staff.Session, claim *idempotency.Claim,
	action audit.Action, t target, answer any, fields map[string]any) error {
	if err := claim.Complete(ctx, tx, idempotency.Result{Status: http.StatusCreated, Body: answer}); err != nil {
		return err
	}
	return write(ctx, tx, c, session, action, t, nil, fields)
}

// exactlyOne reads a row, or returns problem.NotFound.
func exactlyOne[T any](ctx context.Context, tx pgx.Tx, what string, scan pgx.RowToFunc[T], sql string, args ...any) (T, error) {
	rows, _ := tx.Query(ctx, sql, args...)
	found, err := pgx.CollectExactlyOneRow(rows, scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return found, problem.NotFound
	}
	if err != nil {
		return found, fmt.Errorf("read %s: %w", what, err)
	}
	return found, nil
}

// activeRoutes locks the routes of provider models and returns those that are active. Nobody can start
// another one before the end of the transaction, if it has locked the provider or the provider models.
func activeRoutes(ctx context.Context, tx pgx.Tx, providerModels []uuid.UUID) ([]uuid.UUID, error) {
	rows, _ := tx.Query(ctx, "SELECT id, status FROM model_routes WHERE provider_model_id = ANY($1) ORDER BY id FOR NO KEY UPDATE", providerModels)
	active := []uuid.UUID{}
	var id uuid.UUID
	var status string
	if _, err := pgx.ForEachRow(rows, []any{&id, &status}, func() error {
		if status == "active" {
			active = append(active, id)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("lock the routes: %w", err)
	}
	return active, nil
}

// stopped returns which of the routes that were active are not any more. The database has stopped them.
func stopped(ctx context.Context, tx pgx.Tx, active []uuid.UUID) ([]uuid.UUID, error) {
	rows, _ := tx.Query(ctx, "SELECT id FROM model_routes WHERE id = ANY($1) AND status <> 'active' ORDER BY id", active)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("read the routes that stopped: %w", err)
	}
	return ids, nil
}

// updated writes the audit row of a change, with the routes that it stopped.
func updated(ctx context.Context, tx pgx.Tx, c webapi.Client, session staff.Session, action audit.Action, t target,
	before, after map[string]any, reason string, stopped []uuid.UUID) error {
	if reason != "" {
		after["reason"] = reason
	}
	if len(stopped) > 0 {
		after["stopped_routes"] = stopped
	}
	return write(ctx, tx, c, session, action, t, before, after)
}
