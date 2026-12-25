//go:build integration

package identity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
)

// Every login that fails gets the same answer, after a password was computed in every case.
func TestALoginThatFailsTellsNothing(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	good, unverified, suspended, deleted, unusable := e.user(true), e.user(false), e.user(true), e.user(true), e.user(true)
	e.exec("UPDATE users SET status = 'suspended' WHERE id = $1", suspended.ID)
	e.exec("UPDATE users SET status = 'deleted' WHERE id = $1", deleted.ID)
	e.exec("UPDATE users SET password_hash = '!' WHERE id = $1", unusable.ID)
	cases := []struct {
		name            string
		user            User
		email, password string
		reason          string
	}{
		{"unknown address", User{}, newEmail(), password, "unknown_address"},
		{"wrong password", good, good.Email, wrongSecret, "wrong_password"},
		{"suspended", suspended, suspended.Email, password, "not_active"},
		{"deleted", deleted, deleted.Email, password, "not_active"},
		{"not verified", unverified, unverified.Email, password, "not_verified"},
		{"not verified, wrong password", unverified, unverified.Email, wrongSecret, "wrong_password"},
		{"no usable password", unusable, unusable.Email, "!", "wrong_password"},
	}
	for _, c := range cases {
		token, answer, err := e.Login(ctx, client(), Credentials{Email: c.email, Password: c.password})
		if err != ErrLogin || token != "" || answer != (LoginResult{}) { //nolint:errorlint // the very same answer
			t.Errorf("%s: %q %+v %v", c.name, token, answer, err)
		}
		if c.user.ID != uuid.Nil {
			if got := e.events(c.user.ID); got != `login_failed {"reason": "`+c.reason+`"}` {
				t.Errorf("%s: events %s", c.name, got)
			}
		}
	}
	if got := one[string](e, "SELECT concat_ws(' ', kind, actor_type, detail) FROM security_events WHERE actor_id IS NULL"); got != `login_failed user {"reason": "unknown_address"}` {
		t.Errorf("event of an unknown address: %s", got)
	}
	if n := one[int](e, "SELECT count(*) FROM sessions"); n != 0 {
		t.Errorf("%d sessions", n)
	}

	e.Passwords = crypto.NewPasswords(0) // refuses every computation, so the answer shows that one was asked for
	for _, c := range cases {
		if _, _, err := e.Login(ctx, client(), Credentials{Email: c.email, Password: c.password}); !errors.Is(err, problem.Unavailable(0)) {
			t.Errorf("%s: no password was computed: %v", c.name, err)
		}
	}
}

func TestALoginWithoutVerificationWhenTheSettingIsOff(t *testing.T) {
	e := newEnv(t)
	e.verificationRequired(false)
	_, session := e.login(e.user(false))
	if session.User.EmailVerifiedAt != nil {
		t.Error("the address became verified")
	}
}

func TestLoginStoresNoTokenAndRaisesAnOldHash(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	// The hash of the constant password with 8 MiB of memory, less than the current parameters.
	const outdated = "$argon2id$v=19$m=8192,t=1,p=1$ZGV2LW9ubHktc2FsdC0xNg$1WPaGpaaoqQajnM/nMG+/sqXwf98vAhRojIGVdd30KA"
	e.exec("UPDATE users SET password_hash = $2 WHERE id = $1", u.ID, outdated)
	c := client()
	token, _, err := e.Login(ctx, c, Credentials{Email: u.Email, Password: password})
	if err != nil {
		t.Fatal(err)
	}
	if hash := one[string](e, "SELECT password_hash FROM users WHERE id = $1", u.ID); hash == outdated || !strings.Contains(hash, "m=47104") {
		t.Errorf("the hash is %s", hash)
	}
	if got := one[string](e, "SELECT concat_ws(' ', host(ip), user_agent, round(extract(epoch FROM expires_at - created_at) / 86400)) FROM sessions"); got != c.IP.String()+" test 30" {
		t.Errorf("session %s", got)
	}
	if n := one[int](e, "SELECT count(*) FROM sessions s WHERE s::text LIKE '%' || $1 || '%' OR token_hash = convert_to($1, 'UTF8')", token); n != 0 {
		t.Error("the token is in the database")
	}
	if one[*time.Time](e, "SELECT last_login_at FROM users WHERE id = $1", u.ID) == nil {
		t.Error("no last login")
	}
	e.login(u) // with the new hash
}

