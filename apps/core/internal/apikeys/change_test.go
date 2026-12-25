package apikeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

func change(t *testing.T, body string) (c Change) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func list(n int, format string) string {
	entries := make([]string, n)
	for i := range entries {
		entries[i] = fmt.Sprintf(format, i)
	}
	text, _ := json.Marshal(entries)
	return string(text)
}

func TestWhatAChangeMaySay(t *testing.T) {
	now := time.Now()
	soon, _ := json.Marshal(now.Add(time.Minute))
	past, _ := json.Marshal(now.Add(-time.Second))
	for body, field := range map[string]string{ // the field that is wrong, or "" for none
		`{}`:                    "",
		`{"name": "a"}`:         "",
		`{"name": ""}`:          "name",
		`{"name": null}`:        "name",
		`{"name": "a\nBcc: b"}`: "name",
		`{"name": "` + strings.Repeat("ব", 100) + `"}`:                            "",
		`{"name": "` + strings.Repeat("ব", 101) + `"}`:                            "name",
		`{"scopes": ["inference"]}`:                                               "",
		`{"scopes": ["models.read", "inference"]}`:                                "",
		`{"scopes": null}`:                                                        "scopes",
		`{"scopes": []}`:                                                          "scopes",
		`{"scopes": ["admin"]}`:                                                   "scopes",
		`{"scopes": ["inference", "inference"]}`:                                  "scopes",
		`{"allowed_models": null}`:                                                "",
		`{"allowed_models": []}`:                                                  "allowed_models",
		`{"allowed_models": ["a", "a"]}`:                                          "allowed_models",
		`{"allowed_models": [""]}`:                                                "allowed_models",
		`{"allowed_models": ["a\u0000"]}`:                                         "allowed_models",
		`{"allowed_models": ` + list(100, "m%d") + `}`:                            "",
		`{"allowed_models": ` + list(101, "m%d") + `}`:                            "allowed_models",
		`{"allowed_ips": null}`:                                                   "",
		`{"allowed_ips": []}`:                                                     "allowed_ips",
		`{"allowed_ips": ["192.0.2.1"]}`:                                          "allowed_ips",
		`{"allowed_ips": ["192.0.2.1/24"]}`:                                       "allowed_ips",
		`{"allowed_ips": ["::ffff:192.0.2.0/120"]}`:                               "allowed_ips",
		`{"allowed_ips": ["fe80::%eth0/64"]}`:                                     "allowed_ips",
		`{"allowed_ips": ["192.0.2.0/24", "x"]}`:                                  "allowed_ips",
		`{"allowed_ips": ["192.0.2.1/32", "0.0.0.0/0", "::/0", "2001:db8::/32"]}`: "",
		`{"allowed_ips": ["2001:db8::/32", "2001:DB8:0::/32"]}`:                   "allowed_ips",
		`{"allowed_ips": ` + list(100, "192.0.2.%d/32") + `}`:                     "",
		`{"allowed_ips": ` + list(101, "192.0.2.%d/32") + `}`:                     "allowed_ips",
		`{"rpm_limit": null, "tpm_limit": 1}`:                                     "",
		`{"rpm_limit": 0}`:                                                        "rpm_limit",
		`{"tpm_limit": -1}`:                                                       "tpm_limit",
		`{"rpm_limit": 2147483647}`:                                               "",
		`{"rpm_limit": 2147483648}`:                                               "rpm_limit",
		`{"expires_at": null}`:                                                    "",
		`{"expires_at": ` + string(soon) + `}`:                                    "",
		`{"expires_at": ` + string(past) + `}`:                                    "expires_at",
	} {
		_, err := change(t, body).apply(View{}, now)
		if field == "" {
			if err != nil {
				t.Errorf("%.80s: %v", body, err)
			}
			continue
		}
		var refusal *problem.Error
		if !errors.As(err, &refusal) || refusal.Status != 422 || len(refusal.Details.Errors) != 1 || refusal.Details.Errors[0].Field != field {
			t.Errorf("%.80s: %+v", body, refusal)
		}
	}
	// All of them at once.
	var refusal *problem.Error
	_, err := change(t, `{"name": "", "scopes": [], "allowed_models": [], "allowed_ips": [], "rpm_limit": 0, "tpm_limit": 0, "expires_at": "2000-01-01T00:00:00Z"}`).
		apply(View{}, now)
	if !errors.As(err, &refusal) || len(refusal.Details.Errors) != 7 {
		t.Errorf("seven mistakes: %+v", refusal)
	}
}

