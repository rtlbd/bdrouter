package crypto

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

var (
	keyA = config.NewSecret("dev-only-key-a-0123456789abcdef0123")
	keyB = config.NewSecret("dev-only-key-b-0123456789abcdef0123")
)

func TestPasswords(t *testing.T) {
	p, ctx := NewPasswords(2), t.Context()
	first, err := p.Hash(ctx, "correct horse")
	second, _ := p.Hash(ctx, "correct horse")
	if err != nil || first == second || !strings.HasPrefix(first, "$argon2id$v=19$m=47104,t=1,p=1$") {
		t.Fatalf("got %q and %q, %v", first, second, err)
	}
	if ok, outdated, err := p.Verify(ctx, first, "correct horse"); !ok || outdated || err != nil {
		t.Errorf("the right password: %v %v %v", ok, outdated, err)
	}
	for name, encoded := range map[string]string{
		"another password": first, "no account": "", "no usable password": "!",
		"truncated": first[:len(first)-1], "longer": first + "A", "another algorithm": strings.Replace(first, "argon2id", "argon2i", 1),
		"absurd memory": strings.Replace(first, "m=47104", "m=4294967295", 1), "no lanes": strings.Replace(first, "p=1", "p=0", 1),
	} {
		password := "correct horse"
		if name == "another password" {
			password += "!"
		}
		if ok, outdated, err := p.Verify(ctx, encoded, password); ok || outdated || err != nil {
			t.Errorf("%s: %v %v %v", name, ok, outdated, err)
		}
	}

	// A hash with older parameters still works and asks to be replaced.
	weak := current
	defer func() { current = weak }()
	current.passes = 2
	if ok, outdated, err := p.Verify(ctx, first, "correct horse"); !ok || !outdated || err != nil {
		t.Errorf("older parameters: %v %v %v", ok, outdated, err)
	}
}

// An unknown account must cost what a known one costs.
func TestAnUnknownAccountCostsTheSame(t *testing.T) {
	p := NewPasswords(1)
	encoded, _ := p.Hash(t.Context(), "x")
	measure := func(encoded string) time.Duration {
		start := time.Now()
		_, _, _ = p.Verify(t.Context(), encoded, "y")
		return time.Since(start)
	}
	// The two are measured in turn, so that other work on the machine slows both. The best of the
	// rounds is what the computation itself takes.
	known, unknown := time.Hour, time.Hour
	for range 20 {
		known, unknown = min(known, measure(encoded)), min(unknown, measure(""))
	}
	if unknown < known/2 || known < unknown/2 {
		t.Errorf("a known account takes %s, an unknown one %s", known, unknown)
	}
}

