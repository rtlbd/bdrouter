package apikeys

import (
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

func ptr[T any](v T) *T { return &v }

func usable() entry {
	return entry{
		KeyID: ids.New(), OrgID: ids.New(), SecretHash: []byte("dev-only-hash"), PepperVersion: 1, Status: "active",
		Scopes: []string{ScopeInference}, OrgActive: true, WalletID: ptr(ids.New()), Currency: "BDT", WalletActive: true, HasBalance: true,
	}
}

func testGate(cacheKey string) *Gate {
	return NewGate(nil, nil, config.Keys{Version: 1, Current: pepper}, config.NewSecret(cacheKey), nil, prometheus.NewRegistry())
}

// The changes are in the order of the checks, so with all changes from one on, that one decides.
func TestTheFirstRefusalWins(t *testing.T) {
	now := time.Now()
	changes := []struct {
		name   string
		change func(*entry)
		want   error
	}{
		{"revoked", func(e *entry) { e.Status = "revoked" }, ErrInvalid},
		{"marked as expired", func(e *entry) { e.Status = "expired" }, ErrInvalid},
		{"expired", func(e *entry) { e.ExpiresAt = ptr(now) }, ErrInvalid},
		{"no scope", func(e *entry) { e.Scopes = []string{ScopeModelsRead} }, ErrNotPermitted},
		{"another address", func(e *entry) { e.AllowedIPs = []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")} }, ErrNotPermitted},
		{"no address at all", func(e *entry) { e.AllowedIPs = []netip.Prefix{} }, ErrNotPermitted},
		{"organization", func(e *entry) { e.OrgActive = false }, ErrSuspended},
		{"frozen wallet", func(e *entry) { e.WalletActive = false }, ErrWalletInactive},
		{"no wallet", func(e *entry) { e.WalletID = nil }, ErrWalletInactive},
		{"no balance", func(e *entry) { e.HasBalance = false }, ErrNoBalance},
	}
	ip := netip.MustParseAddr("192.0.2.1")
	for i, c := range changes {
		only, all := usable(), usable()
		c.change(&only)
		for _, later := range changes[i:] {
			later.change(&all)
		}
		if err := only.check(now, ScopeInference, ip); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
		if err := all.check(now, ScopeInference, ip); !errors.Is(err, c.want) {
			t.Errorf("%s and everything after it: %v", c.name, err)
		}
	}
	e := usable()
	e.ExpiresAt = ptr(now.Add(time.Microsecond))
	if err := e.check(now, ScopeInference, netip.Addr{}); err != nil {
		t.Errorf("a usable key: %v", err)
	}
}

func TestAllowedAddresses(t *testing.T) {
	e := usable()
	e.AllowedIPs = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8::/32")}
	for text, allowed := range map[string]bool{
		"192.0.2.255": true, "::ffff:192.0.2.7": true, "192.0.3.0": false, "2001:db8:ffff::1": true, "2001:db9::1": false, "::1": false,
	} {
		if err := e.check(time.Now(), ScopeInference, netip.MustParseAddr(text)); (err == nil) != allowed {
			t.Errorf("%s: %v", text, err)
		}
	}
	if err := e.check(time.Now(), ScopeInference, netip.Addr{}); !errors.Is(err, ErrNotPermitted) {
		t.Errorf("an unknown address: %v", err)
	}
}

func TestAnEntryMatchesOnlyWithItsPepper(t *testing.T) {
	key, old := Generate(), config.NewSecret("dev-only-old-pepper")
	rotating := config.Keys{Version: 2, Current: pepper, Previous: old}
	for name, c := range map[string]struct {
		e       entry
		peppers config.Keys
		want    bool
	}{
		"current":                    {entry{SecretHash: key.Hash(pepper), PepperVersion: 2}, rotating, true},
		"previous":                   {entry{SecretHash: key.Hash(old), PepperVersion: 1}, rotating, true},
		"previous hash as current":   {entry{SecretHash: key.Hash(old), PepperVersion: 2}, rotating, false},
		"current hash as previous":   {entry{SecretHash: key.Hash(pepper), PepperVersion: 1}, rotating, false},
		"two versions ago":           {entry{SecretHash: key.Hash(old), PepperVersion: 0}, rotating, false},
		"a later version":            {entry{SecretHash: key.Hash(pepper), PepperVersion: 3}, rotating, false},
		"after the rotation":         {entry{SecretHash: key.Hash(old), PepperVersion: 1}, config.Keys{Version: 2, Current: pepper}, false},
		"the empty previous pepper":  {entry{SecretHash: key.Hash(config.Secret{}), PepperVersion: 1}, config.Keys{Version: 2, Current: pepper}, false},
		"unknown prefix":             {entry{}, rotating, false},
		"unknown prefix, version 0":  {entry{}, config.Keys{Version: 1, Current: pepper, Previous: old}, false},
		"another secret":             {entry{SecretHash: Generate().Hash(pepper), PepperVersion: 2}, rotating, false},
		"a short hash in the entry":  {entry{SecretHash: key.Hash(pepper)[:4], PepperVersion: 2}, rotating, false},
		"the dummy hash in an entry": {entry{SecretHash: make([]byte, 32), PepperVersion: 2}, rotating, false},
	} {
		if got := c.e.matches(key, c.peppers); got != c.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

func TestASealedEntryComesBackAsItWas(t *testing.T) {
	g, now := testGate("dev-only-cache-key"), time.Now()
	full := usable()
	full.ExpiresAt = ptr(now.UTC().Truncate(time.Microsecond))
	full.AllowedModels, full.AllowedIPs = []string{"a"}, []netip.Prefix{netip.MustParsePrefix("2001:db8::/32")}
	full.KeyRPM, full.KeyTPM, full.OrgRPM, full.OrgTPM, full.OrgConcurrent = ptr[int64](1), ptr[int64](2), ptr[int64](3), ptr[int64](4), ptr[int64](5)
	empty := usable()
	empty.AllowedModels, empty.AllowedIPs = []string{}, []netip.Prefix{} // nothing is allowed, which is not the same as everything
	for name, want := range map[string]entry{"no restriction": usable(), "every field": full, "empty lists": empty} {
		text, err := g.sealEntry("prefix", want, now)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok, forged := g.openEntry("prefix", text, now); !ok || forged || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: ok %t, forged %t\n%+v\n%+v", name, ok, forged, got, want)
		}
	}
	filled := reflect.ValueOf(full)
	for i := range filled.NumField() {
		if filled.Field(i).IsZero() {
			t.Errorf("the test leaves out %s", filled.Type().Field(i).Name)
		}
	}
}

// Whoever can write to Valkey gains nothing but a read of PostgreSQL.
func TestAnEntryThatCoreDidNotSealIsRefused(t *testing.T) {
	g, now := testGate("dev-only-cache-key"), time.Now()
	e := usable()
	e.HasBalance = false
	text, err := g.sealEntry("prefix", e, now)
	if err != nil {
		t.Fatal(err)
	}
	change := func(edit func(*sealed)) string {
		var s sealed
		if err := json.Unmarshal([]byte(text), &s); err != nil {
			t.Fatal(err)
		}
		edit(&s)
		out, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if change(func(*sealed) {}) != text {
		t.Fatal("the test changes more than it says")
	}
	otherKey, err := testGate("dev-only-another-cache-key").sealEntry("prefix", e, now)
	if err != nil {
		t.Fatal(err)
	}
	for name, forged := range map[string]string{
		"payload": change(func(s *sealed) {
			s.Payload = strings.Replace(s.Payload, `"has_balance":false`, `"has_balance":true`, 1)
		}),
		"younger":     change(func(s *sealed) { s.IssuedAt++ }),
		"version":     change(func(s *sealed) { s.Version++ }),
		"no mac":      change(func(s *sealed) { s.MAC = nil }),
		"another key": otherKey,
		"no JSON":     "x",
		"nothing":     "",
		"null":        "null",
		"list":        "[]",
	} {
		if forged == text {
			t.Fatalf("%s: nothing was changed", name)
		}
		if got, ok, isForged := g.openEntry("prefix", forged, now); ok || !isForged || !reflect.DeepEqual(got, entry{}) {
			t.Errorf("%s: ok %t, forged %t", name, ok, isForged)
		}
	}
	if _, ok, forged := g.openEntry("prefiy", text, now); ok || !forged {
		t.Error("the entry of another key was accepted")
	}
}

func TestAnEntryIsBelievedForThirtySeconds(t *testing.T) {
	g, now := testGate("dev-only-cache-key"), time.UnixMicro(time.Now().UnixMicro())
	for age, want := range map[time.Duration]bool{
		0: true, MaxCacheAge: true, MaxCacheAge + time.Microsecond: false, time.Hour: false,
		-clockSkew: true, -clockSkew - time.Microsecond: false, -time.Hour: false,
	} {
		text, err := g.sealEntry("prefix", usable(), now.Add(-age))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, forged := g.openEntry("prefix", text, now); ok != want || forged {
			t.Errorf("an age of %s: ok %t, forged %t", age, ok, forged)
		}
	}
	// An older release may have sealed an entry that means something else.
	old := sealed{Version: sealVersion + 1, IssuedAt: now.UnixMicro(), Payload: "{}"}
	old.MAC = g.sum("prefix", old)
	text, _ := json.Marshal(old)
	if _, ok, forged := g.openEntry("prefix", string(text), now); ok || forged {
		t.Errorf("another version: ok %t, forged %t", ok, forged)
	}
	if MaxCacheAge > 30*time.Second {
		t.Error("customers are told 30 seconds")
	}
}
