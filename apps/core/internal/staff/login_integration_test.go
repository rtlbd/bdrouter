//go:build integration

package staff

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

func TestEveryRefusedPasswordHasTheSameAnswer(t *testing.T) {
	f := setup(t)
	p, disabled := f.person(Support, true), f.person(Support, true)
	f.exec("UPDATE staff_users SET status = 'disabled' WHERE id = $1", disabled.id)
	for _, c := range []struct{ email, password, actor, reason string }{
		{"dev-only-nobody@example.invalid", password, "null", "unknown_address"},
		{p.email, "dev-only-wrong-password", p.id.String(), "wrong_password"},
		{disabled.email, password, disabled.id.String(), "disabled"},
		{disabled.email, "dev-only-wrong-password", disabled.id.String(), "wrong_password"},
	} {
		token, result, err := f.Login(t.Context(), f.client, Credentials{Email: c.email, Password: c.password})
		if token != "" || result != (LoginResult{}) || err != error(problem.InvalidCredentials) { //nolint:errorlint // the same value: no detail differs
			t.Errorf("%s: %q %v %v", c.reason, token, result, err)
		}
		f.want(f.one("SELECT concat_ws(' ', kind, actor_type, coalesce(actor_id::text, 'null'), host(ip), detail->>'reason') FROM security_events ORDER BY id DESC LIMIT 1"),
			"login_failed staff "+c.actor+" 192.0.2.7 "+c.reason, "event")
	}
	f.want(f.one("SELECT count(*) FROM staff_sessions"), "0", "sessions")
	f.mustNotLeak("dev-only-nobody", p.email, password, "dev-only-wrong-password")

	for _, c := range []Credentials{{"", password}, {"no address", password}, {"A <a@example.invalid>", password}, {p.email, ""},
		{p.email, strings.Repeat("x", 129)}, {strings.Repeat("x", 250) + "@example.invalid", password}} {
		if _, _, err := f.Login(t.Context(), f.client, c); !errors.Is(err, problem.Invalid("", "")) {
			t.Errorf("%.20q: %v, want a validation error", c.Email, err)
		}
	}
}

func TestLoginIsThrottledForUnknownAddressesToo(t *testing.T) {
	f := setup(t)
	p := f.person(Support, true)
	for _, email := range []string{p.email, "dev-only-nobody@example.invalid"} {
		var got []string
		for i := range 8 {
			// The spelling of the address makes no difference.
			if i%2 == 1 {
				email = strings.ToUpper(email)
			}
			_, _, err := f.Login(t.Context(), f.client, Credentials{Email: " " + email, Password: "dev-only-wrong-password"})
			got = append(got, fmt.Sprint(err))
		}
		want := "invalid_credentials invalid_credentials invalid_credentials invalid_credentials invalid_credentials"
		if text := strings.Join(got, " "); !strings.HasPrefix(text, want) || !strings.Contains(text, "rate_limited") {
			t.Errorf("got %s", text)
		}
	}
	// The right password does not help while the wait lasts, and tells nothing.
	_, _, err := f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: password})
	refusal := (*problem.Error)(nil)
	if !errors.As(err, &refusal) || refusal.Code != "rate_limited" || refusal.RetryAfter < time.Second {
		t.Errorf("got %v", err)
	}
}

// All of the staff can be behind one address. Who knows the password must not use up its attempts.
func TestCorrectStaffLoginsLeaveTheAddressAlone(t *testing.T) {
	f := setup(t)
	people := []*person{f.person(Support, true), f.person(Support, true), f.person(Support, true)}
	for i := range 57 { // 50 attempts of an address are free
		p := people[i%len(people)]
		token, _, err := f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: password})
		if err != nil {
			t.Fatalf("login %d: %v", i+1, err)
		}
		if _, _, err := f.CompleteLogin(t.Context(), f.client, f.find(token, false), SecondFactor{Code: f.code(p)}); err != nil {
			t.Fatalf("second factor %d: %v", i+1, err)
		}
	}
}