func TestTheLoginThrottleDoesNotTellWhetherTheAddressIsKnown(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	known := e.user(true)
	for _, email := range []string{known.Email, newEmail()} {
		for i := range 5 {
			if _, _, err := e.Login(ctx, client(), Credentials{Email: email, Password: wrongSecret}); !errors.Is(err, ErrLogin) {
				t.Fatalf("%d: %v", i, err)
			}
		}
		for _, spelling := range []string{email, strings.ToUpper(email), " " + email} {
			if _, _, err := e.Login(ctx, client(), Credentials{Email: spelling, Password: password}); !errors.Is(err, problem.Throttled(0)) {
				t.Errorf("the sixth: %v", err)
			}
		}
	}
	// A login that works begins the count anew.
	e.succeeded(ctx, ratelimit.Login, known.Email)
	for range 3 {
		for range 4 {
			_, _, _ = e.Login(ctx, client(), Credentials{Email: known.Email, Password: wrongSecret})
		}
		e.login(known)
	}
}

// waitForLock returns when a statement of the service waits for a lock.
func (e *env) waitForLock() {
	e.t.Helper()
	for range 1000 {
		if one[bool](e, `SELECT EXISTS (SELECT FROM pg_locks waiting JOIN pg_locks here USING (pid) JOIN pg_database d ON d.oid = here.database
		                               WHERE NOT waiting.granted AND d.datname = current_database())`) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatal("nothing waits")
}

// A password that was right before the transaction is worthless when a reset or a suspension commits in
// between. Each operation is stopped at its first lock, and then the other transaction commits.
func TestAPasswordCountsOnlyWhileItIsThePassword(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	type operation struct {
		name     string
		factor   bool
		verified bool
		run      func(User, Session, string) error
	}
	operations := []operation{
		{"login", false, true, func(u User, _ Session, _ string) error {
			token, _, err := e.Login(ctx, client(), Credentials{Email: u.Email, Password: password})
			if err != nil && token != "" {
				t.Error("a token came with a refusal")
			}
			return err
		}},
		{"verify email", false, false, func(_ User, _ Session, token string) error {
			_, err := e.VerifyEmail(ctx, client(), token, password)
			return err
		}},
		{"change password", false, true, func(_ User, s Session, _ string) error {
			_, err := e.ChangePassword(ctx, client(), s, password, newPassPhr)
			return err
		}},
		{"enroll", false, true, func(_ User, s Session, _ string) error {
			_, err := e.EnrollTOTP(ctx, client(), s, nil, password)
			return err
		}},
		{"remove the factor", true, true, func(_ User, s Session, _ string) error {
			_, err := e.RemoveTOTP(ctx, client(), s, Reauthentication{CurrentPassword: password})
			return err
		}},
		{"recovery codes", true, true, func(_ User, s Session, _ string) error {
			_, err := e.CreateRecoveryCodes(ctx, client(), s, nil, Reauthentication{CurrentPassword: password})
			return err
		}},
		{"a change of another package", false, true, func(_ User, s Session, _ string) error {
			proof, err := e.Reauthenticate(ctx, client(), s, Reauthentication{CurrentPassword: password})
			if err != nil {
				return err
			}
			return pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error { return proof.Hold(ctx, tx) })
		}},
	}
	for _, o := range operations {
		for change, statement := range map[string]string{
			"reset":   "UPDATE users SET password_hash = '!' WHERE id = $1",
			"suspend": "UPDATE users SET status = 'suspended' WHERE id = $1",
			"nothing": "UPDATE users SET display_name = 'B' WHERE id = $1",
		} {
			t.Run(o.name+", "+change, func(t *testing.T) {
				defer func(outer *testing.T) { e.t = outer }(e.t)
				e.t = t
				u := e.user(o.verified)
				session, token := Session{User: u}, ""
				if o.verified {
					_, session = e.login(u)
				} else {
					if _, err := e.ResendVerification(ctx, client(), u.Email); err != nil {
						t.Fatal(err)
					}
					token = tokenIn(t, e.mail(u.Email))
				}
				if o.factor {
					e.factor(u.ID)
					e.passed(&session, time.Minute)
				}
				state := func() string {
					return one[string](e, `SELECT concat_ws(' ', (SELECT count(*) FROM sessions WHERE user_id = $1),
						(SELECT string_agg(encode(token_hash, 'hex'), ',') FROM sessions WHERE user_id = $1), (SELECT count(*) FROM user_mfa_factors WHERE user_id = $1),
						(SELECT count(*) FROM user_recovery_codes WHERE user_id = $1), (SELECT count(*) FROM audit_logs WHERE target_id = $1::uuid::text),
						(SELECT count(*) FROM email_tokens WHERE user_id = $1 AND used_at IS NULL))`, u.ID)
				}
				before := state()

				other, err := e.owner.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = other.Rollback(context.Background()) }()
				if _, err := other.Exec(ctx, statement, u.ID); err != nil {
					t.Fatal(err)
				}
				result := make(chan error, 1)
				go func() { result <- o.run(u, session, token) }()
				e.waitForLock()
				if err := other.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				err = <-result
				if change == "nothing" {
					if err != nil {
						t.Errorf("got %v", err)
					}
					return
				}
				if !errors.Is(err, problem.InvalidCredentials) {
					t.Errorf("got %v", err)
				}
				if after := state(); after != before {
					t.Errorf("before %s, after %s", before, after)
				}
			})
		}
	}
}

