//go:build integration

package identity

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
)

func TestARegistrationMakesAnAccountThatWorksAfterItsEmail(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	email := newEmail()
	if _, err := e.Register(ctx, client(), nil, Registration{Email: " " + email + " ", Password: password, DisplayName: " Name "}); err != nil {
		t.Fatal(err)
	}
	id := one[uuid.UUID](e, "SELECT id FROM users WHERE email = $1", email)
	if got := one[string](e, `
		SELECT concat_ws('|', u.email, u.display_name, u.status, u.email_verified_at, o.name, o.type, o.status, m.role, w.currency,
		                 w.balance_micros, w.reserved_micros, w.status, a.kind, a.normal_side)
		  FROM users u JOIN organization_members m ON m.user_id = u.id JOIN organizations o ON o.id = m.org_id
		  JOIN wallets w ON w.org_id = o.id JOIN ledger_accounts a ON a.wallet_id = w.id WHERE u.id = $1`, id); got !=
		email+"|Name|active|Name|personal|active|owner|BDT|0|0|active|customer_wallet|credit" {
		t.Errorf("got %s", got)
	}
	if slug := one[string](e, "SELECT slug FROM organizations"); len(slug) != 18 || !strings.HasPrefix(slug, "p-") || strings.Contains(slug, "dev") {
		t.Errorf("slug %q", slug)
	}
	if got := e.audited(id); got != "user.registered" {
		t.Errorf("audit log: %s", got)
	}

	m := e.mail(email)
	token := tokenIn(t, m)
	if !strings.Contains(m.Text, "\nhttps://console.example/verify-email#token="+token+"\n") {
		t.Errorf("text %q", m.Text)
	}
	if got := one[string](e, "SELECT round(extract(epoch FROM expires_at - created_at) / 3600) || ' ' || purpose FROM email_tokens"); got != "24 verify_email" {
		t.Errorf("token: %s", got)
	}

	// Before the verification the right password is as good as a wrong one.
	if _, _, err := e.Login(ctx, client(), Credentials{Email: email, Password: password}); err != ErrLogin { //nolint:errorlint // the very same answer
		t.Errorf("login before the verification: %v", err)
	}
	if got := e.events(id); got != `login_failed {"reason": "not_verified"}` {
		t.Errorf("events %s", got)
	}

	// Somebody who opens the link without the password confirms nothing and does not use up the token.
	if _, err := e.VerifyEmail(ctx, client(), token, wrongSecret); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("a wrong password: %v", err)
	}
	if e.read(id).EmailVerifiedAt != nil {
		t.Fatal("verified with a wrong password")
	}
	if _, err := e.VerifyEmail(ctx, client(), token, password); err != nil {
		t.Fatal(err)
	}
	if _, err := e.VerifyEmail(ctx, client(), token, password); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the token worked twice: %v", err)
	}
	if got := e.audited(id); got != "user.registered\nuser.email_verified" {
		t.Errorf("audit log: %s", got)
	}
	_, answer, err := e.Login(ctx, client(), Credentials{Email: strings.ToUpper(email), Password: password})
	if err != nil || answer.MFARequired || answer.User == nil || answer.User.ID != id || answer.User.EmailVerifiedAt == nil {
		t.Errorf("login: %+v, %v", answer, err)
	}
}

