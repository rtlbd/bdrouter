//go:build integration

package identity

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

func change[T any](t *testing.T, body string) T {
	t.Helper()
	var c T
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAUserSeesOnlyTheirOrganization(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u, other := e.user(true), e.user(true)
	org, foreign := e.org(u.ID), e.org(other.ID)
	if err := e.Member(ctx, u.ID, org); err != nil {
		t.Error(err)
	}
	for name, id := range map[string]uuid.UUID{"of another user": foreign, "unknown": ids.New(), "none": uuid.Nil} {
		if err := e.Member(ctx, u.ID, id); err != problem.NotFound { //nolint:errorlint // the very same answer
			t.Errorf("%s: %v", name, err)
		}
	}

	e.exec("INSERT INTO org_limits (org_id, rpm_limit) VALUES ($1, 7)", org)
	_, session := e.login(u)
	me, err := e.Me(ctx, session)
	if err != nil || me.User.ID != u.ID || len(me.Organizations) != 1 || me.Organizations[0].ID != org || me.Organizations[0].Role != "owner" {
		t.Errorf("me: %+v, %v", me, err)
	}
	list, err := e.ListOrganizations(ctx, session, webapi.Page{Limit: 1, Before: uuid.Max})
	if err != nil || len(list.Data) != 1 || list.Data[0].ID != org || list.NextCursor != nil {
		t.Errorf("list: %+v, %v", list, err)
	}
	if l := list.Data[0].Limits; l.RPMLimit == nil || *l.RPMLimit != 7 || l.TPMLimit != nil || l.MaxConcurrentRequests != nil {
		t.Errorf("limits: %+v", l)
	}
	if list, err = e.ListOrganizations(ctx, session, webapi.Page{Limit: 1, Before: org}); err != nil || len(list.Data) != 0 {
		t.Errorf("next page: %+v, %v", list, err)
	}
	if o, err := e.Organization(ctx, foreign); err != nil || o.Limits != (Limits{}) || o.Status != "active" {
		t.Errorf("an organization without limits: %+v, %v", o, err)
	}
}

func TestUpdateOrganization(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u, other := e.user(true), e.user(true)
	org := e.org(u.ID)
	session := Session{User: u}
	untouched := one[string](e, "SELECT o::text FROM organizations o WHERE id = $1", e.org(other.ID))
	for _, c := range []struct{ body, want, audit string }{
		{`{}`, "A||", ""},
		{`{"name": " B ", "country": "BD", "billing_email": "a@example.invalid"}`, "B|BD|a@example.invalid",
			`organization.updated {"name": "A", "country": null, "billing_email": null} {"name": "B", "country": "BD", "billing_email": "(an address)"}`},
		{`{"name": "B", "country": "BD", "billing_email": "a@example.invalid"}`, "B|BD|a@example.invalid", ""},
		{`{"billing_email": "b@example.invalid"}`, "B|BD|b@example.invalid",
			`organization.updated {"billing_email": "(an address)"} {"billing_email": "(an address)"}`},
		{`{"country": null, "billing_email": null}`, "B||",
			`organization.updated {"country": "BD", "billing_email": "(an address)"} {"country": null, "billing_email": null}`},
	} {
		before := e.audited(org)
		o, err := e.UpdateOrganization(ctx, client(), session, org, change[OrganizationChange](t, c.body))
		if err != nil {
			t.Fatalf("%s: %v", c.body, err)
		}
		text := func(s *string) string {
			if s == nil {
				return ""
			}
			return *s
		}
		if got := o.Name + "|" + text(o.Country) + "|" + text(o.BillingEmail); got != c.want {
			t.Errorf("%s: got %s", c.body, got)
		}
		if stored, err := e.Organization(ctx, org); err != nil || !stored.UpdatedAt.Equal(o.UpdatedAt) || stored.Name != o.Name {
			t.Errorf("%s: stored %+v, %v", c.body, stored, err)
		}
		want := before
		if c.audit != "" && before != "" {
			want += "\n"
		}
		if got := e.audited(org); got != want+c.audit {
			t.Errorf("%s: audit log\n%s\nwant\n%s", c.body, got, want+c.audit)
		}
	}
	if now := one[string](e, "SELECT o::text FROM organizations o WHERE id = $1", e.org(other.ID)); now != untouched {
		t.Errorf("another organization changed: %s", now)
	}
	if actor := one[uuid.UUID](e, "SELECT DISTINCT actor_id FROM audit_logs WHERE org_id = $1", org); actor != u.ID {
		t.Errorf("actor %s", actor)
	}
	if _, err := e.UpdateOrganization(ctx, client(), session, ids.New(), OrganizationChange{}); !errors.Is(err, problem.NotFound) {
		t.Errorf("an unknown organization: %v", err)
	}
}

func TestNotificationSettings(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	org, session := e.org(u.ID), Session{User: u}
	if got, err := e.NotificationSettings(ctx, org); err != nil || !got.LowBalanceEnabled || got.BillingEmails == nil || len(got.BillingEmails) != 0 {
		t.Errorf("defaults: %+v, %v", got, err)
	}
	for _, c := range []struct {
		body    string
		enabled bool
		emails  []string
	}{
		{`{}`, true, []string{}},
		{`{"billing_emails": ["a@example.invalid", " b@example.invalid"]}`, true, []string{"a@example.invalid", "b@example.invalid"}},
		{`{"low_balance_enabled": false}`, false, []string{"a@example.invalid", "b@example.invalid"}},
		{`{"low_balance_enabled": false}`, false, []string{"a@example.invalid", "b@example.invalid"}},
		{`{"low_balance_enabled": true, "billing_emails": []}`, true, []string{}},
	} {
		got, err := e.UpdateNotificationSettings(ctx, client(), session, org, change[NotificationChange](t, c.body))
		if err != nil || got.LowBalanceEnabled != c.enabled || !slices.Equal(got.BillingEmails, c.emails) {
			t.Errorf("%s: %+v, %v", c.body, got, err)
		}
		if stored, err := e.NotificationSettings(ctx, org); err != nil || stored.LowBalanceEnabled != c.enabled || !slices.Equal(stored.BillingEmails, c.emails) {
			t.Errorf("%s: stored %+v, %v", c.body, stored, err)
		}
	}
	const name = "organization.notification_settings_updated "
	if got := e.audited(org); got != name+`{"billing_emails": 0} {"billing_emails": 2}`+"\n"+
		name+`{"low_balance_enabled": true} {"low_balance_enabled": false}`+"\n"+
		name+`{"billing_emails": 2, "low_balance_enabled": false} {"billing_emails": 0, "low_balance_enabled": true}` {
		t.Errorf("audit log\n%s", got)
	}
}