func TestTheFirstLoginSetsUpTheSecondFactor(t *testing.T) {
	f := setup(t)
	p := f.person(Owner, false)
	token, session := f.pending(p)
	f.want(session.User.TOTPConfirmed, false, "confirmed")

	if _, _, err := f.VerifyTOTP(t.Context(), f.client, session, "123456"); !errors.Is(err, problem.Conflict) {
		t.Errorf("a code without a secret: %v", err)
	}
	if _, _, err := f.CompleteLogin(t.Context(), f.client, session, SecondFactor{Code: "123456"}); !errors.Is(err, problem.Conflict) {
		t.Errorf("a second step without a factor: %v", err)
	}
	first, err := f.EnrollTOTP(t.Context(), f.client, session, nil)
	f.must(err)
	second, err := f.EnrollTOTP(t.Context(), f.client, session, nil)
	f.must(err)
	if first.Secret == second.Secret || !strings.Contains(second.OtpauthURI, "secret="+second.Secret) || !strings.Contains(second.OtpauthURI, "BDRouter%20Staff") {
		t.Errorf("secrets %q", second.OtpauthURI)
	}
	f.want(f.one("SELECT position($1::bytea IN totp_secret_encrypted) FROM staff_users", secretOf(second)), "0", "the secret in the row")
	f.want(f.one("SELECT count(*) FROM audit_logs"), "0", "audit rows of an enrolment that nobody confirmed")

	// The replaced secret is worth nothing.
	if _, _, err := f.VerifyTOTP(t.Context(), f.client, session, crypto.TOTPCode(secretOf(first), time.Now())); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("a code of the replaced secret: %v", err)
	}
	newToken, user, err := f.VerifyTOTP(t.Context(), f.client, session, crypto.TOTPCode(secretOf(second), time.Now()))
	f.must(err)
	f.want(user.TOTPConfirmed, true, "confirmed")
	if _, _, err := f.FindSession(t.Context(), token); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the token of the first step: %v", err)
	}
	complete := f.find(newToken, true)
	f.want(complete.ID, session.ID, "session")
	f.want(complete.Me().Permissions[0], ViewApprovals, "first permission")
	f.want(f.audited(p.id), "staff totp_enrolled", "audit")
	f.want(f.one("SELECT string_agg(kind, ' ' ORDER BY id) FROM security_events"), "mfa_failed staff_login", "events")
	f.want(f.one("SELECT failed_codes FROM staff_users"), "0", "wrong codes")

	// A confirmed factor is never replaced, not even by a session from before.
	if _, err := f.EnrollTOTP(t.Context(), f.client, complete, nil); !errors.Is(err, problem.Conflict) {
		t.Errorf("a second enrolment: %v", err)
	}
	if _, err := f.EnrollTOTP(t.Context(), f.client, session, nil); !errors.Is(err, problem.Conflict) {
		t.Errorf("a second enrolment with the old view of the user: %v", err)
	}
	if _, _, err := f.VerifyTOTP(t.Context(), f.client, complete, "123456"); !errors.Is(err, problem.Conflict) {
		t.Errorf("a second confirmation: %v", err)
	}
	f.mustNotLeak(first.Secret, second.Secret, token, newToken)
}