// The answer, its time and what a login says afterwards are the same for a free and for a known address.
func TestARegistrationDoesNotTellWhetherTheAddressIsKnown(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	suspended := e.user(false)
	e.exec("UPDATE users SET status = 'suspended' WHERE id = $1", suspended.ID)
	verified, unverified, off := e.user(true), e.user(false), e.user(false)
	var first *Acknowledgement
	for _, c := range []struct {
		name, email, subject string
		required             bool
		changes              bool // password and name are replaced
	}{
		{"free", newEmail(), "Confirm your email address", true, true},
		{"verified", verified.Email, "You have an account already", true, false},
		{"never verified", strings.ToUpper(unverified.Email), "Confirm your email address", true, true},
		{"suspended", suspended.Email, "You have an account already", true, false},
		{"never verified, the setting off", off.Email, "You have an account already", false, false},
		{"free, the setting off", newEmail(), "Confirm your email address", false, true},
	} {
		e.verificationRequired(c.required)
		began := time.Now()
		answer, err := e.Register(ctx, client(), nil, Registration{c.email, newPassPhr, "B"})
		if took := time.Since(began); err != nil || took < RegistrationTakes {
			t.Errorf("%s: %v after %s", c.name, err, took)
		}
		if first == nil {
			first = &answer
		}
		if answer != *first {
			t.Errorf("%s: another answer: %+v", c.name, answer)
		}
		var to string
		var changed bool
		if err := e.owner.QueryRow(ctx, "SELECT email::text, display_name = 'B' AND password_hash <> $2 FROM users WHERE email = $1", c.email, hashOnce()).
			Scan(&to, &changed); err != nil || changed != c.changes {
			t.Errorf("%s: changed %v, %v", c.name, changed, err)
		}
		if m := e.mail(to); m.Subject != c.subject { // to the stored address, not to the spelling of the request
			t.Errorf("%s: an email %q", c.name, m.Subject)
		}
		if c.required { // the login tells no difference either
			if _, _, err := e.Login(ctx, client(), Credentials{Email: c.email, Password: newPassPhr}); err != ErrLogin { //nolint:errorlint // the very same answer
				t.Errorf("%s: login %v", c.name, err)
			}
		}
	}
	if got := e.audited(verified.ID) + e.audited(suspended.ID) + e.audited(off.ID); got != "" {
		t.Errorf("audit log of unchanged users: %s", got)
	}
	if got := e.audited(unverified.ID); got != `user.registered {"repeated": true}` {
		t.Errorf("audit log: %s", got)
	}
}

// Somebody registers the address of another person first. The link that the owner gets later belongs to
// the password of the owner, and the older link is over.
func TestASecondRegistrationTakesTheAccountFromTheFirst(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	email := newEmail()
	if _, err := e.Register(ctx, client(), nil, Registration{email, wrongSecret, "Stranger"}); err != nil {
		t.Fatal(err)
	}
	old := tokenIn(t, e.mail(email))
	if _, err := e.Register(ctx, client(), nil, Registration{email, password, "Owner"}); err != nil {
		t.Fatal(err)
	}
	token := tokenIn(t, e.mail(email))
	for name, attempt := range map[string][2]string{"the old link": {old, password}, "the old password": {token, wrongSecret}} {
		if _, err := e.VerifyEmail(ctx, client(), attempt[0], attempt[1]); !errors.Is(err, problem.InvalidCredentials) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := e.VerifyEmail(ctx, client(), token, password); err != nil {
		t.Fatal(err)
	}
	if _, answer, err := e.Login(ctx, client(), Credentials{Email: email, Password: password}); err != nil || answer.MFARequired {
		t.Errorf("the owner: %+v, %v", answer, err)
	}
	if n := one[int](e, "SELECT count(*) FROM organizations"); n != 1 {
		t.Errorf("%d organizations", n)
	}
}

// The first person used the account while no verification was required. The owner of the address gets it
// with a reset, and nothing of the first person survives.
func TestTheOwnerOfAnAddressTakesAnAccountInUseWithAReset(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	e.verificationRequired(false)
	email := newEmail()
	if _, err := e.Register(ctx, client(), nil, Registration{email, wrongSecret, "Stranger"}); err != nil {
		t.Fatal(err)
	}
	old := tokenIn(t, e.mail(email))
	id := one[uuid.UUID](e, "SELECT id FROM users")
	session, _, err := e.Login(ctx, client(), Credentials{Email: email, Password: wrongSecret})
	if err != nil {
		t.Fatal(err)
	}
	e.factor(id)
	key := e.key(id, "of the stranger")
	if err := e.valkey(ctx, "bdr:auth:"+key.Prefix()); err != nil {
		t.Fatal(err)
	}

	e.verificationRequired(true)
	if _, err := e.Register(ctx, client(), nil, Registration{email, password, "Owner"}); err != nil {
		t.Fatal(err)
	}
	if m := e.mail(email); m.Subject != "You have an account already" {
		t.Errorf("an email %q", m.Subject)
	}
	if _, err := e.ForgotPassword(ctx, client(), email); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ResetPassword(ctx, client(), tokenIn(t, e.mail(email)), password); err != nil {
		t.Fatal(err)
	}
	if _, err := e.VerifyEmail(ctx, client(), old, wrongSecret); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the old link: %v", err)
	}
	if _, _, err := e.FindSession(ctx, session); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the session of the stranger: %v", err)
	}
	if got := one[string](e, "SELECT status FROM api_keys"); got != "revoked" {
		t.Errorf("the key of the stranger is %s", got)
	}
	cache := valkeytest.Open(t)
	if n, err := cache.Do(ctx, cache.B().Exists().Key("bdr:auth:"+key.Prefix()).Build()).AsInt64(); n != 0 || err != nil {
		t.Errorf("the key of the stranger is still in the cache: %d, %v", n, err)
	}
	if _, answer, err := e.Login(ctx, client(), Credentials{Email: email, Password: password}); err != nil || answer.MFARequired {
		t.Errorf("the owner: %+v, %v", answer, err)
	}
}

