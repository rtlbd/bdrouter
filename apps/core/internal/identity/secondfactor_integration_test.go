//go:build integration

package identity

import (
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
)

func TestTheSecondFactorFromEnrolmentToRemoval(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	otherToken, _ := e.login(u)
	oldToken, session := e.login(u)

	if _, err := e.CreateRecoveryCodes(ctx, client(), session, nil, Reauthentication{CurrentPassword: password}); !errors.Is(err, problem.Conflict) {
		t.Errorf("recovery codes without a factor: %v", err)
	}
	if _, err := e.VerifyTOTP(ctx, client(), session, "123456"); !errors.Is(err, problem.Conflict) {
		t.Errorf("a confirmation without a factor: %v", err)
	}
	if _, err := e.EnrollTOTP(ctx, client(), session, nil, wrongSecret); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("an enrolment with a wrong password: %v", err)
	}
	first, err := e.EnrollTOTP(ctx, client(), session, nil, password)
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.EnrollTOTP(ctx, client(), session, nil, password) // replaces the first
	if err != nil || first.Secret == second.Secret || !strings.HasPrefix(second.OtpauthURI, "otpauth://totp/BDRouter:dev-only-") {
		t.Fatalf("got %+v, %v", second, err)
	}
	if e.read(u.ID).MFAEnabled || e.audited(u.ID) != "" {
		t.Error("a factor counts before its confirmation")
	}
	sealed := one[[]byte](e, "SELECT secret_encrypted FROM user_mfa_factors")
	secret, _, err := e.totp.Open(sealed, u.ID.String())
	if text, _ := crypto.TOTPText(secret, "", ""); err != nil || text != second.Secret || strings.Contains(string(sealed), string(secret)) {
		t.Errorf("stored %x, %v", sealed, err)
	}
	phone := authenticator{e, u.ID, secret}

	if _, err := e.VerifyTOTP(ctx, client(), session, phone.wrong()); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("a wrong first code: %v", err)
	}
	if got := e.events(u.ID); got != `mfa_failed {"method": "password"}`+"\n"+`mfa_failed {"method": "totp"}` {
		t.Errorf("events %s", got)
	}
	code := phone.code()
	token, err := e.VerifyTOTP(ctx, client(), session, code)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.audited(u.ID); got != "user.totp_enrolled" {
		t.Errorf("audit log %s", got)
	}
	if _, _, err := e.FindSession(ctx, oldToken); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the token of before the confirmation: %v", err)
	}
	if _, complete, err := e.FindSession(ctx, token); !complete || err != nil {
		t.Errorf("the session itself: %v, %v", complete, err)
	}
	if _, complete, err := e.FindSession(ctx, otherToken); complete || err != nil {
		t.Errorf("the other session: %v, %v", complete, err)
	}
	session = e.session(token)
	if _, err := e.EnrollTOTP(ctx, client(), session, nil, password); !errors.Is(err, problem.Conflict) {
		t.Errorf("another enrolment: %v", err)
	}

	// The login needs the factor now. The code of the confirmation was used.
	pending, answer, err := e.Login(ctx, client(), Credentials{Email: u.Email, Password: password})
	if err != nil || !answer.MFARequired || answer.User != nil {
		t.Fatalf("login: %+v, %v", answer, err)
	}
	if _, _, err := e.CompleteLogin(ctx, client(), e.session(pending), SecondFactor{Code: code}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the code of before: %v", err)
	}
	if got := e.events(u.ID); got != `mfa_failed {"method": "totp"}` {
		t.Errorf("events %s", got)
	}
	complete, user, err := e.CompleteLogin(ctx, client(), e.session(pending), SecondFactor{Code: phone.code()})
	if err != nil || user.ID != u.ID || complete == pending {
		t.Fatalf("got %+v, %v", user, err)
	}
	if _, _, err := e.FindSession(ctx, pending); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the token of the pending session: %v", err)
	}
	if n := one[int](e, "SELECT failed_codes FROM user_mfa_factors"); n != 0 {
		t.Errorf("%d failed codes after a success", n)
	}

	codes, err := e.CreateRecoveryCodes(ctx, client(), session, nil, Reauthentication{CurrentPassword: password})
	if err != nil || len(codes) != 10 {
		t.Fatalf("got %d codes, %v", len(codes), err)
	}
	pending, _, _ = e.Login(ctx, client(), Credentials{Email: u.Email, Password: password})
	if _, _, err := e.CompleteLogin(ctx, client(), e.session(pending), SecondFactor{RecoveryCode: strings.ToUpper(codes[3])}); err != nil {
		t.Errorf("a recovery code: %v", err)
	}
	pending, _, _ = e.Login(ctx, client(), Credentials{Email: u.Email, Password: password})
	if _, _, err := e.CompleteLogin(ctx, client(), e.session(pending), SecondFactor{RecoveryCode: codes[3]}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("a recovery code for the second time: %v", err)
	}
	if got := e.audited(u.ID); got != "user.totp_enrolled\nuser.recovery_codes_created\nuser.recovery_code_used" {
		t.Errorf("audit log %s", got)
	}
	again, err := e.CreateRecoveryCodes(ctx, client(), session, nil, Reauthentication{CurrentPassword: password})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.CompleteLogin(ctx, client(), e.session(pending), SecondFactor{RecoveryCode: codes[4]}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("a code of the older set: %v", err)
	}
	if _, _, err := e.CompleteLogin(ctx, client(), e.session(pending), SecondFactor{RecoveryCode: again[4]}); err != nil {
		t.Errorf("a code of the new set: %v", err)
	}

	renewed, err := e.RemoveTOTP(ctx, client(), session, Reauthentication{CurrentPassword: password})
	if err != nil || renewed == "" {
		t.Fatalf("removal: %q, %v", renewed, err)
	}
	if got := e.session(renewed); got.User.MFAEnabled || got.MFAVerifiedAt != nil {
		t.Errorf("after the removal: %+v", got)
	}
	if n := one[int](e, "SELECT (SELECT count(*) FROM user_mfa_factors) + (SELECT count(*) FROM user_recovery_codes)"); n != 0 {
		t.Errorf("%d rows stayed", n)
	}
	e.noMail()
}

