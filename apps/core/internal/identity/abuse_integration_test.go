//go:build integration

package identity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// These tests are attacks by somebody who knows an address, a password or a mailbox of a customer, and
// not more.

// An account was used while nobody had to verify the address, and then the setting went on. A stranger
// who registers the address must not revoke its keys, end its sessions or replace its password.
func TestAStrangerCannotTakeDownAnUnverifiedAccountInUse(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	e.verificationRequired(false)
	u := e.user(false)
	token, _ := e.login(u)
	e.key(u.ID, "in production")
	e.verificationRequired(true)

	if _, err := e.Register(ctx, client(), nil, Registration{u.Email, wrongSecret, "Stranger"}); err != nil {
		t.Fatal(err)
	}
	if m := e.mail(u.Email); m.Subject != "You have an account already" {
		t.Errorf("an email %q", m.Subject)
	}
	if got := one[string](e, "SELECT status FROM api_keys"); got != "active" {
		t.Errorf("the key is %s", got)
	}
	if _, _, err := e.FindSession(ctx, token); err != nil {
		t.Errorf("the session: %v", err)
	}
	// The owner confirms the address with a new link and the password of before, and keeps the key.
	if _, err := e.ResendVerification(ctx, client(), u.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := e.VerifyEmail(ctx, client(), tokenIn(t, e.mail(u.Email)), password); err != nil {
		t.Errorf("verify: %v", err)
	}
	e.login(u)
}

// Requests for a confirmation send nothing to a verified address, so nobody would notice that they use
// up the requests for a new password.
func TestResendDoesNotUseUpTheRequestsForANewPassword(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	for range 3 {
		if _, err := e.ResendVerification(ctx, client(), u.Email); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.ResendVerification(ctx, client(), u.Email); !errors.Is(err, problem.Throttled(0)) {
		t.Errorf("the fourth: %v", err)
	}
	if _, err := e.ForgotPassword(ctx, client(), u.Email); err != nil {
		t.Errorf("a new password: %v", err)
	}
}

// Whoever sends a wrong password whenever the wait is over keeps everybody else from the login, but not a
// browser in which the owner logged in before.
func TestAStrangerCannotKeepTheOwnerOut(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u, other := e.user(true), e.user(true)
	try := func(password, device string) (string, error) {
		_, answer, err := e.Login(ctx, client(), Credentials{Email: u.Email, Password: password, Device: device})
		return answer.Device, err
	}
	home, err := try(password, "")
	if err != nil {
		t.Fatal(err)
	}
	_, answer, err := e.Login(ctx, client(), Credentials{Email: other.Email, Password: password})
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := try(wrongSecret, ""); !errors.Is(err, ErrLogin) {
			t.Fatal(err)
		}
	}
	for name, device := range map[string]string{"none": "", "another account": answer.Device, "cut": home[:len(home)-3], "made up": "a.b", "only an id": strings.Split(home, ".")[0]} {
		if _, err := try(password, device); !errors.Is(err, problem.Throttled(0)) {
			t.Errorf("a browser with the token %s: %v", name, err)
		}
	}
	if _, err := try(password, home); err != nil {
		t.Errorf("the browser of the owner: %v", err)
	}
	for range 5 { // there, too, guesses have to wait
		if _, err := try(wrongSecret, home); !errors.Is(err, ErrLogin) {
			t.Fatal(err)
		}
	}
	if _, err := try(password, home); !errors.Is(err, problem.Throttled(0)) {
		t.Errorf("after five guesses in the browser of the owner: %v", err)
	}
}

// The right password alone must not begin the count of wrong codes anew: whoever stole a session and the
// password could then try codes without end.
func TestAPasswordDoesNotForgiveWrongCodes(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	_, session := e.login(u)
	app := e.factor(u.ID)
	e.passed(&session, time.Hour)
	tries := 0
	current, next := password, newPassPhr
	for range 4 {
		for range 3 { // not yet as many as would make the next request wait
			_, err := e.RemoveTOTP(ctx, client(), session, Reauthentication{CurrentPassword: current, Code: app.wrong()})
			if errors.Is(err, problem.InvalidCredentials) {
				tries++
			}
		}
		if token, err := e.ChangePassword(ctx, client(), session, current, next); err == nil {
			session = e.session(token)
			current, next = next, current
		}
	}
	if tries > 7 { // two may follow the first short waits
		t.Errorf("%d codes were compared", tries)
	}
}

// The same with a mailbox: a new password for every few codes.
func TestAResetDoesNotForgiveWrongCodes(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	app := e.factor(u.ID)
	tries := 0
	for range 3 {
		if _, err := e.ForgotPassword(ctx, client(), u.Email); err != nil {
			t.Fatal(err)
		}
		m := e.mail(u.Email)
		for m.Subject != "Set a new password" { // notices about the round before
			m = e.mail(u.Email)
		}
		if _, err := e.ResetPassword(ctx, client(), tokenIn(t, m), password); err != nil {
			t.Fatal(err)
		}
		token, _, err := e.Login(ctx, client(), Credentials{Email: u.Email, Password: password})
		if err != nil {
			t.Fatal(err)
		}
		session := e.session(token)
		for range 5 {
			if _, _, err := e.CompleteLogin(ctx, client(), session, SecondFactor{Code: app.wrong()}); errors.Is(err, problem.InvalidCredentials) {
				tries++
			}
		}
	}
	if tries > 8 { // a few may follow the first short waits
		t.Errorf("%d codes were compared", tries)
	}
}

// PostgreSQL takes two letters that are no ASCII for the small k and the small i. An address with one of
// them would occupy the address that somebody else uses, whose emails would then go nowhere.
func TestALookalikeDoesNotOccupyAnAddress(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	address := "k" + newEmail()
	for _, lookalike := range []string{"\u212a" + address[1:], strings.Replace(address, "invalid", "\u0130nvalid", 1)} {
		_, err := e.Register(ctx, client(), nil, Registration{lookalike, password, "Stranger"})
		if !errors.Is(err, problem.Invalid("", "")) {
			t.Errorf("%q was taken: %v", lookalike, err)
			<-e.inbox
		}
	}
	if _, err := e.Register(ctx, client(), nil, Registration{address, password, "Owner"}); err != nil {
		t.Fatal(err)
	}
	e.mail(address)
}

// Somebody who saw a link in the mailbox must not use it after the owner has changed the password.
func TestANewPasswordEndsTheLinksThatWouldReplaceIt(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	u := e.user(true)
	_, session := e.login(u)
	if _, err := e.ForgotPassword(ctx, client(), u.Email); err != nil {
		t.Fatal(err)
	}
	link := tokenIn(t, e.mail(u.Email))
	if _, err := e.ChangePassword(ctx, client(), session, password, newPassPhr); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ResetPassword(ctx, client(), link, wrongSecret); !errors.Is(err, problem.InvalidCredentials) {
		t.Errorf("the older link: %v", err)
	}
}

// Requests that anybody can make must not push out the notices about a new password or a new key.
func TestAFloodOfRequestsLeavesRoomForNotices(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	e.Mail = notify.NewQueue(e, e.Log, prometheus.NewRegistry()) // which nobody works on
	for n := 0; ; n++ {
		if _, err := e.ForgotPassword(ctx, client(), newEmail()); errors.Is(err, problem.Unavailable(0)) {
			if n < 100 {
				t.Errorf("refused after %d requests", n)
			}
			break
		} else if err != nil || n > 1000 {
			t.Fatal(n, err)
		}
	}
	if !e.Mail.Add(notify.Ready(notify.Message{})) {
		t.Error("no room for a notice")
	}
}

// A registration that stores something waits for the end of the audit log, and is refused when that takes
// too long. Whoever keeps the log busy must not learn from it which addresses are known.
func TestABusyAuditLogDoesNotTellWhetherAnAddressIsKnown(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	known := e.user(true)
	busy, err := e.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Rollback(context.Background()) }()
	if err := auditUser(ctx, busy, client(), known.ID, audit.UserPasswordChanged, nil); err != nil {
		t.Fatal(err)
	}
	for name, email := range map[string]string{"free": newEmail(), "known": known.Email} {
		if _, err := e.Register(ctx, client(), nil, Registration{email, password, "A"}); !errors.Is(err, problem.Unavailable(0)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := busy.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Register(ctx, client(), nil, Registration{known.Email, password, "A"}); err != nil {
		t.Fatal(err)
	}
	if got := e.audited(known.ID); got != "" {
		t.Errorf("audit log of an account that did not change: %s", got)
	}
}

// Strangers cannot keep the owner of a new address from confirming it, nor from a login in the browser
// that did, nor from one in the browser that set a new password.
func TestWhoeverHasALinkGetsIn(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	email := newEmail()
	flood := func() {
		t.Helper()
		for {
			if _, _, err := e.Login(ctx, client(), Credentials{Email: email, Password: wrongSecret}); errors.Is(err, problem.Throttled(0)) {
				return
			} else if !errors.Is(err, ErrLogin) {
				t.Fatal(err)
			}
		}
	}
	if _, err := e.Register(ctx, client(), nil, Registration{email, password, "A"}); err != nil {
		t.Fatal(err)
	}
	token := tokenIn(t, e.mail(email))
	flood()
	device, err := e.VerifyEmail(ctx, client(), token, password)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	flood()
	if _, _, err := e.Login(ctx, client(), Credentials{Email: email, Password: password, Device: device}); err != nil {
		t.Errorf("the login after it: %v", err)
	}
	if _, err := e.ForgotPassword(ctx, client(), email); err != nil {
		t.Fatal(err)
	}
	if device, err = e.ResetPassword(ctx, client(), tokenIn(t, e.mail(email)), newPassPhr); err != nil {
		t.Fatalf("reset: %v", err)
	}
	flood()
	if _, _, err := e.Login(ctx, client(), Credentials{Email: email, Password: newPassPhr, Device: device}); err != nil {
		t.Errorf("the login after a reset: %v", err)
	}
}

// A whole office or mobile network can be one address. People who know their password must not use up the
// attempts of everybody behind it.
func TestCorrectLoginsLeaveTheAddressAlone(t *testing.T) {
	e, ctx := newEnv(t), t.Context()
	office, users := client(), []User{}
	for range 4 {
		users = append(users, e.user(true))
	}
	app := e.factor(users[0].ID)
	for i := range 60 { // 50 attempts of an address are free
		u := users[i%len(users)]
		token, _, err := e.Login(ctx, office, Credentials{Email: u.Email, Password: password})
		if err != nil {
			t.Fatalf("login %d: %v", i+1, err)
		}
		if u.ID != users[0].ID {
			continue
		}
		if _, _, err := e.CompleteLogin(ctx, office, e.session(token), SecondFactor{Code: app.code()}); err != nil {
			t.Fatalf("second factor %d: %v", i+1, err)
		}
	}
	for i := range 60 {
		u := users[1+i%3]
		token, _, err := e.Login(ctx, client(), Credentials{Email: u.Email, Password: password})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Reauthenticate(ctx, office, e.session(token), Reauthentication{CurrentPassword: password}); err != nil {
			t.Fatalf("password again %d: %v", i+1, err)
		}
	}
}
