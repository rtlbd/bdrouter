//go:build integration

package admin

import (
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// The whole answer, for every role. The process has no way to the gateway: it shows what the worker stored.
func TestTheHealthOfTheGateway(t *testing.T) {
	s := setup(t)
	const path = "/gateway/health"
	owner := s.person(staff.Owner)
	compare := func(b *browser, want string) {
		t.Helper()
		if got := b.do("GET", path, nil); got.status != 200 || strings.TrimSpace(got.body) != want {
			t.Errorf("got  %d %s\nwant %s", got.status, got.body, want)
		}
	}
	// What nobody has checked is null, never good.
	compare(owner, `{"gateway":{"instance":"default","pinned_version":"v0.0.0","live":null,"reason":null,"checked_at":null},`+
		`"profiles":[{"name":"managed-default","canary_status":null,"canary_error":null,"canary_checked_at":null}],`+
		`"drift":{"checked_at":null,"active_routes":0,"failed":[],"configuration":{"status":null,"differences":[],"checked_at":null}},`+
		`"evidence":{"dropped_logs":null,"checked_at":null},`+
		`"drain":{"on":false,"since":null,"open_requests":0,"quiet":false}}`)

	m := catalogtest.Servable(t, s.owner, "a/b", catalog.Capabilities{})
	s.exec("SET timezone = 'UTC'")
	s.exec("UPDATE model_routes SET last_probe_at = '2026-01-02T03:04:05Z', last_probe_status = 'failed', last_probe_error = 'route_refused'")
	s.exec(`INSERT INTO gateway_observations (gateway_instance, part, subject, status, reason, detail, checked_at) VALUES
	        ('default', 'liveness', '', 'ok', NULL, '{}', '2026-01-02T03:04:01Z'),
	        ('default', 'canary', 'managed-default', 'failed', 'key_refused', '{}', '2026-01-02T03:04:02Z'),
	        ('default', 'configuration', '', 'failed', NULL, '{"differences": ["pricing_url"]}', '2026-01-02T03:04:03Z'),
	        ('default', 'evidence', '', 'ok', NULL, '{"dropped_logs": 3}', '2026-01-02T03:04:04Z'),
	        ('another', 'liveness', '', 'failed', 'unreachable', '{}', '2026-01-02T03:04:04Z')`)
	want := `{"gateway":{"instance":"default","pinned_version":"v0.0.0","live":true,"reason":null,"checked_at":"2026-01-02T03:04:01Z"},` +
		`"profiles":[{"name":"managed-default","canary_status":"failed","canary_error":"key_refused","canary_checked_at":"2026-01-02T03:04:02Z"}],` +
		`"drift":{"checked_at":"2026-01-02T03:04:05Z","active_routes":1,"failed":[{"route_id":"` + m.RouteID.String() +
		`","model":"a/b","error":"route_refused","checked_at":"2026-01-02T03:04:05Z"}],` +
		`"configuration":{"status":"failed","differences":["pricing_url"],"checked_at":"2026-01-02T03:04:03Z"}},` +
		`"evidence":{"dropped_logs":3,"checked_at":"2026-01-02T03:04:04Z"},` +
		`"drain":{"on":false,"since":null,"open_requests":0,"quiet":false}}`
	for _, role := range []staff.Role{staff.Finance, staff.Support, staff.Catalog, staff.Readonly} {
		compare(s.person(role), want)
	}

	s.exec("UPDATE system_settings SET value = 'true', updated_at = now() - interval '1 minute' WHERE key = 'inference_drain'")
	if got := owner.do("GET", path, nil); !strings.Contains(got.body, `"drain":{"on":true,"since":"`) || !strings.Contains(got.body, `"open_requests":0,"quiet":true}`) {
		t.Errorf("got %s", got.body)
	}
	if n := s.one("SELECT count(*) FROM audit_logs WHERE action LIKE 'gateway%'"); n != "0" {
		t.Errorf("%s audit rows for reads", n)
	}
}
