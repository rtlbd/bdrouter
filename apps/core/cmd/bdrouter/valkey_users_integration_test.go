//go:build integration

package main

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
)

// valkeyRules reads the users of the development environment. A rule in parentheses is one rule.
func valkeyRules(t *testing.T) map[string][]string {
	t.Helper()
	data, err := os.ReadFile("../../../../deploy/compose/valkey/users.acl")
	if err != nil {
		t.Fatal(err)
	}
	users := map[string][]string{}
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		words := regexp.MustCompile(`\([^)]*\)|\S+`).FindAllString(line, -1)
		if words[0] != "user" || len(words) < 3 || users[words[1]] != nil {
			t.Fatalf("not a new user: %s", line)
		}
		users[words[1]] = words[2:]
	}
	return users
}

const valkeyTestPassword = "dev-only-valkey-test"

// makeValkeyUser gives the test server a user with these rules under a name of its own, because
// tests share the server.
func makeValkeyUser(t *testing.T, server valkey.Client, name string, rules []string) (user string) {
	t.Helper()
	user = name + "-" + ids.New().String()
	arguments := []string{"SETUSER", user, "reset"}
	for _, rule := range rules {
		if regexp.MustCompile(`^#<[a-z]+>$`).MatchString(rule) {
			rule = ">" + valkeyTestPassword
		}
		arguments = append(arguments, rule)
	}
	if err := server.Do(t.Context(), server.B().Arbitrary("ACL").Args(arguments...).Build()).Error(); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	t.Cleanup(func() { // the context of the test has ended by then
		if err := server.Do(context.Background(), server.B().Arbitrary("ACL").Args("DELUSER", user).Build()).Error(); err != nil {
			t.Errorf("remove the user: %v", err)
		}
	})
	return user
}

// valkeyURLOf returns the address of the test server for that user.
func valkeyURLOf(t *testing.T, user string) config.Secret {
	t.Helper()
	address, err := url.Parse(valkeytest.URL(t).Reveal())
	if err != nil {
		t.Fatal(err)
	}
	address.User = url.UserPassword(user, valkeyTestPassword)
	return config.NewSecret(address.String())
}