func TestASecondFactorWorksOnce(t *testing.T) {
	f := setup(t)
	p := f.person(Finance, true)
	_, first := f.pending(p)
	_, second := f.pending(p)
	code := f.code(p)
	if _, _, err := f.CompleteLogin(t.Context(), f.client, first, SecondFactor{Code: code}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.CompleteLogin(t.Context(), f.client, second, SecondFactor{Code: code}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the same code again: %v", err)
	}
	f.want(f.audited(p.id), "null", "a login with a code is no change")

	_, session := f.login(p)
	codes, err := f.CreateRecoveryCodes(t.Context(), f.client, session, nil, Reauthentication{CurrentPassword: password})
	f.must(err)
	f.want(len(codes), 10, "codes")
	typed := strings.ToUpper(strings.ReplaceAll(codes[3], "-", " "))
	token, _, err := f.CompleteLogin(t.Context(), f.client, second, SecondFactor{RecoveryCode: typed})
	f.must(err)
	f.find(token, true)
	_, third := f.pending(p)
	if _, _, err := f.CompleteLogin(t.Context(), f.client, third, SecondFactor{RecoveryCode: codes[3]}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the same recovery code again: %v", err)
	}
	other := f.person(Finance, true)
	_, foreign := f.pending(other)
	if _, _, err := f.CompleteLogin(t.Context(), f.client, foreign, SecondFactor{RecoveryCode: codes[4]}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the recovery code of somebody else: %v", err)
	}
	f.want(f.audited(p.id), "staff recovery_codes_created, staff recovery_code_used", "audit")
	f.want(f.one("SELECT string_agg(DISTINCT detail->>'method', ' ') FROM security_events WHERE kind = 'mfa_failed'"), "recovery_code totp", "methods")
	f.mustNotLeak(append(codes, code, typed)...)
	f.want(f.one("SELECT count(*) FROM staff_recovery_codes WHERE octet_length(code_hash) = 32"), "10", "hashes")

	for _, in := range []SecondFactor{{}, {Code: "123456", RecoveryCode: codes[5]}, {Code: "12345"}, {Code: "12345a"}, {RecoveryCode: strings.Repeat("a", 65)}} {
		if _, _, err := f.CompleteLogin(t.Context(), f.client, third, in); !errors.Is(err, problem.Invalid("", "")) {
			t.Errorf("%+v: %v, want a validation error", in, err)
		}
	}
}

// Requests at the same time with one code: the comparison passes for all, the statement for one.
func TestOneOfManyEqualFactorsAtOnceIsAccepted(t *testing.T) {
	f := setup(t)
	p := f.person(Owner, true)
	_, full := f.login(p)
	codes, err := f.CreateRecoveryCodes(t.Context(), f.client, full, nil, Reauthentication{CurrentPassword: password})
	f.must(err)
	for _, factor := range []SecondFactor{{RecoveryCode: codes[0]}, {Code: f.code(p)}} {
		var sessions []Session
		for range 4 {
			_, session := f.pending(p)
			sessions = append(sessions, session)
		}
		results := make(chan error, len(sessions))
		var start sync.WaitGroup
		start.Add(1)
		for _, session := range sessions {
			go func() {
				start.Wait()
				_, _, err := f.CompleteLogin(t.Context(), f.client, session, factor)
				results <- err
			}()
		}
		start.Done()
		accepted := 0
		for range sessions {
			if err := <-results; err == nil {
				accepted++
			} else if !errors.Is(err, problem.InvalidCredentials) {
				t.Errorf("got %v", err)
			}
		}
		f.want(accepted, 1, "accepted")
		f.free(p)
	}
}

// The comparison before the transaction can pass twice; the use of the factor cannot.
func TestAComparedFactorIsUsedOnce(t *testing.T) {
	f := setup(t)
	p := f.person(Owner, true)
	_, session := f.login(p)
	codes, err := f.CreateRecoveryCodes(t.Context(), f.client, session, nil, Reauthentication{CurrentPassword: password})
	f.must(err)
	for _, factor := range []SecondFactor{{RecoveryCode: codes[0]}, {Code: f.code(p)}} {
		first, err := f.checkFactor(t.Context(), f.client, p.id, factor, false)
		f.must(err)
		second, err := f.checkFactor(t.Context(), f.client, p.id, factor, false)
		f.must(err)
		use := func(p proof) error {
			return pgx.BeginFunc(t.Context(), f.Pool, func(tx pgx.Tx) error { return p.use(t.Context(), tx) })
		}
		f.wantErr(use(first), nil, first.method)
		f.wantErr(use(second), errFactorUsed, second.method+" again")
	}
}

// The transaction decides, not the comparison before it: here the code is used in between.
func TestAFactorThatWasUsedMeanwhileIsRefused(t *testing.T) {
	f := setup(t)
	p := f.person(Owner, true)
	_, session := f.pending(p)
	code := f.code(p)
	// The operation has read the last accepted step before it counts the code, and uses the code in a
	// later transaction. So a change that is made together with the count is in between.
	f.exec(`CREATE FUNCTION use_meanwhile() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	          UPDATE staff_users SET last_used_step = extract(epoch FROM now())::bigint / 30 + 1 WHERE id = NEW.id; RETURN NULL; END $$`)
	f.exec(`CREATE TRIGGER use_meanwhile AFTER UPDATE OF failed_codes ON staff_users
	          FOR EACH ROW WHEN (NEW.failed_codes > OLD.failed_codes) EXECUTE FUNCTION use_meanwhile()`)
	_, _, err := f.CompleteLogin(t.Context(), f.client, session, SecondFactor{Code: code})
	f.wantErr(err, problem.InvalidCredentials, "a code that was used meanwhile")
	f.want(f.one("SELECT count(*) FROM staff_sessions WHERE mfa_verified_at IS NOT NULL"), "0", "complete sessions")
	f.want(f.one("SELECT count(*) FROM security_events WHERE kind = 'mfa_failed'"), "1", "events")
}

func TestSessionsEnd(t *testing.T) {
	f := setup(t)
	p := f.person(Readonly, true)
	alive := func(token string) bool {
		_, _, err := f.FindSession(t.Context(), token)
		if err != nil && !errors.Is(err, problem.Unauthenticated) {
			t.Fatal(err)
		}
		return err == nil
	}
	f.want(alive(""), false, "no token")
	f.want(alive(crypto.NewToken()), false, "unknown token")

	for _, c := range []struct {
		what    string
		pending bool
		change  string
		alive   bool
	}{
		{"pending for 9 minutes", true, "UPDATE staff_sessions SET created_at = now() - interval '9 minutes' WHERE id = $1", true},
		{"pending for 10 minutes", true, "UPDATE staff_sessions SET created_at = now() - interval '10 minutes' WHERE id = $1", false},
		{"complete for 10 minutes", false, "UPDATE staff_sessions SET created_at = now() - interval '10 minutes' WHERE id = $1", true},
		{"idle for 29 minutes", false, "UPDATE staff_sessions SET last_seen_at = now() - interval '29 minutes' WHERE id = $1", true},
		{"idle for 30 minutes", false, "UPDATE staff_sessions SET last_seen_at = now() - interval '30 minutes' WHERE id = $1", false},
		{"past the absolute limit", false, "UPDATE staff_sessions SET expires_at = now() WHERE id = $1", false},
		{"revoked", false, "UPDATE staff_sessions SET revoked_at = now() WHERE id = $1", false},
		{"of a disabled user", false, "UPDATE staff_users SET status = 'disabled' WHERE id = (SELECT staff_user_id FROM staff_sessions WHERE id = $1)", false},
	} {
		start := f.login
		if c.pending {
			start = f.pending
		}
		f.free(p)
		token, session := start(p)
		f.exec(c.change, session.ID)
		f.want(alive(token), c.alive, c.what)
	}
}

func TestAVisitIsNotedOnceAMinute(t *testing.T) {
	f := setup(t)
	token, session := f.login(f.person(Readonly, true))
	seen := func() string { return f.one("SELECT last_seen_at FROM staff_sessions WHERE id = $1", session.ID) }
	at := seen()
	f.find(token, true)
	f.want(seen(), at, "a visit within the minute")
	f.exec("UPDATE staff_sessions SET last_seen_at = now() - interval '61 seconds' WHERE id = $1", session.ID)
	f.find(token, true)
	f.want(f.one("SELECT last_seen_at > now() - interval '30 seconds' FROM staff_sessions WHERE id = $1", session.ID), "true", "a visit after a minute")
	f.want(f.one("SELECT expires_at = created_at + interval '12 hours' FROM staff_sessions WHERE id = $1", session.ID), "true", "the absolute limit does not move")
}

func TestManyWrongCodesEndTheLoginAndThenLockTheFactor(t *testing.T) {
	f := setup(t)
	p := f.person(Owner, true)
	full, _ := f.login(p)
	try := func(factor SecondFactor) error {
		f.free(p)
		_, session := f.pending(p)
		_, _, err := f.CompleteLogin(t.Context(), f.client, session, factor)
		f.wantErr(err, problem.InvalidCredentials, "a wrong code")
		return err
	}
	open := func() string {
		return f.one("SELECT count(*) FROM staff_sessions WHERE revoked_at IS NULL AND mfa_verified_at IS NULL")
	}
	for i := range 9 {
		_ = try([]SecondFactor{{Code: wrongCode(p)}, {RecoveryCode: "aaaa-bbbb-cccc-dddd"}}[i%2])
	}
	f.want(open(), "9", "sessions that wait after 9 wrong codes")
	f.want(f.alertCount("codes_failed"), 0.0, "alerts after 9")
	_ = try(SecondFactor{Code: wrongCode(p)})
	f.want(open(), "0", "sessions that wait after 10")
	f.want(f.alertCount("codes_failed"), 1.0, "alerts after 10")
	_ = try(SecondFactor{Code: wrongCode(p)})
	f.want(open(), "0", "sessions that wait after 11")

	// A right code starts the count again.
	f.free(p)
	f.login(p)
	f.want(f.one("SELECT failed_codes FROM staff_users"), "0", "wrong codes after a login")

	// Many at once cannot try more than the count allows, and there is one alert.
	f.exec("UPDATE staff_users SET failed_codes = 45")
	var sessions []Session
	for range 12 {
		f.free(p)
		_, session := f.pending(p)
		sessions = append(sessions, session)
	}
	f.free(p)
	var wait sync.WaitGroup
	for _, session := range sessions {
		wait.Go(func() {
			// Below the throttle, which would let only a few through.
			_, err := f.checkFactor(t.Context(), f.client, session.User.ID, SecondFactor{Code: wrongCode(p)}, false)
			f.wantErr(err, problem.InvalidCredentials, "a wrong code")
		})
	}
	wait.Wait()
	f.want(f.one("SELECT failed_codes FROM staff_users"), "50", "counted codes")
	f.want(f.alertCount("codes_locked"), 1.0, "alerts after 50")
	f.want(f.alertCount("codes_failed"), 1.0, "alerts after 10")

	// Now the right code and a recovery code are refused as well.
	_ = try(SecondFactor{Code: f.code(p)})
	f.want(f.alertCount("codes_locked"), 1.0, "alerts after more")
	f.find(full, true) // whoever has passed the factor goes on

	next, err := f.operator.ResetPassword(t.Context(), p.email)
	f.must(err)
	f.free(p)
	token, _, err := f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: next})
	f.must(err)
	if _, _, err := f.CompleteLogin(t.Context(), f.client, f.find(token, false), SecondFactor{Code: f.code(p)}); err != nil {
		t.Errorf("after the reset: %v", err)
	}
}