func TestFindSession(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	for _, c := range []struct {
		name, change     string
		factor, passed   bool
		valid, completed bool
	}{
		{"new", "", false, false, true, true},
		{"revoked", "UPDATE sessions SET revoked_at = now() WHERE id = $1", false, false, false, false},
		{"over", "UPDATE sessions SET expires_at = now() WHERE id = $1", false, false, false, false},
		{"nearly idle for too long", "UPDATE sessions SET last_seen_at = now() - interval '335 hours' WHERE id = $1", false, false, true, true},
		{"idle for too long", "UPDATE sessions SET last_seen_at = now() - interval '336 hours' WHERE id = $1", false, false, false, false},
		{"suspended user", "UPDATE users SET status = 'suspended' WHERE id = (SELECT user_id FROM sessions WHERE id = $1)", false, false, false, false},
		{"old, no factor", "UPDATE sessions SET created_at = now() - interval '20 days' WHERE id = $1", false, false, true, true},
		{"waits for the factor", "", true, false, true, false},
		{"waited nearly too long", "UPDATE sessions SET created_at = now() - interval '9 minutes 50 seconds' WHERE id = $1", true, false, true, false},
		{"waited too long", "UPDATE sessions SET created_at = now() - interval '10 minutes' WHERE id = $1", true, false, false, false},
		{"passed", "UPDATE sessions SET created_at = now() - interval '20 days' WHERE id = $1", true, true, true, true},
	} {
		u := e.user(true)
		token, session := e.login(u)
		if c.factor {
			e.factor(u.ID)
		}
		if c.passed {
			e.passed(&session, 24*time.Hour)
		}
		if c.change != "" {
			e.exec(c.change, session.ID)
		}
		found, complete, err := e.FindSession(ctx, token)
		if c.valid != (err == nil) || complete != c.completed || (!c.valid && !errors.Is(err, problem.Unauthenticated)) {
			t.Errorf("%s: complete %v, %v", c.name, complete, err)
		}
		if c.valid && (found.ID != session.ID || found.User.ID != u.ID || found.User.MFAEnabled != c.factor || (found.MFAVerifiedAt != nil) != c.passed) {
			t.Errorf("%s: got %+v", c.name, found)
		}
		// The list shows the same sessions as valid.
		list, err := e.ListSessions(ctx, session, webapi.Page{Limit: 10, Before: uuid.Max})
		if err != nil || (len(list.Data) == 1) != c.valid {
			t.Errorf("%s: list %+v, %v", c.name, list, err)
		}
	}
	for _, token := range []string{"", "dev-only-unknown"} {
		if _, _, err := e.FindSession(ctx, token); !errors.Is(err, problem.Unauthenticated) {
			t.Errorf("%q: %v", token, err)
		}
	}
}

func TestAVisitIsNotedAtMostOnceAMinute(t *testing.T) {
	e := newEnv(t)
	token, session := e.login(e.user(true))
	for ago, noted := range map[string]bool{"59 seconds": false, "61 seconds": true} {
		e.exec("UPDATE sessions SET last_seen_at = now() - $2::text::interval WHERE id = $1", session.ID, ago)
		e.session(token)
		if got := one[bool](e, "SELECT last_seen_at > now() - interval '30 seconds' FROM sessions WHERE id = $1", session.ID); got != noted {
			t.Errorf("after %s: noted %v", ago, got)
		}
	}
	if got := one[bool](e, "SELECT expires_at > created_at + interval '30 days' FROM sessions WHERE id = $1", session.ID); got {
		t.Error("a visit moved the absolute limit")
	}
}