// Without a factor the removal changes nothing, not even the session, and asks for nothing.
func TestRemovingNoFactorChangesNothing(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	token, session := e.login(u)
	if _, err := e.EnrollTOTP(ctx, client(), session, nil, password); err != nil { // not confirmed, so there is none
		t.Fatal(err)
	}
	for range 2 {
		if renewed, err := e.RemoveTOTP(ctx, client(), session, Reauthentication{CurrentPassword: wrongSecret}); renewed != "" || err != nil {
			t.Errorf("got %q, %v", renewed, err)
		}
	}
	e.session(token)
	if e.audited(u.ID) != "" || e.events(u.ID) != "" {
		t.Error("something was recorded")
	}
}

// A session that never passed the factor must not become a full one because the factor goes: whoever stole
// its cookie would be back.
func TestRemovingTheFactorEndsTheSessionsThatWaitedForIt(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	stolen, old := e.login(u)
	e.exec("UPDATE sessions SET created_at = now() - interval '5 days' WHERE id = $1", old.ID)
	passedToken, other := e.login(u)
	_, session := e.login(u)
	e.factor(u.ID)
	e.passed(&other, time.Hour)
	e.passed(&session, time.Minute)
	if _, _, err := e.FindSession(ctx, stolen); !errors.Is(err, problem.Unauthenticated) {
		t.Fatalf("the old session waits for more than ten minutes: %v", err)
	}
	if _, err := e.RemoveTOTP(ctx, client(), session, Reauthentication{CurrentPassword: password}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.FindSession(ctx, stolen); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the old session came back: %v", err)
	}
	if _, complete, err := e.FindSession(ctx, passedToken); !complete || err != nil {
		t.Errorf("the session that had passed: %v, %v", complete, err)
	}
}