func TestTheSecondFactorIsThrottled(t *testing.T) {
	f := setup(t)
	p := f.person(Owner, true)
	_, session := f.pending(p)
	var last error
	for range 7 {
		_, _, last = f.CompleteLogin(t.Context(), f.client, session, SecondFactor{Code: wrongCode(p)})
	}
	if refusal := (*problem.Error)(nil); !errors.As(last, &refusal) || refusal.Code != "rate_limited" {
		t.Errorf("got %v", last)
	}
	if n := f.one("SELECT failed_codes FROM staff_users"); n != "5" && n != "6" {
		t.Errorf("%s codes were compared", n)
	}
}

// oldHash is the hash of oldPassword with parameters that were never in use. A login renews it.
const (
	oldPassword = "dev-only-old-password"
	oldHash     = "$argon2id$v=19$m=1024,t=1,p=1$ZGV2LW9ubHktc2FsdC0xNg$X4BqC06KhWmreh2IZkXb3Caler/gv1Xl6+o0EuRD6Co"
)

func TestALoginRenewsAnOldHash(t *testing.T) {
	f := setup(t)
	p := f.person(Support, true)
	f.exec("UPDATE staff_users SET password_hash = $1", oldHash)
	for range 2 {
		_, _, err := f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: oldPassword})
		f.must(err)
		f.want(f.one("SELECT password_hash LIKE '$argon2id$v=19$m=47104,%' FROM staff_users"), "true", "renewed")
	}
}