func TestTheValkeyUsersHaveTheLeastRights(t *testing.T) {
	users := valkeyRules(t)
	want := map[string]struct{ may, mayNot []string }{
		"core-edge": {
			may: []string{
				"GET bdr:auth:p", "SET bdr:auth:p x PX 1000",
				"EVAL x 1 bdr:rpm:key:k", "EVALSHA x 2 bdr:tpm:key:k bdr:tpm:org:o", "EVAL x 3 bdr:rpm:key:k bdr:rpm:org:o bdr:lease:org:o",
				"GET bdr:rpm:org:o", "SET bdr:rpm:org:o 1 PX 1000", "INCRBY bdr:tpm:org:o 1", "PTTL bdr:tpm:org:o",
				"ZADD bdr:lease:org:o 1 l", "ZCARD bdr:lease:org:o", "ZREM bdr:lease:org:o l", "ZREMRANGEBYSCORE bdr:lease:org:o 0 1",
				"PEXPIRE bdr:lease:org:o 1", "TIME",
			},
			mayNot: []string{
				// Not even by a mistake in a script: an entry is written whole and sealed.
				"DEL bdr:auth:p", "EVAL x 1 bdr:auth:p", "INCRBY bdr:auth:p 1", "PEXPIRE bdr:auth:p 1", "DEL bdr:rpm:key:k",
				"GET bdr:throttle:customer:login:subject:h", "EVAL x 1 bdr:throttle:staff:login:subject:h", "EVAL x 2 bdr:rpm:key:k bdr:auth:p",
			},
		},
		"core-api": {
			may: []string{
				"DEL bdr:auth:p", "EVAL x 1 bdr:throttle:customer:login:subject:h", "EVALSHA x 2 bdr:throttle:customer:login:subject:h bdr:throttle:customer:login:network:h",
				"HMGET bdr:throttle:customer:login:subject:h count next", "HSET bdr:throttle:customer:login:subject:h count 1",
				"PEXPIRE bdr:throttle:customer:login:subject:h 1", "DEL bdr:throttle:customer:login:subject:h", "TIME",
			},
			mayNot: []string{
				// Whoever takes over this process cannot plant an entry, read one or lift a limit of the edge.
				"GET bdr:auth:p", "SET bdr:auth:p x", "EVAL x 1 bdr:auth:p", "PEXPIRE bdr:auth:p 1", "HSET bdr:auth:p a b",
				"DEL bdr:rpm:key:k", "DEL bdr:lease:org:o", "EVAL x 1 bdr:rpm:key:k",
				"DEL bdr:throttle:staff:login:subject:h", "EVAL x 1 bdr:throttle:staff:login:subject:h",
			},
		},
		"core-admin": {
			may: []string{
				"EVAL x 1 bdr:throttle:staff:login:subject:h", "HMGET bdr:throttle:staff:login:subject:h count next",
				"HSET bdr:throttle:staff:login:subject:h count 1", "PEXPIRE bdr:throttle:staff:login:subject:h 1", "DEL bdr:throttle:staff:login:subject:h", "TIME",
			},
			mayNot: []string{
				"DEL bdr:auth:p", "GET bdr:auth:p", "SET bdr:auth:p x", "DEL bdr:rpm:key:k", "DEL bdr:lease:org:o",
				"DEL bdr:throttle:customer:login:subject:h", "EVAL x 1 bdr:throttle:customer:login:subject:h",
			},
		},
		"core-serve": {
			may: []string{
				"GET bdr:auth:p", "SET bdr:auth:p x PX 1000", "DEL bdr:auth:p", "EVAL x 3 bdr:rpm:key:k bdr:rpm:org:o bdr:lease:org:o",
				"EVAL x 1 bdr:throttle:staff:login:subject:h", "EVAL x 1 bdr:throttle:customer:login:subject:h", "TIME",
			},
			mayNot: []string{"DEL bdr:rpm:key:k", "EVAL x 1 bdr:auth:p"},
		},
		"monitor": {
			may:    []string{"PING", "INFO memory"},
			mayNot: []string{"TIME", "GET bdr:auth:p", "EVAL x 0"},
		},
	}
	if got := slices.Sorted(maps.Keys(users)); !slices.Equal(got, []string{"core-admin", "core-api", "core-edge", "core-serve", "default", "monitor"}) {
		t.Errorf("the users are %q", got)
	}
	if rules := users["default"]; len(rules) == 0 || rules[0] != "off" || !slices.Contains(rules, "-@all") {
		t.Errorf("the default user has the rules %q", rules)
	}

	server := valkeytest.Open(t)
	allowed := func(user, command string) bool {
		answer, err := server.Do(t.Context(), server.B().Arbitrary("ACL").Args(append([]string{"DRYRUN", user}, strings.Fields(command)...)...).Build()).ToString()
		if err != nil {
			t.Fatalf("%s: %v", command, err)
		}
		if answer != "OK" && !strings.Contains(answer, "has no permissions") {
			t.Fatalf("%s: %s", command, answer) // the command is not tested when it is malformed
		}
		return answer == "OK"
	}
	// What no process needs. The last ones would reach every key or every client.
	never := []string{
		"KEYS *", "SCAN 0", "FLUSHALL", "FLUSHDB", "CONFIG GET *", "CONFIG SET maxmemory 0", "ACL LIST", "ACL SETUSER x on", "DEBUG SLEEP 1",
		"SHUTDOWN", "SAVE", "REPLICAOF h 1", "MONITOR", "CLIENT LIST", "CLIENT KILL TYPE normal", "SCRIPT FLUSH", "SCRIPT LOAD x", "FUNCTION LIST",
		"PUBLISH c m", "SUBSCRIBE c", "MODULE LIST", "RENAME bdr:rpm:key:k bdr:auth:p", "COPY bdr:auth:p bdr:auth:q", "PERSIST bdr:auth:p",
		"GET other", "SET other x", "DEL other", "EVAL x 1 other",
	}
	for name, commands := range want {
		rules := users[name]
		for _, rule := range rules {
			if regexp.MustCompile(`\+@|\+all|allcommands|~\*|allkeys|&\*|allchannels|nopass`).MatchString(rule) {
				t.Errorf("%s has the rule %s", name, rule)
			}
		}
		if len(rules) < 2 || rules[0] != "on" || !strings.HasPrefix(rules[1], "#<") {
			t.Errorf("%s has no password: %q", name, rules)
		}
		user := makeValkeyUser(t, server, name, rules)
		for _, command := range commands.may {
			if !allowed(user, command) {
				t.Errorf("%s may not %s", name, command)
			}
		}
		for _, command := range append(commands.mayNot, never...) {
			if allowed(user, command) {
				t.Errorf("%s may %s", name, command)
			}
		}
	}
}

// The rights are checked inside a script too, so a script cannot reach what its process may not.
func TestAScriptHasTheRightsOfItsUser(t *testing.T) {
	server := valkeytest.Open(t)
	user := makeValkeyUser(t, server, "core-api", valkeyRules(t)["core-api"])
	client, err := valkey.Open(valkeyURLOf(t, user), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	own, entry := "bdr:throttle:customer:login:subject:"+ids.New().String(), "bdr:auth:"+ids.New().String()
	plant := valkey.NewScript(`redis.call('HSET', KEYS[1], 'count', 1) redis.call('PEXPIRE', KEYS[1], 1000) return redis.call('SET', ARGV[1], 'x')`)
	if err := plant.Exec(t.Context(), client, []string{own}, []string{entry}).Error(); err == nil || !strings.Contains(err.Error(), "ACL failure in script") {
		t.Errorf("got %v", err)
	}
	if err := server.Do(t.Context(), server.B().Get().Key(entry).Build()).Error(); !valkey.IsMissing(err) {
		t.Errorf("the entry: %v", err)
	}
}

// valkeyAlerts counts what the parts of Core report when Valkey fails or refuses them.
func valkeyAlerts(t *testing.T, registry *prometheus.Registry) (alerts float64) {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if strings.HasSuffix(family.GetName(), "_alerts_total") {
			for _, metric := range family.GetMetric() {
				alerts += metric.GetCounter().GetValue()
			}
		}
	}
	return alerts
}