func TestTenWrongCodesEndTheSessionsThatWait(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	full, session := e.login(u)
	phone := e.factor(u.ID)
	e.passed(&session, time.Hour)
	recovery := e.recoveryCodes(u.ID)
	guess := func(pending Session, f SecondFactor) error {
		e.succeeded(ctx, ratelimit.SecondFactor, u.ID.String()) // the waits have their own test
		_, _, err := e.CompleteLogin(ctx, client(), pending, f)
		return err
	}
	pendingToken, pending := e.login(u)
	for i := range 9 {
		wrong := SecondFactor{Code: phone.wrong()}
		if i%2 == 1 { // both kinds count together
			wrong = SecondFactor{RecoveryCode: "aaaa-aaaa-aaaa-aaaa"}
		}
		if err := guess(pending, wrong); !errors.Is(err, problem.InvalidCredentials) {
			t.Fatalf("%d: %v", i, err)
		}
	}
	e.session(pendingToken)
	e.noMail()
	e.events(u.ID)
	if err := guess(pending, SecondFactor{Code: phone.wrong()}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the tenth: %v", err)
	}
	if _, _, err := e.FindSession(ctx, pendingToken); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the pending session after ten: %v", err)
	}
	e.session(full)
	if m := e.mail(u.Email); m.Subject != "Somebody may know your password" {
		t.Errorf("subject %q", m.Subject)
	}
	if got := e.events(u.ID); got != `mfa_failed {"method": "totp"}`+"\n"+`session_revoked {"cause": "wrong_codes"}` {
		t.Errorf("events %s", got)
	}

	// From here on one wrong code is enough, and there is no second email. The right code still works.
	againToken, again := e.login(u)
	if err := guess(again, SecondFactor{RecoveryCode: "aaaa-aaaa-aaaa-aaaa"}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the eleventh: %v", err)
	}
	if _, _, err := e.FindSession(ctx, againToken); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the next pending session: %v", err)
	}
	// Even a right code does not save a session that was revoked meanwhile.
	if err := guess(again, SecondFactor{Code: phone.code()}); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("a right code in a revoked session: %v", err)
	}
	_, last := e.login(u)
	if err := guess(last, SecondFactor{RecoveryCode: recovery[0]}); err != nil {
		t.Errorf("the owner: %v", err)
	}
	if n := one[int](e, "SELECT failed_codes FROM user_mfa_factors"); n != 0 {
		t.Errorf("%d failed codes after a success", n)
	}
	e.noMail()
}

// Tries at the same moment are all counted: the count is raised before the comparison.
func TestWrongCodesAtTheSameTimeAreAllCounted(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	_, pending := e.login(u)
	phone := e.factor(u.ID)
	wrong := phone.wrong()
	const tries = 25
	results := make(chan error)
	for range tries {
		go func() { _, err := e.checkCode(ctx, client(), pending.User, SecondFactor{Code: wrong}); results <- err }()
	}
	for range tries {
		if err := <-results; !errors.Is(err, problem.InvalidCredentials) {
			t.Error(err)
		}
	}
	if n := one[int](e, "SELECT failed_codes FROM user_mfa_factors"); n != tries {
		t.Errorf("%d of %d counted", n, tries)
	}
	e.mail(u.Email)
	e.noMail() // exactly one
}

// The same code in several logins at once completes one of them.
func TestACodeWorksOnceAlsoAtTheSameTime(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	for _, kind := range []string{"totp", "recovery_code"} {
		u := e.user(true)
		phone := e.factor(u.ID)
		factor := SecondFactor{RecoveryCode: e.recoveryCodes(u.ID)[0]}
		if kind == "totp" {
			factor = SecondFactor{Code: phone.code()}
		}
		const logins = 4
		var checked [logins]*goodCode
		var sessions [logins]Session
		for i := range logins { // all of them get past the comparison, which is the race
			_, sessions[i] = e.login(u)
			var err error
			if checked[i], err = e.checkCode(ctx, client(), u, factor); err != nil {
				t.Fatal(err)
			}
		}
		results := make(chan error)
		for i := range logins {
			go func() {
				results <- e.withCode(ctx, client(), u.ID, checked[i], func(tx pgx.Tx) error {
					if err := checked[i].use(ctx, tx); err != nil {
						return err
					}
					_, err := e.renew(ctx, tx, sessions[i], passedFactor)
					return err
				})
			}()
		}
		worked := 0
		for range logins {
			if err := <-results; err == nil {
				worked++
			} else if !errors.Is(err, problem.InvalidCredentials) {
				t.Error(err)
			}
		}
		if n := one[int](e, "SELECT count(*) FROM sessions WHERE user_id = $1 AND mfa_verified_at IS NOT NULL", u.ID); worked != 1 || n != 1 {
			t.Errorf("%s: it worked %d times and completed %d sessions", kind, worked, n)
		}
		if got := e.events(u.ID); strings.Count(got, `mfa_failed {"method": "`+kind+`"}`) != logins-1 {
			t.Errorf("%s: events %s", kind, got)
		}
	}
}

func TestTheSecondFactorIsThrottled(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	phone := e.factor(u.ID)
	_, pending := e.login(u)
	for range 5 {
		if _, _, err := e.CompleteLogin(ctx, client(), pending, SecondFactor{Code: phone.wrong()}); !errors.Is(err, problem.InvalidCredentials) {
			t.Fatal(err)
		}
	}
	_, another := e.login(u) // a new login does not begin the count anew
	if _, _, err := e.CompleteLogin(ctx, client(), another, SecondFactor{Code: phone.code()}); !errors.Is(err, problem.Throttled(0)) {
		t.Errorf("the sixth: %v", err)
	}
}