// A password that was right before the transaction must still be the password in it.
func TestAPasswordThatChangesMeanwhileIsNoLongerProof(t *testing.T) {
	f := setup(t)
	newHash, err := f.Passwords.Hash(t.Context(), "dev-only-after-the-reset")
	f.must(err)
	const (
		reset     = "WITH r AS (UPDATE staff_sessions SET revoked_at = now() WHERE staff_user_id = $1) UPDATE staff_users SET password_hash = $2 WHERE id = $1"
		disable   = "UPDATE staff_users SET status = 'disabled' WHERE id = $1 AND $2 <> ''"
		onlyReset = "UPDATE staff_users SET password_hash = $2 WHERE id = $1" // the check of the session must not be what refuses
	)
	login := func(p *person, _ Session) error {
		token, _, err := f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: oldPassword})
		if token != "" {
			t.Error("a token was returned")
		}
		return err
	}
	recoveryCodes := func(_ *person, s Session) error {
		_, err := f.CreateRecoveryCodes(t.Context(), f.client, s, nil, Reauthentication{CurrentPassword: oldPassword})
		return err
	}
	changePassword := func(_ *person, s Session) error {
		_, err := f.ChangePassword(t.Context(), f.client, s, oldPassword, "dev-only-chosen-by-a-thief")
		return err
	}
	for _, c := range []struct {
		what   string
		run    func(*person, Session) error
		change string
		want   error
	}{
		{"login and reset", login, reset, problem.InvalidCredentials},
		{"login and disable", login, disable, problem.InvalidCredentials},
		{"recovery codes and reset", recoveryCodes, reset, problem.Unauthenticated},
		{"recovery codes and another password", recoveryCodes, onlyReset, problem.InvalidCredentials},
		{"recovery codes and disable", recoveryCodes, disable, problem.Unauthenticated},
		{"password change and reset", changePassword, reset, problem.Unauthenticated},
		{"password change and another password", changePassword, onlyReset, problem.InvalidCredentials},
	} {
		p := f.person(Owner, true)
		_, session := f.login(p)
		f.exec("UPDATE staff_users SET password_hash = $2 WHERE id = $1", p.id, oldHash)
		before := f.one("SELECT count(*) FROM staff_sessions WHERE staff_user_id = $1", p.id)
		err := f.whileLocked(p.id, func() error { return c.run(p, session) }, c.change, p.id, newHash)
		f.wantErr(err, c.want, c.what)
		f.want(f.one("SELECT count(*) FROM staff_sessions WHERE staff_user_id = $1", p.id), before, c.what+": sessions")
		f.want(f.one("SELECT count(*) FROM staff_recovery_codes"), "0", c.what+": recovery codes")
		if c.change != disable {
			f.want(f.one("SELECT password_hash FROM staff_users WHERE id = $1", p.id), newHash, c.what+": the password")
		}
		f.want(f.audited(p.id), "null", c.what+": audit")
	}
}