func TestAFieldThatIsLeftOutKeepsItsValue(t *testing.T) {
	at := time.Now().Add(time.Hour)
	old := View{Name: "n", Scopes: []string{ScopeInference}, AllowedModels: []string{"a"}, AllowedIPs: []string{"192.0.2.0/24"},
		RPMLimit: ptr[int64](1), TPMLimit: ptr[int64](2), ExpiresAt: &at}
	if got, err := change(t, `{}`).apply(old, time.Now()); err != nil || !reflect.DeepEqual(got, old) {
		t.Errorf("got %+v, %v", got, err)
	}
	got, err := change(t, `{"allowed_models": null, "allowed_ips": null, "rpm_limit": null, "tpm_limit": null, "expires_at": null}`).apply(old, time.Now())
	if want := (View{Name: "n", Scopes: old.Scopes}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestWhatWidensAKey(t *testing.T) {
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	limited := View{Name: "n", Scopes: []string{ScopeInference}, AllowedModels: []string{"a", "b"}, AllowedIPs: []string{"192.0.2.0/24", "2001:db8::/32"},
		RPMLimit: ptr[int64](10), TPMLimit: ptr[int64](10), ExpiresAt: &at}
	free := View{Name: "n", Scopes: []string{ScopeInference, ScopeModelsRead}}
	when := func(d time.Duration) string { return `{"expires_at": "` + at.Add(d).Format(time.RFC3339Nano) + `"}` }
	for _, c := range []struct {
		old         View
		body        string
		widens      bool
		changeCount int
	}{
		{limited, `{}`, false, 0},
		{limited, `{"name": "m"}`, false, 1},
		{limited, `{"scopes": ["models.read"]}`, true, 1}, // one more, although also one less
		{limited, `{"scopes": ["inference", "models.read"]}`, true, 1},
		{limited, `{"allowed_models": ["a"]}`, false, 1},
		{limited, `{"allowed_models": ["b", "a"]}`, false, 0},
		{limited, `{"allowed_models": ["a", "c"]}`, true, 1},
		{limited, `{"allowed_models": null}`, true, 1},
		{limited, `{"allowed_ips": ["192.0.2.0/25", "2001:db8:1::/48"]}`, false, 1},
		{limited, `{"allowed_ips": ["2001:db8::/32", "192.0.2.0/24"]}`, false, 0},
		{limited, `{"allowed_ips": ["192.0.2.0/23"]}`, true, 1},
		{limited, `{"allowed_ips": ["198.51.100.0/24"]}`, true, 1},
		{limited, `{"allowed_ips": ["0.0.0.0/0"]}`, true, 1},
		{limited, `{"allowed_ips": null}`, true, 1},
		{limited, `{"rpm_limit": 9, "tpm_limit": 9}`, false, 2},
		{limited, `{"rpm_limit": 10}`, false, 0},
		{limited, `{"rpm_limit": 11}`, true, 1},
		{limited, `{"tpm_limit": 11}`, true, 1},
		{limited, `{"rpm_limit": null}`, true, 1},
		{limited, `{"tpm_limit": null}`, true, 1},
		{limited, when(0), false, 0},
		{limited, when(-time.Minute), false, 1},
		{limited, when(time.Microsecond), true, 1},
		{limited, `{"expires_at": null}`, true, 1},
		{limited, `{"name": "m", "rpm_limit": 1, "expires_at": null}`, true, 3}, // the rest does not hide it
		{free, `{"scopes": ["inference"], "allowed_models": ["a"], "allowed_ips": ["0.0.0.0/0"], "rpm_limit": 2147483647, "tpm_limit": 1}`, false, 5},
		{free, when(time.Hour), false, 1},
	} {
		wanted, err := change(t, c.body).apply(c.old, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", c.body, err)
		}
		if got := widens(c.old, wanted); got != c.widens {
			t.Errorf("%s: widens %t", c.body, got)
		}
		before, after := difference(settings(c.old), settings(wanted))
		if len(before) != c.changeCount || len(after) != c.changeCount {
			t.Errorf("%s: changes %v into %v", c.body, before, after)
		}
	}
}

// A new field of a change that nobody compares would be a way around the password.
func TestEveryFieldOfAChangeIsASetting(t *testing.T) {
	var fields []string
	for _, f := range reflect.VisibleFields(reflect.TypeFor[Change]()) {
		fields = append(fields, f.Tag.Get("json"))
	}
	var known []string
	for name := range settings(View{}) {
		known = append(known, name)
	}
	slices.Sort(fields)
	slices.Sort(known)
	if !slices.Equal(fields, known) {
		t.Errorf("the fields are %v, the settings %v", fields, known)
	}
}

func TestANoticeNamesThePublicPartOnly(t *testing.T) {
	key := Generate()
	m := notice("dev-only@example.invalid", View{Name: "n", KeyPrefix: key.Prefix(), Last4: key.Last4()}, "was created")
	if m.To != "dev-only@example.invalid" || !strings.Contains(m.Text, key.Prefix()) || strings.Contains(m.Text, key.Reveal()) || strings.Contains(m.Subject, "\n") {
		t.Errorf("got %+v", m)
	}
}