func TestReauthenticate(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	validation := func(field string) func(error) bool {
		return func(err error) bool {
			var p *problem.Error
			return errors.As(err, &p) && p.Code == "validation_failed" && len(p.Details.Errors) == 1 && p.Details.Errors[0].Field == field
		}
	}
	invalid := func(err error) bool { return errors.Is(err, problem.InvalidCredentials) }
	good := func(err error) bool { return err == nil }
	const code, wrong = "a code", "a wrong code"
	for _, c := range []struct {
		name   string
		factor bool
		ago    time.Duration // since the last code of the session
		r      Reauthentication
		want   func(error) bool
		renews bool
	}{
		{"password", false, 0, Reauthentication{CurrentPassword: password}, good, false},
		{"wrong password", false, 0, Reauthentication{CurrentPassword: wrongSecret}, invalid, false},
		{"no password", false, 0, Reauthentication{}, validation("current_password"), false},
		{"a recent code", true, 9 * time.Minute, Reauthentication{CurrentPassword: password}, good, false},
		{"a recent code is enough", true, 9 * time.Minute, Reauthentication{CurrentPassword: password, Code: wrong}, good, false},
		{"an old code", true, 11 * time.Minute, Reauthentication{CurrentPassword: password}, validation("code"), false},
		{"a new code", true, 11 * time.Minute, Reauthentication{CurrentPassword: password, Code: code}, good, true},
		{"a wrong code", true, 11 * time.Minute, Reauthentication{CurrentPassword: password, Code: wrong}, invalid, false},
		{"a code with a wrong password", true, 11 * time.Minute, Reauthentication{CurrentPassword: wrongSecret, Code: code}, invalid, false},
		{"letters", true, 11 * time.Minute, Reauthentication{CurrentPassword: password, Code: "abcdef"}, validation("code"), false},
		{"a recovery code", true, 11 * time.Minute, Reauthentication{CurrentPassword: password, RecoveryCode: "x"}, validation("recovery_code"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := e.user(true)
			_, session := e.login(u)
			if c.factor {
				phone := e.factor(u.ID)
				e.passed(&session, c.ago)
				switch c.r.Code {
				case code:
					c.r.Code = phone.code()
				case wrong:
					c.r.Code = phone.wrong()
				}
			}
			proof, err := e.Reauthenticate(ctx, client(), session, c.r)
			if !c.want(err) {
				t.Fatalf("got %v", err)
			}
			if err != nil {
				return
			}
			hold := func() error {
				return pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error { return proof.Hold(ctx, tx) })
			}
			if err := hold(); err != nil {
				t.Fatal(err)
			}
			at := one[*time.Time](e, "SELECT mfa_verified_at FROM sessions WHERE id = $1", session.ID)
			if renewed := at != nil && time.Since(*at) < time.Minute; renewed != c.renews {
				t.Errorf("renewed %v", renewed)
			}
			// The code is used up with the change; without one the proof depends on the password alone.
			if err := hold(); (err != nil) != c.renews || (err != nil && !errors.Is(err, problem.InvalidCredentials)) {
				t.Errorf("a second use: %v", err)
			}
			e.exec("UPDATE sessions SET revoked_at = now() WHERE id = $1", session.ID)
			if c.renews {
				return
			}
			if err := hold(); !errors.Is(err, problem.Unauthenticated) {
				t.Errorf("after the session was revoked: %v", err)
			}
		})
	}
}

// Removing the factor and new recovery codes also take a recovery code, which is used up.
func TestARecoveryCodeForWhoeverLostThePhone(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	_, session := e.login(u)
	e.factor(u.ID)
	e.passed(&session, time.Hour)
	code := e.recoveryCodes(u.ID)[0]
	if _, err := e.RemoveTOTP(ctx, client(), session, Reauthentication{CurrentPassword: password}); err == nil {
		t.Error("the password alone removed the factor")
	}
	if _, err := e.RemoveTOTP(ctx, client(), session, Reauthentication{CurrentPassword: password, Code: "123456", RecoveryCode: code}); err == nil {
		t.Error("two codes were accepted")
	}
	codes, err := e.CreateRecoveryCodes(ctx, client(), session, nil, Reauthentication{CurrentPassword: password, RecoveryCode: code})
	if err != nil {
		t.Fatal(err)
	}
	e.passed(&session, time.Hour)
	if _, err := e.RemoveTOTP(ctx, client(), session, Reauthentication{CurrentPassword: password, RecoveryCode: code}); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the code that was used: %v", err)
	}
	if token, err := e.RemoveTOTP(ctx, client(), session, Reauthentication{CurrentPassword: password, RecoveryCode: codes[0]}); err != nil || token == "" {
		t.Errorf("a new code: %v", err)
	}
}