func TestPasswordsWaitForAFreeSlot(t *testing.T) {
	p := NewPasswords(1)
	p.slots <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := p.Hash(ctx, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}

func TestTokensAndHashes(t *testing.T) {
	if a, b := NewToken(), NewToken(); a == b || len(a) != 43 {
		t.Errorf("tokens %q and %q", a, b)
	}
	if a, b := NewPassword(), NewPassword(); a == b || len(a) != 20 || strings.Trim(a+b, typeable) != "" {
		t.Errorf("passwords %q and %q", a, b)
	}
	h := NewHasher(keyA, ForSessions)
	if !h.Matches("token", h.Hash("token")) || h.Matches("other", h.Hash("token")) || h.Matches("token", nil) || len(h.Hash("token")) != 32 {
		t.Error("the hash does not identify its token")
	}
	if h.Matches("token", NewHasher(keyB, ForSessions).Hash("token")) || h.Matches("token", NewHasher(keyA, ForCSRF).Hash("token")) {
		t.Error("a hash of another key or purpose was accepted")
	}
	defer func() {
		if recover() == nil {
			t.Error("a hasher without a key was made")
		}
	}()
	NewHasher(config.Secret{}, ForSessions)
}

func TestSealer(t *testing.T) {
	old := NewSealer(config.Keys{Version: 1, Current: keyA}, ForTOTPSecrets)
	sealed := old.Seal([]byte("secret"), "user-1")
	if bytes.Contains(sealed, []byte("secret")) || bytes.Equal(sealed, old.Seal([]byte("secret"), "user-1")) {
		t.Error("the secret or the nonce shows")
	}
	if got, outdated, err := old.Open(sealed, "user-1"); string(got) != "secret" || outdated || err != nil {
		t.Errorf("got %q %v %v", got, outdated, err)
	}
	rotating := NewSealer(config.Keys{Version: 2, Current: keyB, Previous: keyA}, ForTOTPSecrets)
	if got, outdated, err := rotating.Open(sealed, "user-1"); string(got) != "secret" || !outdated || err != nil {
		t.Errorf("during a rotation: %q %v %v", got, outdated, err)
	}
	if _, _, err := old.Open(rotating.Seal([]byte("secret"), "user-1"), "user-1"); !errors.Is(err, ErrSealed) {
		t.Errorf("an unknown version: %v", err)
	}

	damaged := bytes.Clone(sealed)
	damaged[len(damaged)-1] ^= 1
	for name, open := range map[string]func() ([]byte, bool, error){
		"another owner": func() ([]byte, bool, error) { return old.Open(sealed, "user-2") },
		"another purpose": func() ([]byte, bool, error) {
			return NewSealer(config.Keys{Version: 1, Current: keyA}, "x").Open(sealed, "user-1")
		},
		"damaged":      func() ([]byte, bool, error) { return old.Open(damaged, "user-1") },
		"empty":        func() ([]byte, bool, error) { return old.Open(nil, "user-1") },
		"version only": func() ([]byte, bool, error) { return old.Open(sealed[:1], "user-1") },
	} {
		if got, _, err := open(); !errors.Is(err, ErrSealed) || got != nil {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

// The vectors of RFC 6238, appendix B, cut to six digits.
func TestTOTPFollowsTheStandard(t *testing.T) {
	secret := []byte("12345678901234567890")
	for seconds, want := range map[int64]string{
		59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130",
	} {
		if got := TOTPCode(secret, time.Unix(seconds, 0)); got != want {
			t.Errorf("at %d: %s, want %s", seconds, got, want)
		}
	}
}

func TestATOTPCodeWorksOnceAndNotLong(t *testing.T) {
	secret, now := NewTOTPSecret(), time.Unix(1_700_000_010, 0)
	code := TOTPCode(secret, now)
	step, ok := MatchTOTP(secret, code, now, 0)
	if !ok || step != now.Unix()/30 {
		t.Fatalf("got %d %v", step, ok)
	}
	if _, ok := MatchTOTP(secret, code, now, step); ok {
		t.Error("the same code was accepted twice")
	}
	for _, drift := range []time.Duration{-30 * time.Second, 30 * time.Second} {
		if _, ok := MatchTOTP(secret, code, now.Add(drift), 0); !ok {
			t.Errorf("a clock that is off by %s is refused", drift)
		}
	}
	for _, late := range []time.Duration{-60 * time.Second, 60 * time.Second} {
		if _, ok := MatchTOTP(secret, code, now.Add(late), 0); ok {
			t.Errorf("a code was accepted %s away", late)
		}
	}
	for _, wrong := range []string{"", "12345", code + "0", strings.Repeat("x", 6)} {
		if _, ok := MatchTOTP(secret, wrong, now, 0); ok {
			t.Errorf("%q was accepted", wrong)
		}
	}
}

func TestTOTPTextAndRecoveryCodes(t *testing.T) {
	text, address := TOTPText([]byte("12345678901234567890"), "BDRouter", "a+b@example.invalid")
	u, err := url.Parse(address)
	if err != nil || text != "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" || u.Scheme != "otpauth" || u.Host != "totp" ||
		u.Path != "/BDRouter:a+b@example.invalid" || u.Query().Get("secret") != text || u.Query().Get("issuer") != "BDRouter" {
		t.Errorf("got %s and %s, %v", text, address, err)
	}
	seen := map[string]bool{}
	for _, code := range NewRecoveryCodes() {
		plain := NormalRecoveryCode(code)
		if len(code) != 19 || len(plain) != 16 || NormalRecoveryCode(" "+strings.ToUpper(plain)) != plain {
			t.Errorf("code %q, normal form %q", code, plain)
		}
		seen[plain] = true
	}
	if len(seen) != 10 {
		t.Errorf("%d different codes", len(seen))
	}
}

// A flood must fail fast and not pile up.
func TestTooManyPasswordChecksAreRefused(t *testing.T) {
	p := NewPasswords(1)
	p.slots <- struct{}{} // somebody is computing
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	waiting := make(chan error)
	const places = 1 + waitersPerSlot
	for range places {
		go func() { _, _, err := p.Verify(ctx, "", "x"); waiting <- err }()
	}
	for len(p.queue) < places {
		time.Sleep(time.Millisecond)
	}
	if _, _, err := p.Verify(ctx, "", "x"); !errors.Is(err, problem.Unavailable(0)) {
		t.Errorf("one more: %v", err)
	}
	stop()
	for range places {
		if err := <-waiting; !errors.Is(err, context.Canceled) {
			t.Errorf("a waiting one: %v", err)
		}
	}
	<-p.slots
	if _, err := p.Hash(t.Context(), "x"); err != nil {
		t.Errorf("afterwards: %v", err)
	}
}
