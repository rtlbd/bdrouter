package apikeys

import (
	"context"
	"fmt"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

const (
	longestName   = 100
	longestList   = 100
	longestSlug   = 200
	tooManyOrNone = "Must have from 1 to 100 entries, none of them twice."
)

// apply returns the settings of a view with the change, or what is wrong with the change. A name that
// is set to null is wrong. Which models exist is another question.
func (c Change) apply(v View, now time.Time) (View, error) {
	var check problem.Check
	if c.Name.Set && check.That(c.Name.Value != nil, "name", "Is required.") {
		check.Text("name", *c.Name.Value, 1, longestName)
		v.Name = *c.Name.Value
	}
	if c.Scopes.Set && check.That(c.Scopes.Value != nil, "scopes", "Must not be null.") {
		scopes := *c.Scopes.Value
		check.That(len(scopes) > 0 && !slices.ContainsFunc(scopes, func(s string) bool { return s != ScopeInference && s != ScopeModelsRead }) &&
			!repeats(scopes), "scopes", "Must have one or more of "+ScopeInference+" and "+ScopeModelsRead+", none of them twice.")
		v.Scopes = scopes
	}
	if c.AllowedModels.Set {
		v.AllowedModels = nil
		if models := c.AllowedModels.Value; models != nil {
			v.AllowedModels = *models
			if check.That(listed(*models), "allowed_models", tooManyOrNone) {
				for _, slug := range *models {
					if !check.Text("allowed_models", slug, 1, longestSlug) {
						break
					}
				}
			}
		}
	}
	if c.AllowedIPs.Set {
		v.AllowedIPs = nil
		if ranges := c.AllowedIPs.Value; ranges != nil {
			v.AllowedIPs = networks(&check, *ranges)
		}
	}
	v.RPMLimit = limit(&check, "rpm_limit", c.RPMLimit.Set, c.RPMLimit.Value, v.RPMLimit)
	v.TPMLimit = limit(&check, "tpm_limit", c.TPMLimit.Set, c.TPMLimit.Value, v.TPMLimit)
	if c.ExpiresAt.Set {
		v.ExpiresAt = nil
		if at := c.ExpiresAt.Value; at != nil {
			check.That(at.After(now), "expires_at", "Must be in the future.")
			exact := at.UTC().Truncate(time.Microsecond) // as PostgreSQL stores it
			v.ExpiresAt = &exact
		}
	}
	return v, check.Err()
}

func limit(check *problem.Check, field string, set bool, value, old *int64) *int64 {
	if !set {
		return old
	}
	check.That(value == nil || *value >= 1 && *value <= math.MaxInt32, field, "Must be a number from 1 to 2147483647.")
	return value
}

// networks returns the ranges in one spelling, so that they compare with those of a View.
func networks(check *problem.Check, ranges []string) []string {
	normal := make([]string, 0, len(ranges))
	if !check.That(len(ranges) <= longestList, "allowed_ips", tooManyOrNone) {
		return normal
	}
	for _, text := range ranges {
		p, err := netip.ParsePrefix(text)
		if !check.That(err == nil && p == p.Masked() && !p.Addr().Is4In6(), "allowed_ips",
			"Must be address ranges in CIDR notation, such as 192.0.2.0/24, without bits after the prefix.") {
			return normal
		}
		normal = append(normal, p.String())
	}
	check.That(listed(normal), "allowed_ips", tooManyOrNone)
	return normal
}

func listed(values []string) bool {
	return len(values) >= 1 && len(values) <= longestList && !repeats(values)
}

func repeats(values []string) bool {
	seen := map[string]bool{}
	for _, v := range values {
		if seen[v] {
			return true
		}
		seen[v] = true
	}
	return false
}

// knownModels refuses the slugs that no request could name. A private model is one of them: whoever tries
// its slug learns nothing.
func knownModels(ctx context.Context, db querier, slugs []string) error {
	if len(slugs) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		SELECT slug FROM unnest($1::text[]) AS slug
		 WHERE NOT EXISTS (SELECT FROM models m WHERE m.slug = slug.slug AND m.visibility = 'public' AND m.status IN ('active', 'deprecated')) LIMIT 1`, slugs)
	if err != nil {
		return fmt.Errorf("look up the models: %w", err)
	}
	defer rows.Close()
	unknown := rows.Next()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("look up the models: %w", err)
	}
	if unknown {
		return problem.Invalid("allowed_models", "Names a model that does not exist.")
	}
	return nil
}

// widens reports whether a key can do more with the new settings than with the old ones. What it
// cannot compare counts as more.
func widens(old, wanted View) bool {
	return len(missing(wanted.Scopes, old.Scopes)) > 0 ||
		old.AllowedModels != nil && (wanted.AllowedModels == nil || len(missing(wanted.AllowedModels, old.AllowedModels)) > 0) ||
		old.AllowedIPs != nil && (wanted.AllowedIPs == nil || slices.ContainsFunc(wanted.AllowedIPs, func(n string) bool {
			return !within(n, old.AllowedIPs)
		})) ||
		raised(old.RPMLimit, wanted.RPMLimit) || raised(old.TPMLimit, wanted.TPMLimit) ||
		old.ExpiresAt != nil && (wanted.ExpiresAt == nil || wanted.ExpiresAt.After(*old.ExpiresAt))
}

func raised(old, wanted *int64) bool { return old != nil && (wanted == nil || *wanted > *old) }

// missing returns the values that old lacks.
func missing(values, old []string) (more []string) {
	for _, v := range values {
		if !slices.Contains(old, v) {
			more = append(more, v)
		}
	}
	return more
}

// within reports whether one of the old networks contains a network.
func within(network string, old []string) bool {
	n, err := netip.ParsePrefix(network)
	return err == nil && slices.ContainsFunc(old, func(text string) bool {
		o, err := netip.ParsePrefix(text)
		return err == nil && o.Bits() <= n.Bits() && o.Contains(n.Addr())
	})
}

// settings returns what a customer can change about a key, by the names of the API.
func settings(v View) map[string]any {
	return map[string]any{
		"name": v.Name, "scopes": v.Scopes, "allowed_models": v.AllowedModels, "allowed_ips": v.AllowedIPs,
		"rpm_limit": v.RPMLimit, "tpm_limit": v.TPMLimit, "expires_at": v.ExpiresAt,
	}
}

func withPrefix(fields map[string]any, prefix string) map[string]any {
	fields["key_prefix"] = prefix
	return fields
}

// difference returns the fields that are not equal. The order of a list says nothing.
func difference(old, wanted map[string]any) (before, after map[string]any) {
	before, after = map[string]any{}, map[string]any{}
	for name, value := range wanted {
		if !same(old[name], value) {
			before[name], after[name] = old[name], value
		}
	}
	return before, after
}

func same(a, b any) bool {
	switch a := a.(type) {
	case []string:
		b := b.([]string)
		return (a == nil) == (b == nil) && slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
	case *time.Time:
		b := b.(*time.Time)
		return a == b || a != nil && b != nil && a.Equal(*b)
	}
	return reflect.DeepEqual(a, b)
}