// A login that began before the confirmation of a factor must not end as a full session.
func TestALoginDuringTheConfirmationWaitsForTheFactor(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	_, session := e.login(u)
	enrolled, err := e.EnrollTOTP(ctx, client(), session, nil, password)
	if err != nil || enrolled.Secret == "" {
		t.Fatal(err)
	}
	confirmation, err := e.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = confirmation.Rollback(ctx) }()
	for _, sql := range []string{"SELECT FROM users WHERE id = $1 FOR UPDATE", "UPDATE user_mfa_factors SET confirmed_at = now() WHERE user_id = $1"} {
		if _, err := confirmation.Exec(ctx, sql, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	result := make(chan LoginResult, 1)
	go func() {
		_, answer, err := e.Login(ctx, client(), Credentials{Email: u.Email, Password: password})
		if err != nil {
			t.Error(err)
		}
		result <- answer
	}()
	e.waitForLock()
	if err := confirmation.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if answer := <-result; !answer.MFARequired || answer.User != nil {
		t.Errorf("got %+v", answer)
	}
}

// Nothing that a request brings or gets as a secret is in a log line or in a row, in any form that can be read.
func TestNoSecretIsStoredOrLogged(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	email := newEmail()
	if _, err := e.Register(ctx, client(), nil, Registration{email, password, "A"}); err != nil {
		t.Fatal(err)
	}
	verification := tokenIn(t, e.mail(email))
	if _, err := e.VerifyEmail(ctx, client(), verification, password); err != nil {
		t.Fatal(err)
	}
	id := one[uuid.UUID](e, "SELECT id FROM users")
	token, session := e.login(e.read(id))
	enrolled, err := e.EnrollTOTP(ctx, client(), session, nil, password)
	if err != nil {
		t.Fatal(err)
	}
	secret, _, _ := e.totp.Open(one[[]byte](e, "SELECT secret_encrypted FROM user_mfa_factors"), id.String())
	code := authenticator{e, id, secret}.code()
	renewed, err := e.VerifyTOTP(ctx, client(), session, code)
	if err != nil {
		t.Fatal(err)
	}
	codes, err := e.CreateRecoveryCodes(ctx, client(), e.session(renewed), nil, Reauthentication{CurrentPassword: password})
	if err != nil {
		t.Fatal(err)
	}
	pending, _, _ := e.Login(ctx, client(), Credentials{Email: email, Password: password})
	_, _, _ = e.CompleteLogin(ctx, client(), e.session(pending), SecondFactor{RecoveryCode: "dev-only-guess"})
	_, _, _ = e.Login(ctx, client(), Credentials{Email: email, Password: wrongSecret})
	if _, err := e.ForgotPassword(ctx, client(), email); err != nil {
		t.Fatal(err)
	}
	reset := tokenIn(t, e.mail(email))
	if _, err := e.ResetPassword(ctx, client(), reset, newPassPhr); err != nil {
		t.Fatal(err)
	}

	var all strings.Builder
	all.WriteString(e.logged.String())
	rows, _ := e.owner.Query(ctx, "SELECT format('SELECT coalesce(string_agg(t::text, chr(10)), '''') FROM %I t', tablename) FROM pg_tables WHERE schemaname = 'public'")
	queries, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range queries {
		all.WriteString(one[string](e, query))
	}
	if !strings.Contains(all.String(), email) || !strings.Contains(all.String(), "login_failed") {
		t.Fatal("the search looks in the wrong place")
	}
	secrets := append([]string{password, newPassPhr, wrongSecret, verification, token, enrolled.Secret, string(secret), renewed, pending, reset, "dev-only-guess"}, codes...)
	for i, s := range secrets {
		for form, text := range map[string]string{"plain": s, "bytes": strings.Trim(strconv.QuoteToASCII(s), `"`), "hex": hex.EncodeToString([]byte(s)), "without dashes": crypto.NormalRecoveryCode(s)} {
			if strings.Contains(all.String(), text) {
				t.Errorf("secret %d is stored or logged as %s", i, form)
			}
		}
	}
	// The audit log and the events have no address either.
	for _, table := range []string{"audit_logs", "security_events"} {
		if one[bool](e, "SELECT coalesce(bool_or(t::text LIKE '%@%'), false) FROM "+table+" t") {
			t.Errorf("%s has an email address", table)
		}
	}
	if strings.Contains(e.logged.String(), "@") {
		t.Errorf("the log has an email address: %s", e.logged.String())
	}
}