// The rights are also enough: what each process does with Valkey works with its user and raises
// no alert. With a user that may do nothing the same work does, so the test sees a refusal.
func TestEachProcessWorksWithItsValkeyUser(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	hasher := crypto.NewHasher(config.NewSecret("dev-only-throttle-key"), crypto.ForThrottles)
	throttle := func(surface string) func(*testing.T, valkey.Client, *prometheus.Registry) {
		return func(t *testing.T, client valkey.Client, registry *prometheus.Registry) {
			th := ratelimit.NewThrottle(client, hasher, surface, log, registry)
			subject := ids.New().String()
			for _, attempt := range []ratelimit.Attempt{ratelimit.Login, ratelimit.SecondFactor, ratelimit.Registration, ratelimit.EmailRequest, ratelimit.EmailToken} {
				if _, err := th.Take(t.Context(), attempt, subject, netip.MustParseAddr("2001:db8::1")); err != nil {
					t.Error(err)
				}
			}
			th.Succeeded(t.Context(), ratelimit.Login, subject)
			th.Passed(t.Context(), ratelimit.Login, subject, netip.MustParseAddr("2001:db8::1"))
		}
	}
	limits := func(t *testing.T, client valkey.Client, registry *prometheus.Registry) {
		limiter := ratelimit.NewLimiter(client, config.Limits{OrgRequestsPerMinute: 1, OrgTokensPerMinute: 10, OrgConcurrentRequests: 1}, log, registry)
		caller := ratelimit.Caller{KeyID: ids.New(), OrgID: ids.New()}
		lease, decision := limiter.Admit(t.Context(), caller)
		if lease == nil || decision.Refused != "" {
			t.Fatalf("got %v, %+v", lease, decision)
		}
		if decision := limiter.Tokens(t.Context(), caller, 5); decision.Refused != "" {
			t.Errorf("tokens: %+v", decision)
		}
		lease.Release()
		if _, decision := limiter.Admit(t.Context(), caller); decision.Refused != ratelimit.ByRequests {
			t.Errorf("the second request: %+v", decision)
		}
	}
	forget := func(t *testing.T, client valkey.Client, registry *prometheus.Registry) {
		apikeys.NewInvalidator(client, log, registry).Forget(t.Context(), "prefix")
	}
	server, users := valkeytest.Open(t), valkeyRules(t)
	for _, test := range []struct {
		user, part string
		work       func(*testing.T, valkey.Client, *prometheus.Registry)
	}{
		{"core-edge", "limits", limits}, {"core-serve", "limits", limits},
		{"core-api", "throttle", throttle("customer")}, {"core-serve", "throttle of customers", throttle("customer")},
		{"core-admin", "throttle", throttle("staff")}, {"core-serve", "throttle of staff", throttle("staff")},
		{"core-api", "invalidation", forget}, {"core-serve", "invalidation", forget},
	} {
		t.Run(test.user+" "+test.part, func(t *testing.T) {
			for _, name := range []string{test.user, "monitor"} {
				client, err := valkey.Open(valkeyURLOf(t, makeValkeyUser(t, server, name, users[name])), "test")
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				registry := prometheus.NewRegistry()
				test.work(t, client, registry)
				if alerts := valkeyAlerts(t, registry); (alerts > 0) != (name == "monitor") {
					t.Errorf("%s: %v alerts", name, alerts)
				}
			}
		})
	}
}

// The authentication cache belongs to the edge alone: the first request writes the entry of a key,
// and the second one reads it.
func TestTheEdgeCachesKeysWithItsValkeyUser(t *testing.T) {
	server, users := valkeytest.Open(t), valkeyRules(t)
	recorded := recordedAnswers(t)["chat"]
	c := newCore(t, func(w http.ResponseWriter, _ *http.Request) { recorded.write(w) }, func(env map[string]string) {
		env["VALKEY_URL"] = valkeyURLOf(t, makeValkeyUser(t, server, "core-edge", users["core-edge"])).Reveal()
	})
	for range 2 {
		if status, _, body := c.chat(); status != 200 {
			t.Fatalf("got %d %s", status, body)
		}
	}
	_, metrics := get(t, c.env["INTERNAL_LISTEN_ADDR"], "/metrics")
	for _, want := range []string{
		`bdrouter_apikeys_cache_total{result="miss"} 1`, `bdrouter_apikeys_cache_total{result="hit"} 1`, "bdrouter_ratelimit_degraded 0",
	} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("the metrics do not have %s", want)
		}
	}
	for _, alert := range regexp.MustCompile(`(?m)^bdrouter_(apikeys|ratelimit|security)_alerts_total\{.*$`).FindAllString(metrics, -1) {
		t.Errorf("an alert: %s", alert)
	}
}
