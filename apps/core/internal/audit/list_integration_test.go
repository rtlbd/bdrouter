//go:build integration

package audit_test

import (
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestList(t *testing.T) {
	roles := migrationstest.New(t)
	pool, err := database.OpenPool(t.Context(), roles.Staff)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	app := migrationstest.Connect(t, roles.App)
	list := func(f audit.Filter, p webapi.Page) webapi.List[audit.Row] {
		t.Helper()
		if p.Limit == 0 {
			p = webapi.Page{Limit: 50, Before: uuid.Max}
		}
		found, err := audit.List(t.Context(), pool, f, p)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if raw, err := json.Marshal(list(audit.Filter{}, webapi.Page{})); err != nil || string(raw) != `{"data":[],"next_cursor":null}` {
		t.Errorf("an empty log: %s, %v", raw, err)
	}

	user, staff, org, key := ids.New(), ids.New(), ids.New(), ids.New().String()
	for _, e := range []audit.Entry{
		{Actor: audit.User(user), OrgID: &org, Action: audit.KeyCreated, TargetType: "api_key", TargetID: key,
			Client: webapi.Client{IP: netip.MustParseAddr("2001:db8::1"), UserAgent: "a browser"}, After: map[string]any{"name": "one"}},
		{Actor: audit.Staff(staff), OrgID: &org, Action: audit.OrgViewed, TargetType: "organization", TargetID: org.String()},
		{Actor: audit.System, Action: audit.ApprovalExpired, TargetType: "approval_request"},
		{Actor: audit.User(user), Action: audit.UserPasswordChanged, TargetType: "user", TargetID: user.String()},
	} {
		begin := pool.Begin
		if e.Client.IP.IsValid() || e.Action == audit.UserPasswordChanged { // the ones of a customer
			begin = app.Begin
		}
		tx, err := begin(t.Context())
		if err == nil {
			err = errors.Join(audit.Write(t.Context(), tx, e), tx.Commit(t.Context()))
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	all := list(audit.Filter{}, webapi.Page{}).Data
	if len(all) != 4 {
		t.Fatalf("%d rows", len(all))
	}
	first := all[3] // newest first
	if first.PrevHash != strings.Repeat("0", 64) || first.RowHash != all[2].PrevHash || len(first.RowHash) != 64 ||
		time.Since(first.CreatedAt) > time.Minute || first.CreatedAt.Location() != time.UTC {
		t.Errorf("hashes or time of %+v", first)
	}
	raw, err := json.Marshal(first)
	want := `{"id":"` + first.ID.String() + `","seq":1,"actor_type":"user","actor_id":"` + user.String() + `","org_id":"` + org.String() +
		`","action":"api_key.created","target_type":"api_key","target_id":"` + key + `","ip":"2001:db8::1","user_agent":"a browser",` +
		`"before":null,"after":{"name":"one"},`
	if err != nil || !strings.HasPrefix(string(raw), want) {
		t.Errorf("got  %s\nwant %s", raw, want)
	}
	if raw, err := json.Marshal(all[1]); err != nil ||
		!strings.Contains(string(raw), `"actor_id":null,"org_id":null,"action":"approval_request.expired","target_type":"approval_request","target_id":null,"ip":null,"user_agent":null,"before":null,"after":null`) {
		t.Errorf("the row of a job: %s, %v", raw, err)
	}

	stranger := ids.New()
	for name, c := range map[string]struct {
		filter audit.Filter
		want   []int64
	}{
		"nothing set":       {audit.Filter{}, []int64{4, 3, 2, 1}},
		"actor type":        {audit.Filter{ActorType: "user"}, []int64{4, 1}},
		"actor":             {audit.Filter{ActorID: &staff}, []int64{2}},
		"organization":      {audit.Filter{OrgID: &org}, []int64{2, 1}},
		"a foreign one":     {audit.Filter{OrgID: &stranger}, nil},
		"action":            {audit.Filter{Action: "api_key.created"}, []int64{1}},
		"a part of a name":  {audit.Filter{Action: "api_key"}, nil},
		"target type":       {audit.Filter{TargetType: "user"}, []int64{4}},
		"target":            {audit.Filter{TargetID: key}, []int64{1}},
		"from, included":    {audit.Filter{From: &all[1].CreatedAt}, []int64{4, 3}},
		"to, not included":  {audit.Filter{To: &all[1].CreatedAt}, []int64{2, 1}},
		"several at a time": {audit.Filter{ActorID: &user, OrgID: &org, From: &first.CreatedAt}, []int64{1}},
		"SQL as a value":    {audit.Filter{TargetID: "' OR true --"}, nil},
	} {
		var got []int64
		for _, r := range list(c.filter, webapi.Page{}).Data {
			got = append(got, r.Seq)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}

	one := list(audit.Filter{}, webapi.Page{Limit: 3, Before: uuid.Max})
	two := list(audit.Filter{}, webapi.Page{Limit: 3, Before: one.Data[2].ID})
	if len(one.Data) != 3 || one.NextCursor == nil || len(two.Data) != 1 || two.Data[0].Seq != 1 || two.NextCursor != nil {
		t.Errorf("pages %+v and %+v", one, two)
	}
}