func TestRegistrationsOfOneAddressAtOnceMakeOneAccount(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	email := newEmail()
	var all sync.WaitGroup
	for range 6 {
		all.Go(func() {
			if _, err := e.Register(ctx, client(), nil, Registration{email, password, "A"}); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if got := one[string](e, `SELECT concat_ws(' ', (SELECT count(*) FROM users), (SELECT count(*) FROM organizations), (SELECT count(*) FROM wallets),
	                                           (SELECT count(*) FROM email_tokens WHERE used_at IS NULL))`); got != "1 1 1 1" {
		t.Errorf("users, organizations, wallets, open tokens: %s", got)
	}
}

// A failure at the end takes everything back.
func TestARegistrationIsAllOrNothing(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	e.exec("REVOKE INSERT ON audit_logs FROM bdrouter_app")
	e.exec("REVOKE INSERT (id) ON audit_logs FROM bdrouter_app")
	if _, err := e.Register(ctx, client(), nil, Registration{newEmail(), password, "A"}); err == nil {
		t.Fatal("registered without an audit row")
	}
	if n := one[int](e, "SELECT (SELECT count(*) FROM users) + (SELECT count(*) FROM organizations) + (SELECT count(*) FROM wallets)"); n != 0 {
		t.Errorf("%d rows stayed", n)
	}
	e.noMail()
}

// What the queue does later must not show in the request: no statement, for a known address either.
func TestForgotAndResendDoNotTouchTheDatabase(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	unverified, verified, suspended := e.user(false), e.user(true), e.user(true)
	e.exec("UPDATE users SET status = 'suspended' WHERE id = $1", suspended.ID)
	// Their first statement would wait here, and a test that hangs shows it.
	lock, err := e.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(ctx, "LOCK users, email_tokens IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	before := e.statements.Load()
	var forgot, resend Acknowledgement
	for i, email := range []string{newEmail(), unverified.Email, verified.Email, suspended.Email} {
		f, err1 := e.ForgotPassword(ctx, client(), email)
		r, err2 := e.ResendVerification(ctx, client(), email)
		if i == 0 {
			forgot, resend = f, r
		}
		if err := errors.Join(err1, err2); err != nil || f != forgot || r != resend || f.Message == "" {
			t.Errorf("%d: %+v and %+v, %v", i, f, r, err)
		}
	}
	// The four workers of the queue have begun one transaction each, which waits: BEGIN and a query.
	if n := e.statements.Load() - before; n > 4*2 {
		t.Errorf("%d statements", n)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for range 3 {
		select {
		case m := <-e.inbox:
			got[m.To+" "+m.Subject]++
		case <-time.After(10 * time.Second):
			t.Fatal("an email is missing")
		}
	}
	e.noMail() // for an unknown and a suspended user, and no confirmation for a verified one
	if got[unverified.Email+" Set a new password"] != 1 || got[unverified.Email+" Confirm your email address"] != 1 || got[verified.Email+" Set a new password"] != 1 {
		t.Errorf("got %v", got)
	}
}

// The database finds a user by an address that only looks equal to Go. The email goes to the user.
func TestAnEmailGoesToTheStoredAddress(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	if _, err := e.ForgotPassword(ctx, client(), strings.ToUpper(u.Email)); err != nil {
		t.Fatal(err)
	}
	e.mail(u.Email)
}

func TestANewLinkEndsTheOlderOnes(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(false)
	links := map[string][]string{}
	for range 2 {
		for purpose, ask := range map[string]func() (Acknowledgement, error){
			"verify": func() (Acknowledgement, error) { return e.ResendVerification(ctx, client(), u.Email) },
			"reset":  func() (Acknowledgement, error) { return e.ForgotPassword(ctx, client(), u.Email) },
		} {
			if _, err := ask(); err != nil {
				t.Fatal(err)
			}
			links[purpose] = append(links[purpose], tokenIn(t, e.mail(u.Email)))
		}
	}
	if _, err := e.VerifyEmail(ctx, client(), links["verify"][0], password); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the older link: %v", err)
	}
	if _, err := e.VerifyEmail(ctx, client(), links["reset"][1], password); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("a link of another purpose: %v", err)
	}
	if _, err := e.ResetPassword(ctx, client(), links["verify"][1], newPassPhr); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("a reset with the link that confirms: %v", err)
	}
	if _, err := e.ResetPassword(ctx, client(), links["reset"][0], newPassPhr); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the older reset link: %v", err)
	}
	if _, err := e.VerifyEmail(ctx, client(), links["verify"][1], password); err != nil {
		t.Error(err)
	}
	if _, err := e.ResetPassword(ctx, client(), links["reset"][1], newPassPhr); err != nil {
		t.Error(err)
	}
}

func TestATokenThatIsNoGoodCostsAPasswordCheck(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(false)
	if _, err := e.ResendVerification(ctx, client(), u.Email); err != nil {
		t.Fatal(err)
	}
	token := tokenIn(t, e.mail(u.Email))
	e.exec("UPDATE email_tokens SET expires_at = now()")
	if _, err := e.VerifyEmail(ctx, client(), token, password); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("an expired token: %v", err)
	}
	e.Passwords = crypto.NewPasswords(0) // refuses every computation, so the answer shows that one was asked for
	for name, token := range map[string]string{"expired": token, "unknown": "dev-only-unknown"} {
		if _, err := e.VerifyEmail(ctx, client(), token, password); !errors.Is(err, problem.Unavailable(0)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Whoever has a link of somebody else must not guess the password faster than at the login.
func TestGuessesWithALinkHaveToWait(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(false)
	if _, err := e.ResendVerification(ctx, client(), u.Email); err != nil {
		t.Fatal(err)
	}
	token := tokenIn(t, e.mail(u.Email))
	for range 5 {
		if _, err := e.VerifyEmail(ctx, client(), token, wrongSecret); !errors.Is(err, problem.InvalidCredentials) {
			t.Fatal(err)
		}
	}
	if _, err := e.VerifyEmail(ctx, client(), token, password); !errors.Is(err, problem.Throttled(0)) {
		t.Errorf("after five guesses: %v", err)
	}
}

func TestResetPassword(t *testing.T) {
	for _, c := range []struct {
		name     string
		verified bool
	}{{"verified", true}, {"never verified", false}} {
		t.Run(c.name, func(t *testing.T) {
			e, ctx := newEnv(t), t.Context()
			e.verificationRequired(false)
			u, other := e.user(c.verified), e.user(c.verified)
			session, _ := e.login(u)
			otherSession, _ := e.login(other)
			phone := e.factor(u.ID)
			e.recoveryCodes(u.ID)
			key, revoked, expired, foreign := e.key(u.ID, "works"), e.key(u.ID, "revoked"), e.key(u.ID, "expired"), e.key(other.ID, "of another")
			e.exec("UPDATE api_keys SET status = 'revoked', revoked_at = now() WHERE key_prefix = $1", revoked.Prefix())
			e.exec("UPDATE api_keys SET expires_at = now() WHERE key_prefix = $1", expired.Prefix())
			for range 6 { // the throttles of the user are used up
				_, _, _ = e.Login(ctx, client(), Credentials{Email: u.Email, Password: wrongSecret})
			}

			if _, err := e.ForgotPassword(ctx, client(), u.Email); err != nil {
				t.Fatal(err)
			}
			m := e.mail(u.Email)
			token := tokenIn(t, m)
			if !strings.Contains(m.Text, "\nhttps://console.example/reset-password#token="+token+"\n") {
				t.Errorf("text %q", m.Text)
			}
			if got := one[string](e, "SELECT round(extract(epoch FROM expires_at - created_at) / 60) || ' ' || purpose FROM email_tokens"); got != "60 reset_password" {
				t.Errorf("token: %s", got)
			}
			var invalid *problem.Error
			if _, err := e.ResetPassword(ctx, client(), token, "too short"); !errors.As(err, &invalid) || invalid.Code != "validation_failed" {
				t.Errorf("a short password: %v", err)
			}
			if _, err := e.ResetPassword(ctx, client(), token, newPassPhr); err != nil {
				t.Fatal(err)
			}
			if _, err := e.ResetPassword(ctx, client(), token, password); !errors.Is(err, problem.InvalidCredentials) {
				t.Errorf("the token worked twice: %v", err)
			}

			text := e.mail(u.Email).Text
			if strings.Contains(text, "- works ("+key.Prefix()+")") != c.verified || strings.Contains(text, "expired (") ||
				strings.Contains(text, "revoked (") || strings.Contains(text, foreign.Prefix()) || strings.Contains(text, "no active API key") == c.verified {
				t.Errorf("text %q", text)
			}
			if _, _, err := e.FindSession(ctx, session); !errors.Is(err, problem.Unauthenticated) {
				t.Errorf("the old session: %v", err)
			}
			if _, _, err := e.FindSession(ctx, otherSession); err != nil {
				t.Errorf("the session of another user: %v", err)
			}
			_, answer, err := e.Login(ctx, client(), Credentials{Email: u.Email, Password: newPassPhr})
			if err != nil || answer.MFARequired != c.verified { // the factor stays when the address was known to be theirs
				t.Errorf("login: %+v, %v", answer, err)
			}
			if e.read(u.ID).EmailVerifiedAt == nil {
				t.Error("the address is not verified")
			}
			if n := one[int](e, "SELECT count(*) FROM user_recovery_codes WHERE user_id = $1", u.ID); (n == 10) != c.verified {
				t.Errorf("%d recovery codes", n)
			}
			status := map[bool]string{true: "active", false: "revoked"}[c.verified]
			if got := one[string](e, "SELECT status FROM api_keys WHERE key_prefix = $1", key.Prefix()); got != status {
				t.Errorf("the key is %s", got)
			}
			if got := one[string](e, "SELECT status FROM api_keys WHERE key_prefix = $1", foreign.Prefix()); got != "active" {
				t.Errorf("the key of another user is %s", got)
			}
			if got := e.audited(u.ID); !strings.HasPrefix(got, "user.password_reset") || strings.Contains(got, key.Prefix()) == c.verified {
				t.Errorf("audit log: %s", got)
			}
			_ = phone
		})
	}
}

func TestAResetNeedsAGoodTokenAndAnActiveUser(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	for name, spoil := range map[string]string{
		"expired":   "UPDATE email_tokens SET expires_at = now() WHERE user_id = $1",
		"suspended": "UPDATE users SET status = 'suspended' WHERE id = $1",
	} {
		u := e.user(true)
		if _, err := e.ForgotPassword(ctx, client(), u.Email); err != nil {
			t.Fatal(err)
		}
		token := tokenIn(t, e.mail(u.Email))
		e.exec(spoil, u.ID)
		if _, err := e.ResetPassword(ctx, client(), token, newPassPhr); !errors.Is(err, problem.InvalidCredentials) {
			t.Errorf("%s: %v", name, err)
		}
		if one[string](e, "SELECT password_hash FROM users WHERE id = $1", u.ID) != hashOnce() {
			t.Errorf("%s: the password changed", name)
		}
	}
	if _, err := e.ResetPassword(ctx, client(), "dev-only-unknown", newPassPhr); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("unknown: %v", err)
	}
}

func TestAResetTokenWorksOnceAlsoAtTheSameTime(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	if _, err := e.ForgotPassword(ctx, client(), u.Email); err != nil {
		t.Fatal(err)
	}
	token := tokenIn(t, e.mail(u.Email))
	results := make(chan error)
	for range 4 {
		go func() { _, err := e.ResetPassword(ctx, client(), token, newPassPhr); results <- err }()
	}
	worked := 0
	for range 4 {
		if err := <-results; err == nil {
			worked++
		} else if !errors.Is(err, problem.InvalidCredentials) {
			t.Error(err)
		}
	}
	if worked != 1 {
		t.Errorf("it worked %d times", worked)
	}
}