func TestSessionsAreListedAndRevokedByTheirUserOnly(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	_, first := e.login(u)
	second, current := e.login(u)
	foreignToken, foreign := e.login(e.user(true))

	list, err := e.ListSessions(ctx, current, webapi.Page{Limit: 1, Before: uuid.Max})
	if err != nil || len(list.Data) != 1 || list.Data[0].ID != current.ID || !list.Data[0].Current || list.NextCursor == nil || *list.Data[0].UserAgent != "test" {
		t.Errorf("page 1: %+v, %v", list, err)
	}
	list, err = e.ListSessions(ctx, current, webapi.Page{Limit: 1, Before: current.ID})
	if err != nil || len(list.Data) != 1 || list.Data[0].ID != first.ID || list.Data[0].Current || list.NextCursor != nil {
		t.Errorf("page 2: %+v, %v", list, err)
	}

	if err := e.RevokeSession(ctx, client(), current, foreign.ID); !errors.Is(err, problem.NotFound) {
		t.Errorf("the session of another user: %v", err)
	}
	e.session(foreignToken)
	for range 2 { // the second time changes nothing
		if err := e.RevokeSession(ctx, client(), current, first.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.events(u.ID); got != `session_revoked {"cause": "user"}` {
		t.Errorf("events %s", got)
	}
	if got := e.audited(u.ID); got != `user.session_revoked {"session_id": "`+first.ID.String()+`"}` {
		t.Errorf("audit log %s", got)
	}

	if err := e.Logout(ctx, client(), current); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.FindSession(ctx, second); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("after the logout: %v", err)
	}
	if e.events(u.ID) != "" || strings.Count(e.audited(u.ID), "\n") != 0 {
		t.Error("a logout is no event")
	}
}

func TestChangePassword(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	other, _ := e.login(u)
	old, session := e.login(u)
	if _, err := e.ChangePassword(ctx, client(), session, wrongSecret, newPassPhr); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("a wrong password: %v", err)
	}
	if got := e.events(u.ID); got != `mfa_failed {"method": "password"}` {
		t.Errorf("events %s", got)
	}
	token, err := e.ChangePassword(ctx, client(), session, password, newPassPhr)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.session(token); got.ID != session.ID {
		t.Error("the session became another one")
	}
	for name, token := range map[string]string{"the old token": old, "the other session": other} {
		if _, _, err := e.FindSession(ctx, token); !errors.Is(err, problem.Unauthenticated) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := e.Login(ctx, client(), Credentials{Email: u.Email, Password: newPassPhr}); err != nil {
		t.Error(err)
	}
	if got := e.audited(u.ID); got != "user.password_changed" {
		t.Errorf("audit log %s", got)
	}
	// The request with the token that was replaced comes too late.
	if _, err := e.ChangePassword(ctx, client(), session, newPassPhr, password); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the token of before: %v", err)
	}
}

// A stolen session must not be a way to guess the password.
func TestAskingForThePasswordAgainIsThrottled(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	_, session := e.login(e.user(true))
	for range 5 {
		if _, err := e.Reauthenticate(ctx, client(), session, Reauthentication{CurrentPassword: wrongSecret}); !errors.Is(err, problem.InvalidCredentials) {
			t.Fatal(err)
		}
	}
	for name, ask := range map[string]func() error{
		"reauthenticate": func() error {
			_, err := e.Reauthenticate(ctx, client(), session, Reauthentication{CurrentPassword: password})
			return err
		},
		"change": func() error { _, err := e.ChangePassword(ctx, client(), session, password, newPassPhr); return err },
		"enroll": func() error { _, err := e.EnrollTOTP(ctx, client(), session, nil, password); return err },
	} {
		if err := ask(); !errors.Is(err, problem.Throttled(0)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The right password begins the count anew, so that ordinary work is never slowed down.
	e.succeeded(ctx, ratelimit.SecondFactor, session.User.ID.String())
	for range 8 {
		if _, err := e.Reauthenticate(ctx, client(), session, Reauthentication{CurrentPassword: password}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeleteExpired(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	insert := func(revoked, expires string) {
		e.exec(`INSERT INTO sessions (id, user_id, token_hash, revoked_at, expires_at)
		        VALUES (gen_random_uuid(), $1, sha256(gen_random_uuid()::text::bytea), now() - $2::text::interval, now() - $3::text::interval)`,
			u.ID, revokedOrNull(revoked), expires)
	}
	insert("", "-1 day")
	insert("", "29 days")
	insert("29 days", "-1 day")
	insert("31 days", "-1 day") // over
	insert("", "31 days")       // over
	insert("40 days", "31 days")
	for _, expired := range []string{"-1 hour", "6 days", "8 days", "9 days"} {
		e.exec(`INSERT INTO email_tokens (id, user_id, purpose, token_hash, expires_at)
		        VALUES (gen_random_uuid(), $1, 'verify_email', sha256(gen_random_uuid()::text::bytea), now() - $2::text::interval)`, u.ID, expired)
	}
	for i, want := range []int64{4, 1, 0} { // two of each, then what is left
		if n, err := DeleteExpired(ctx, e.Pool, 2); err != nil || n != want {
			t.Errorf("round %d: deleted %d, %v", i, n, err)
		}
	}
	if got := one[string](e, "SELECT (SELECT count(*) FROM sessions) || ' ' || (SELECT count(*) FROM email_tokens)"); got != "3 2" {
		t.Errorf("left: %s", got)
	}
}

func revokedOrNull(ago string) *string {
	if ago == "" {
		return nil
	}
	return &ago
}