func TestChangePassword(t *testing.T) {
	f := setup(t)
	p := f.person(Catalog, true)
	other, _ := f.login(p)
	token, session := f.login(p)
	const next = "dev-only-second-password"
	for _, bad := range []string{"dev-only-11", strings.Repeat("ß", 129)} {
		if _, err := f.ChangePassword(t.Context(), f.client, session, password, bad); !errors.Is(err, problem.Invalid("", "")) {
			t.Errorf("%d bytes: %v", len(bad), err)
		}
	}
	if _, err := f.ChangePassword(t.Context(), f.client, session, "dev-only-wrong-password", next); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the wrong password: %v", err)
	}
	newToken, err := f.ChangePassword(t.Context(), f.client, session, password, next)
	f.must(err)
	for _, old := range []string{token, other} {
		if _, _, err := f.FindSession(t.Context(), old); !errors.Is(err, problem.Unauthenticated) {
			t.Errorf("an old token: %v", err)
		}
	}
	f.want(f.find(newToken, true).ID, session.ID, "session")
	if _, _, err := f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: password}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the old password: %v", err)
	}
	if _, _, err := f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: next}); err != nil {
		t.Errorf("the new password: %v", err)
	}
	f.want(f.audited(p.id), "staff password_changed", "audit")
	f.mustNotLeak(next, password)
	// The token of the request was replaced: a second change with it is refused.
	if _, err := f.ChangePassword(t.Context(), f.client, session, next, password); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("a change with the replaced token: %v", err)
	}
}

func TestRecoveryCodesNeedTheCallerAgain(t *testing.T) {
	f := setup(t)
	p := f.person(Support, true)
	token, session := f.login(p)
	create := func(in Reauthentication) ([]string, error) {
		f.free(p)
		return f.CreateRecoveryCodes(t.Context(), f.client, session, nil, in)
	}
	if _, err := create(Reauthentication{CurrentPassword: "dev-only-wrong-password"}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the wrong password: %v", err)
	}
	first, err := create(Reauthentication{CurrentPassword: password})
	f.must(err)

	f.exec("UPDATE staff_sessions SET mfa_verified_at = now() - interval '11 minutes'")
	session = f.find(token, true)
	if _, err := create(Reauthentication{CurrentPassword: password}); !errors.Is(err, problem.Invalid("", "")) {
		t.Errorf("a password alone after 11 minutes: %v", err)
	}
	if _, err := create(Reauthentication{CurrentPassword: password, Code: wrongCode(p)}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the wrong code: %v", err)
	}
	if _, err := create(Reauthentication{CurrentPassword: "dev-only-wrong-password", Code: f.code(p)}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the wrong password with a code: %v", err)
	}
	second, err := create(Reauthentication{CurrentPassword: password, Code: f.code(p)})
	f.must(err)
	if _, err := create(Reauthentication{CurrentPassword: password, RecoveryCode: first[0]}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("a code of the set before: %v", err)
	}
	if _, err = create(Reauthentication{CurrentPassword: password, RecoveryCode: second[0]}); err != nil {
		t.Errorf("a code of the present set: %v", err)
	}
	f.want(f.one("SELECT count(*) FROM staff_recovery_codes"), "10", "stored codes")
	f.want(f.audited(p.id), "staff recovery_codes_created, staff recovery_codes_created, staff recovery_code_used, staff recovery_codes_created", "audit")
}

