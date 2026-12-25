package backoffice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// ProviderModel is one model of one provider, with what bounds a request and its price.
type ProviderModel struct {
	ID               uuid.UUID `json:"id"`
	ProviderID       uuid.UUID `json:"provider_id"`
	ProviderSlug     string    `json:"provider_slug"`
	UpstreamModelID  string    `json:"upstream_model_id"`
	Modality         string    `json:"modality"`
	ContextWindow    *int64    `json:"context_window"`
	MaxOutputTokens  *int64    `json:"max_output_tokens"`
	DefaultOutputCap *int64    `json:"default_output_cap"`
	// As it is stored. Staff must also see, and be able to correct, what Core cannot read.
	Capabilities     json.RawMessage `json:"capabilities"`
	UsageReliability string          `json:"usage_reliability"`
	CapVerified      bool            `json:"cap_verified"`
	Status           string          `json:"status"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// fields are what staff write.
func (m ProviderModel) fields() map[string]any {
	return map[string]any{
		"provider_id": m.ProviderID, "upstream_model_id": m.UpstreamModelID, "modality": m.Modality, "context_window": m.ContextWindow,
		"max_output_tokens": m.MaxOutputTokens, "default_output_cap": m.DefaultOutputCap, "capabilities": m.Capabilities,
		"usage_reliability": m.UsageReliability, "cap_verified": m.CapVerified, "status": m.Status,
	}
}

// UpdatedProviderModel is a provider model after a change, with the ids of the routes that the change stopped.
type UpdatedProviderModel struct {
	ProviderModel
	StoppedRoutes []uuid.UUID `json:"stopped_routes"`
}

// NewProviderModel is the body of POST /provider-models.
type NewProviderModel struct {
	ProviderID       string                        `json:"provider_id"`
	UpstreamModelID  string                        `json:"upstream_model_id"`
	Modality         string                        `json:"modality"`
	ContextWindow    *int64                        `json:"context_window"`
	MaxOutputTokens  *int64                        `json:"max_output_tokens"`
	DefaultOutputCap *int64                        `json:"default_output_cap"`
	Capabilities     webapi.Field[json.RawMessage] `json:"capabilities"`
}

// ProviderModelChange is the body of PATCH /provider-models/{id}.
type ProviderModelChange struct {
	Modality         webapi.Field[string]          `json:"modality"`
	ContextWindow    webapi.Field[int64]           `json:"context_window"`
	MaxOutputTokens  webapi.Field[int64]           `json:"max_output_tokens"`
	DefaultOutputCap webapi.Field[int64]           `json:"default_output_cap"`
	Capabilities     webapi.Field[json.RawMessage] `json:"capabilities"`
	UsageReliability webapi.Field[string]          `json:"usage_reliability"`
	CapVerified      webapi.Field[bool]            `json:"cap_verified"`
	Status           webapi.Field[string]          `json:"status"`
	Reason           string                        `json:"reason"`
	// SeenUpdatedAt is the updated_at of the provider model as the person read it. A verification needs it:
	// it says something about the values that were read, not about those that came since.
	SeenUpdatedAt webapi.Field[string] `json:"seen_updated_at"`

	seen time.Time // the same, read by check
}

// ProviderModelFilter selects provider models. An empty field selects all.
type ProviderModelFilter struct {
	ProviderID       *uuid.UUID
	Modality, Status string
}

const (
	lowestOutputCap    = 16 // the gateway raises a smaller one
	highestImageTokens = 100_000
)

// efforts are the values of reasoning_effort, in the order in which they are stored.
var efforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

const providerModelQuery = `
	SELECT pm.id, pm.provider_id, p.slug AS provider_slug, pm.upstream_model_id, pm.modality, pm.context_window, pm.max_output_tokens,
	       pm.default_output_cap, pm.capabilities, pm.usage_reliability, pm.cap_verified, pm.status, pm.created_at, pm.updated_at
	  FROM provider_models pm JOIN providers p ON p.id = pm.provider_id `

func providerModelTarget(id uuid.UUID) target { return target{kind: "provider_model", id: id.String()} }

// ProviderModels lists the provider models.
func (s *Service) ProviderModels(ctx context.Context, f ProviderModelFilter, page webapi.Page) (webapi.List[ProviderModel], error) {
	rows, _ := s.pool.Query(ctx, providerModelQuery+`
		 WHERE pm.id < $1 AND ($2::uuid IS NULL OR pm.provider_id = $2) AND ($3 = '' OR pm.modality = $3) AND ($4 = '' OR pm.status = $4)
		 ORDER BY pm.id DESC LIMIT $5`, page.Before, f.ProviderID, f.Modality, f.Status, page.Limit+1)
	found, err := pgx.CollectRows(rows, pgx.RowToStructByName[ProviderModel])
	if err != nil {
		return webapi.List[ProviderModel]{}, fmt.Errorf("list the provider models: %w", err)
	}
	return webapi.ListOf(found, page, func(m ProviderModel) uuid.UUID { return m.ID }), nil
}

// ProviderModel returns one provider model.
func (s *Service) ProviderModel(ctx context.Context, id uuid.UUID) (ProviderModel, error) {
	return within(ctx, s, func(tx pgx.Tx) (ProviderModel, error) { return providerModel(ctx, tx, id, "") })
}

func providerModel(ctx context.Context, tx pgx.Tx, id uuid.UUID, lock string) (ProviderModel, error) {
	return exactlyOne(ctx, tx, "a provider model", pgx.RowToStructByName[ProviderModel], providerModelQuery+"WHERE pm.id = $1 "+lock, id)
}

// checkCount checks a number of tokens.
func checkCount(c *problem.Check, field string, value *int64, lowest int64) {
	c.That(value == nil || *value >= lowest && *value <= math.MaxInt32, field,
		"Must be a number from "+strconv.FormatInt(lowest, 10)+" to 2147483647, or null.")
}

// checkOutputLimits checks the two limits together. The hold of a chat request rests on them.
func checkOutputLimits(c *problem.Check, m ProviderModel) {
	for _, limit := range []struct {
		field string
		value *int64
	}{{"max_output_tokens", m.MaxOutputTokens}, {"default_output_cap", m.DefaultOutputCap}} {
		if m.Modality == "chat" {
			c.That(limit.value != nil, limit.field, "A chat model needs it.")
		} else {
			c.That(limit.value == nil, limit.field, "An embedding model has none; it must be null.")
		}
	}
	if m.MaxOutputTokens != nil && m.DefaultOutputCap != nil {
		c.That(*m.DefaultOutputCap <= *m.MaxOutputTokens, "default_output_cap", "Must be at most max_output_tokens.")
	}
}

// checkCapabilities reads capabilities strictly and returns them in the one form that is stored. A name
// that Core does not know must not be dropped in silence.
func checkCapabilities(c *problem.Check, raw json.RawMessage) json.RawMessage {
	const field = "capabilities"
	var names map[string]json.RawMessage
	if err := json.Unmarshal(raw, &names); !c.That(err == nil, field, "Must be an object.") {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if !c.That(string(names[name]) != "null", field, "Holds null. A name that is left out means no.") {
			return nil
		}
	}
	var can catalog.Capabilities
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&can); err != nil {
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) {
			c.That(false, field+"."+wrongType.Field, "Has the wrong type.")
		} else {
			c.That(false, field, "Holds a name that is not a capability.")
		}
		return nil
	}
	if _, present := names["image_input_tokens"]; present {
		c.That(can.ImageInputTokens >= 1 && can.ImageInputTokens <= highestImageTokens, field+".image_input_tokens", "Must be a number from 1 to 100000.")
	}
	c.That(!can.Vision || can.ImageInputTokens != 0, field+".vision", "Needs image_input_tokens.")
	c.That(!can.ForcedToolChoice || can.Tools, field+".forced_tool_choice", "Needs tools.")
	sorted := []string{}
	for _, word := range efforts {
		if slices.Contains(can.ReasoningEfforts, word) {
			sorted = append(sorted, word)
		}
	}
	c.That(len(sorted) == len(can.ReasoningEfforts), field+".reasoning_efforts", "Must hold different words of none, minimal, low, medium, high, xhigh, max.")
	can.ReasoningEfforts = sorted
	stored, _ := json.Marshal(can) // a struct of booleans, a number and texts
	return stored
}

// sameCapabilities reports whether both say the same. What cannot be read is not the same as anything.
func sameCapabilities(a, b json.RawMessage) bool {
	var x, y catalog.Capabilities
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// CreateProviderModel stores a provider model. It is active, and nothing about it is verified.
func (s *Service) CreateProviderModel(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, in NewProviderModel) (ProviderModel, error) {
	var check problem.Check
	providerID := checkID(&check, "provider_id", in.ProviderID)
	check.That(upstreamModel.MatchString(in.UpstreamModelID), "upstream_model_id", "Must have from 1 to 200 visible ASCII characters.")
	checkOne(&check, "modality", in.Modality, modalities...)
	checkCount(&check, "context_window", in.ContextWindow, 1)
	checkCount(&check, "max_output_tokens", in.MaxOutputTokens, lowestOutputCap)
	checkCount(&check, "default_output_cap", in.DefaultOutputCap, lowestOutputCap)
	capabilities := json.RawMessage("{}")
	given(&check, "capabilities", in.Capabilities, func(raw json.RawMessage) { capabilities = checkCapabilities(&check, raw) })
	if check.Err() == nil {
		checkOutputLimits(&check, ProviderModel{Modality: in.Modality, MaxOutputTokens: in.MaxOutputTokens, DefaultOutputCap: in.DefaultOutputCap})
	}
	if err := check.Err(); err != nil {
		return ProviderModel{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (m ProviderModel, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return m, err
		}
		id := ids.New()
		_, err := tx.Exec(ctx, `
			INSERT INTO provider_models (id, provider_id, upstream_model_id, modality, context_window, max_output_tokens, default_output_cap, capabilities, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'active')`,
			id, providerID, in.UpstreamModelID, in.Modality, in.ContextWindow, in.MaxOutputTokens, in.DefaultOutputCap, capabilities)
		if err != nil {
			return m, refused("store a provider model", err)
		}
		if m, err = providerModel(ctx, tx, id, ""); err != nil {
			return m, err
		}
		return m, created(ctx, tx, c, session, claim, audit.ProviderModelCreated, providerModelTarget(id), m, m.fields())
	})
}

// check checks what does not depend on the stored values.
func (in *ProviderModelChange) check() error {
	var check problem.Check
	given(&check, "modality", in.Modality, func(v string) { checkOne(&check, "modality", v, modalities...) })
	checkCount(&check, "context_window", in.ContextWindow.Value, 1)
	checkCount(&check, "max_output_tokens", in.MaxOutputTokens.Value, lowestOutputCap)
	checkCount(&check, "default_output_cap", in.DefaultOutputCap.Value, lowestOutputCap)
	given(&check, "capabilities", in.Capabilities, func(raw json.RawMessage) { *in.Capabilities.Value = checkCapabilities(&check, raw) })
	verifying := ""
	given(&check, "usage_reliability", in.UsageReliability, func(v string) {
		checkOne(&check, "usage_reliability", v, "verified", "unverified")
		if v == "verified" {
			verifying = "usage_reliability"
		}
	})
	given(&check, "cap_verified", in.CapVerified, func(v bool) {
		if v && verifying == "" {
			verifying = "cap_verified"
		}
	})
	given(&check, "status", in.Status, func(v string) { checkOne(&check, "status", v, "active", "deprecated", "disabled") })
	given(&check, "seen_updated_at", in.SeenUpdatedAt, func(v string) {
		var err error
		in.seen, err = time.Parse(time.RFC3339, v)
		check.That(err == nil, "seen_updated_at", "Must be an RFC 3339 time.")
	})
	check.That(verifying == "" || in.SeenUpdatedAt.Set, "seen_updated_at", "A verification needs the updated_at of the provider model that was read.")
	in.Reason = strings.TrimSpace(in.Reason)
	check.Text("reason", in.Reason, 10, 1000) // it says where the evidence is

	// A person verifies the values that are there, not those of the same request.
	for _, other := range []struct {
		field string
		set   bool
	}{
		{"modality", in.Modality.Set}, {"context_window", in.ContextWindow.Set}, {"max_output_tokens", in.MaxOutputTokens.Set},
		{"default_output_cap", in.DefaultOutputCap.Set}, {"capabilities", in.Capabilities.Set}, {"usage_reliability", in.UsageReliability.Set},
		{"cap_verified", in.CapVerified.Set}, {"status", in.Status.Set},
	} {
		check.That(verifying == "" || !other.set || other.field == verifying, other.field, "Setting "+verifying+" to verified is a request of its own.")
	}
	return check.Err()
}

// UpdateProviderModel changes a provider model. The database takes both verified flags back when the model
// may do more than what was verified, and stops the routes that no longer have what they rest on.
func (s *Service) UpdateProviderModel(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID, in ProviderModelChange) (UpdatedProviderModel, error) {
	if err := in.check(); err != nil {
		return UpdatedProviderModel{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (u UpdatedProviderModel, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return u, err
		}
		old, err := providerModel(ctx, tx, id, "FOR NO KEY UPDATE OF pm")
		if err != nil {
			return u, err
		}
		if in.SeenUpdatedAt.Set && !in.seen.Equal(old.UpdatedAt) {
			return u, problem.Conflict.With("The provider model has changed since it was read. Read it again.")
		}
		wanted := old
		if in.Modality.Set {
			wanted.Modality = *in.Modality.Value
		}
		if in.ContextWindow.Set {
			wanted.ContextWindow = in.ContextWindow.Value
		}
		if in.MaxOutputTokens.Set {
			wanted.MaxOutputTokens = in.MaxOutputTokens.Value
		}
		if in.DefaultOutputCap.Set {
			wanted.DefaultOutputCap = in.DefaultOutputCap.Value
		}
		if in.Capabilities.Set && !sameCapabilities(old.Capabilities, *in.Capabilities.Value) {
			wanted.Capabilities = *in.Capabilities.Value
		}
		if in.UsageReliability.Set {
			wanted.UsageReliability = *in.UsageReliability.Value
		}
		if in.CapVerified.Set {
			wanted.CapVerified = *in.CapVerified.Value
		}
		if in.Status.Set {
			wanted.Status = *in.Status.Value
		}
		if in.Modality.Set || in.MaxOutputTokens.Set || in.DefaultOutputCap.Set { // nothing else stands in the way of stopping
			var check problem.Check
			checkOutputLimits(&check, wanted)
			if err := check.Err(); err != nil {
				return u, err
			}
		}
		u = UpdatedProviderModel{ProviderModel: old, StoppedRoutes: []uuid.UUID{}}
		if reflect.DeepEqual(wanted, old) {
			return u, nil
		}
		active, err := activeRoutes(ctx, tx, []uuid.UUID{id})
		if err != nil {
			return u, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE provider_models SET modality = $2, context_window = $3, max_output_tokens = $4, default_output_cap = $5, capabilities = $6,
			       usage_reliability = $7, cap_verified = $8, status = $9, updated_at = now()
			 WHERE id = $1`, id, wanted.Modality, wanted.ContextWindow, wanted.MaxOutputTokens, wanted.DefaultOutputCap, wanted.Capabilities,
			wanted.UsageReliability, wanted.CapVerified, wanted.Status); err != nil {
			return u, refused("change a provider model", err)
		}
		if u.ProviderModel, err = providerModel(ctx, tx, id, ""); err != nil { // with what the database set back
			return u, err
		}
		if u.StoppedRoutes, err = stopped(ctx, tx, active); err != nil {
			return u, err
		}
		before, after := changes(old.fields(), u.fields())
		return u, updated(ctx, tx, c, session, audit.ProviderModelUpdated, providerModelTarget(id), before, after, in.Reason, u.StoppedRoutes)
	})
}