func TestOwnSessions(t *testing.T) {
	f := setup(t)
	p, other := f.person(Support, true), f.person(Support, true)
	_, foreign := f.login(other)
	_, first := f.login(p)
	oldToken, second := f.login(p)
	f.pending(p)
	page := webapi.Page{Limit: 2, Before: uuid.Max}
	list, err := f.ListSessions(t.Context(), first, page)
	f.must(err)
	if len(list.Data) != 2 || list.NextCursor == nil || *list.Data[0].IP != "192.0.2.7" || *list.Data[0].UserAgent != "test" || list.Data[0].Current {
		t.Errorf("got %+v", list)
	}
	page.Before = list.Data[1].ID
	list, err = f.ListSessions(t.Context(), first, page)
	f.must(err)
	if len(list.Data) != 1 || list.NextCursor != nil || list.Data[0].ID != first.ID || !list.Data[0].Current {
		t.Errorf("got %+v", list)
	}

	f.wantErr(f.RevokeSession(t.Context(), f.client, first, foreign.ID), problem.NotFound, "the session of somebody else")
	f.must(f.RevokeSession(t.Context(), f.client, first, second.ID))
	f.wantErr(f.RevokeSession(t.Context(), f.client, first, second.ID), problem.NotFound, "a revoked session")
	if _, _, err := f.FindSession(t.Context(), oldToken); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the revoked session: %v", err)
	}
	f.want(f.one("SELECT after->>'session_id' FROM audit_logs WHERE action = 'staff_user.session_revoked'"), second.ID.String(), "audit")
	f.want(f.one("SELECT detail->>'cause' FROM security_events WHERE kind = 'session_revoked'"), "user", "event")

	f.must(f.Logout(t.Context(), f.client, first))
	// A request that was under way when its session ended changes nothing.
	f.wantErr(f.RevokeSession(t.Context(), f.client, first, first.ID), problem.Unauthenticated, "after the logout")
	if err := pgx.BeginFunc(t.Context(), f.Pool, func(tx pgx.Tx) error { return first.Hold(t.Context(), tx) }); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("Hold after the logout: %v", err)
	}
	f.want(f.one("SELECT revoked_at IS NULL FROM staff_sessions WHERE id = $1", foreign.ID), "true", "the session of somebody else goes on")
}

func TestDeleteExpired(t *testing.T) {
	f := setup(t)
	p := f.person(Support, true)
	f.exec(`INSERT INTO staff_sessions (id, staff_user_id, token_hash, expires_at, revoked_at) VALUES
		(gen_random_uuid(), $1, 'a', now() - interval '31 days', NULL),
		(gen_random_uuid(), $1, 'b', now() - interval '30 days', now() - interval '31 days'),
		(gen_random_uuid(), $1, 'c', now() - interval '29 days', NULL),
		(gen_random_uuid(), $1, 'd', now() + interval '1 hour', now() - interval '31 days'),
		(gen_random_uuid(), $1, 'e', now() + interval '1 hour', now()),
		(gen_random_uuid(), $1, 'f', now() + interval '1 hour', NULL)`, p.id)
	for _, want := range []int64{2, 1, 0} {
		n, err := DeleteExpired(t.Context(), f.Pool, 2)
		f.must(err)
		f.want(n, want, "deleted")
	}
	f.want(f.one("SELECT string_agg(convert_from(token_hash, 'UTF8'), '' ORDER BY token_hash) FROM staff_sessions"), "cef", "kept")
}
