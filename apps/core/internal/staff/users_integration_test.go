//go:build integration

package staff

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

func set[T any](v T) webapi.Field[T] { return webapi.Field[T]{Set: true, Value: &v} }

func TestCreateStaffUser(t *testing.T) {
	f := setup(t)
	owner := f.person(Owner, true)
	_, session := f.login(owner)
	created, err := f.Create(t.Context(), f.client, session, nil, NewUser{Email: " New@example.invalid ", Role: Support})
	f.must(err)
	if created.Email != "New@example.invalid" || created.Role != Support || created.Status != "active" || created.TOTPConfirmed || len(created.InitialPassword) != 20 {
		t.Errorf("got %+v", created.User)
	}
	f.want(f.one("SELECT created_by = $2 AND access_changed_by = $2 AND access_changed_at = created_at FROM staff_users WHERE id = $1", created.ID, owner.id),
		"true", "who made the account")
	f.want(f.alertCount("access_changed"), 1.0, "alerts")
	f.want(f.audited(created.ID), "staff created", "audit")
	f.want(f.one("SELECT after FROM audit_logs"), `{"role": "support", "email": "New@example.invalid", "status": "active"}`, "audited fields")
	f.mustNotLeak(created.InitialPassword)
	token, result, err := f.Login(t.Context(), f.client, Credentials{Email: created.Email, Password: created.InitialPassword})
	f.must(err)
	f.want(result.TOTPConfirmed, false, "confirmed")
	f.find(token, false)

	if _, err := f.Create(t.Context(), f.client, session, nil, NewUser{Email: "NEW@example.invalid", Role: Finance}); !errors.Is(err, problem.Conflict) {
		t.Errorf("the same address: %v", err)
	}
	for _, in := range []NewUser{{Email: "x", Role: Support}, {Email: "a@example.invalid", Role: "root"}, {Email: "a@example.invalid"}} {
		if _, err := f.Create(t.Context(), f.client, session, nil, in); !errors.Is(err, problem.Invalid("", "")) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	f.exec("UPDATE staff_sessions SET revoked_at = now()")
	if _, err := f.Create(t.Context(), f.client, session, nil, NewUser{Email: "late@example.invalid", Role: Support}); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("a caller whose session has ended: %v", err)
	}
	f.want(f.one("SELECT count(*) FROM staff_users"), "2", "staff users")
}

func TestListAndGetStaffUsers(t *testing.T) {
	f := setup(t)
	a, b, c := f.person(Owner, true), f.person(Support, false), f.person(Support, false)
	f.exec("UPDATE staff_users SET status = 'disabled' WHERE id = $1", c.id)
	for _, test := range []struct {
		filter Filter
		want   []uuid.UUID
	}{
		{Filter{}, []uuid.UUID{c.id, b.id, a.id}},
		{Filter{Role: "support"}, []uuid.UUID{c.id, b.id}},
		{Filter{Role: "support", Status: "active"}, []uuid.UUID{b.id}},
		{Filter{Role: "finance"}, nil},
	} {
		page := webapi.Page{Limit: 2, Before: uuid.Max}
		var got []uuid.UUID
		for {
			list, err := f.List(t.Context(), test.filter, page)
			f.must(err)
			for _, u := range list.Data {
				got = append(got, u.ID)
			}
			if list.NextCursor == nil {
				break
			}
			page.Before = got[len(got)-1]
		}
		f.want(len(got), len(test.want), "users")
		for i := range min(len(got), len(test.want)) {
			f.want(got[i], test.want[i], "user")
		}
	}
	user, err := f.Get(t.Context(), a.id)
	f.must(err)
	f.want(user.Email, a.email, "address")
	f.want(user.TOTPConfirmed, true, "confirmed")
	_, err = f.Get(t.Context(), ids.New())
	f.wantErr(err, problem.NotFound, "an unknown id")
}

func TestUpdateStaffUser(t *testing.T) {
	f := setup(t)
	owner, p := f.person(Owner, true), f.person(Support, true)
	_, session := f.login(owner)
	changed := func() string {
		return f.one("SELECT concat_ws(' ', role, status, access_changed_by = $2, access_changed_at > now() - interval '1 minute', created_by) FROM staff_users WHERE id = $1", p.id, owner.id)
	}
	for _, c := range []struct {
		what         string
		change       Change
		want, before string
		after        string
		alerts       float64
	}{
		{"nothing", Change{}, "support active", "", "", 0},
		{"the same values", Change{Role: set(Support), Status: set("active")}, "support active", "", "", 0},
		{"disable", Change{Status: set("disabled")}, "support disabled t t", `{"status": "active"}`, `{"status": "disabled"}`, 1},
		{"enable", Change{Status: set("active")}, "support active t t", `{"status": "disabled"}`, `{"status": "active"}`, 1},
		{"another role", Change{Role: set(Finance)}, "finance active t t", `{"role": "support"}`, `{"role": "finance"}`, 1},
		{"another role of a disabled user", Change{Role: set(Catalog), Status: set("disabled")}, "catalog disabled t t",
			`{"role": "finance", "status": "active"}`, `{"role": "catalog", "status": "disabled"}`, 1},
	} {
		f.exec("UPDATE staff_users SET access_changed_by = NULL, access_changed_at = NULL")
		f.exec("INSERT INTO staff_sessions (id, staff_user_id, token_hash, expires_at) VALUES (gen_random_uuid(), $1, sha256(random()::text::bytea), now() + interval '1 hour')", p.id)
		rows, alerts := f.one("SELECT count(*) FROM audit_logs"), f.alertCount("access_changed")
		user, err := f.Update(t.Context(), f.client, session, p.id, c.change)
		f.must(err)
		f.want(changed(), c.want, c.what)
		stored, err := f.Get(t.Context(), p.id)
		f.must(err)
		if user.Role != stored.Role || user.Status != stored.Status || !user.UpdatedAt.Equal(stored.UpdatedAt) {
			t.Errorf("%s: answer %+v, stored %+v", c.what, user, stored)
		}
		f.want(f.alertCount("access_changed")-alerts, c.alerts, c.what+": alerts")
		open := f.one("SELECT count(*) > 0 FROM staff_sessions WHERE staff_user_id = $1 AND revoked_at IS NULL", p.id)
		if c.after == "" {
			f.want(f.one("SELECT count(*) FROM audit_logs"), rows, c.what+": audit rows")
			f.want(open, "true", c.what+": sessions go on")
			continue
		}
		f.want(open, "false", c.what+": sessions go on")
		f.want(f.one("SELECT concat(before, after) FROM audit_logs ORDER BY seq DESC LIMIT 1"), c.before+c.after, c.what+": audit")
	}

	_, err := f.Update(t.Context(), f.client, session, ids.New(), Change{Status: set("disabled")})
	f.wantErr(err, problem.NotFound, "an unknown id")
	for _, change := range []Change{{Role: webapi.Field[Role]{Set: true}}, {Status: webapi.Field[string]{Set: true}}, {Role: set(Role("root"))}, {Status: set("deleted")}} {
		_, err := f.Update(t.Context(), f.client, session, p.id, change)
		f.wantErr(err, problem.Invalid("", ""), "a wrong change")
	}
}

func TestThePlatformKeepsAnActiveOwner(t *testing.T) {
	f := setup(t)
	a, b := f.person(Owner, true), f.person(Owner, true)
	f.exec("UPDATE staff_users SET status = 'disabled' WHERE id = $1", b.id) // does not count
	_, session := f.login(a)
	for _, change := range []Change{{Status: set("disabled")}, {Role: set(Support)}} {
		_, err := f.Update(t.Context(), f.client, session, a.id, change)
		f.wantErr(err, problem.Conflict, "the last owner")
	}
	f.want(f.one("SELECT role || status FROM staff_users WHERE id = $1", a.id), "owneractive", "the last owner")

	f.exec("UPDATE staff_users SET status = 'active' WHERE id = $1", b.id)
	_, err := f.Update(t.Context(), f.client, session, a.id, Change{Role: set(Support)})
	f.must(err) // the other one is left
	f.want(f.alertCount("access_changed"), 1.0, "alerts")
}

// Two owners disable each other at the same time, with every row lock that this takes in play.
func TestTwoOwnersCannotDisableEachOther(t *testing.T) {
	f := setup(t)
	for range 5 {
		f.exec("UPDATE staff_users SET status = 'disabled'")
		a, b := f.person(Owner, true), f.person(Owner, true)
		_, ofA := f.login(a)
		_, ofB := f.login(b)
		results := make(chan error, 2)
		err := f.whileLocked(a.id, func() error {
			go func() {
				_, err := f.Update(t.Context(), f.client, ofA, b.id, Change{Status: set("disabled")})
				results <- err
			}()
			_, err := f.Update(t.Context(), f.client, ofB, a.id, Change{Role: set(Support)})
			results <- err
			return nil
		}, "SELECT")
		f.must(err)
		first, second := <-results, <-results
		if first != nil {
			first, second = second, first
		}
		f.wantErr(first, nil, "one of them")
		f.wantErr(second, problem.Conflict, "the other one")
		f.want(f.one("SELECT count(*) FROM staff_users WHERE role = 'owner' AND status = 'active'"), "1", "active owners")
	}
}

func TestOperator(t *testing.T) {
	f := setup(t)
	first, err := f.operator.Create(t.Context(), "First@example.invalid", Owner)
	f.must(err)
	id := uuid.MustParse(f.one("SELECT id FROM staff_users"))
	f.want(f.one("SELECT concat_ws(' ', email, role, status, created_by, access_changed_by, access_changed_at) FROM staff_users"),
		"First@example.invalid owner active", "the account")
	for _, c := range []struct {
		email string
		role  Role
		want  error
	}{{"first@example.invalid", Owner, errTaken}, {"first", Owner, errEmail}, {"second@example.invalid", "root", errRole}} {
		_, err := f.operator.Create(t.Context(), c.email, c.role)
		f.wantErr(err, c.want, c.email)
	}

	p := &person{id: id, email: "First@example.invalid"}
	login := func(password string) Session {
		f.free(p)
		token, _, err := f.Login(t.Context(), f.client, Credentials{Email: strings.ToLower(p.email), Password: password})
		f.must(err)
		return f.find(token, false)
	}
	session := login(first)
	enrolled, err := f.EnrollTOTP(t.Context(), f.client, session, nil)
	f.must(err)
	token, _, err := f.VerifyTOTP(t.Context(), f.client, session, crypto.TOTPCode(secretOf(enrolled), time.Now()))
	f.must(err)
	_, err = f.CreateRecoveryCodes(t.Context(), f.client, f.find(token, true), nil, Reauthentication{CurrentPassword: first})
	f.must(err)

	f.exec("UPDATE staff_users SET failed_codes = 50")
	afterTOTP, err := f.operator.ResetTOTP(t.Context(), p.email)
	f.must(err)
	if _, _, err := f.FindSession(t.Context(), token); !errors.Is(err, problem.Unauthenticated) {
		t.Errorf("the session after the reset of the factor: %v", err)
	}
	f.want(f.one("SELECT num_nonnulls(totp_secret_encrypted, totp_confirmed_at, last_used_step) + failed_codes FROM staff_users"), "0", "the factor and the wrong codes")
	f.want(f.one("SELECT count(*) FROM staff_recovery_codes"), "0", "recovery codes")
	f.want(login(afterTOTP).User.TOTPConfirmed, false, "confirmed")

	second, err := f.operator.ResetPassword(t.Context(), p.email)
	f.must(err)
	f.want(f.one("SELECT failed_codes FROM staff_users"), "0", "wrong codes")
	f.want(f.one("SELECT count(*) FROM staff_sessions WHERE revoked_at IS NULL"), "0", "sessions")
	f.free(p)
	_, _, err = f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: first})
	f.wantErr(err, problem.InvalidCredentials, "the password from before")
	login(second)

	_, err = f.operator.ResetPassword(t.Context(), "nobody@example.invalid")
	f.wantErr(err, errNoSuch, "an unknown address")
	_, err = f.operator.ResetTOTP(t.Context(), "nobody@example.invalid")
	f.wantErr(err, errNoSuch, "an unknown address")
	f.want(f.audited(id), "system created, staff totp_enrolled, staff recovery_codes_created, system totp_reset, system password_reset", "audit")
	f.mustNotLeak(first, second)
}

// Without the factor the password is all that a login needs. Whoever knows it from before the reset
// must not be the one who sets up the next factor.
func TestAKnownPasswordEnrolsNoFactorAfterAReset(t *testing.T) {
	f := setup(t)
	p := f.person(Owner, true)
	fresh, err := f.operator.ResetTOTP(t.Context(), p.email)
	f.must(err)
	_, _, err = f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: password})
	f.wantErr(err, problem.InvalidCredentials, "the password from before")
	_, result, err := f.Login(t.Context(), f.client, Credentials{Email: p.email, Password: fresh})
	f.must(err)
	f.want(result.TOTPConfirmed, false, "confirmed")
	f.mustNotLeak(fresh)
}

func TestRotateTOTPKeys(t *testing.T) {
	f := setup(t)
	next := totpKeys(2, "two")
	next.Previous = totpKeys(1, "one").Current
	oldSealer, newSealer := crypto.NewSealer(totpKeys(1, "one"), crypto.ForTOTPSecrets), crypto.NewSealer(totpKeys(2, "two"), crypto.ForTOTPSecrets)

	p, current, damaged, without := f.person(Owner, true), f.person(Support, true), f.person(Support, true), f.person(Support, false)
	f.exec("UPDATE staff_users SET totp_secret_encrypted = $2 WHERE id = $1", current.id, newSealer.Seal(current.secret, current.id.String()))
	// A secret that was copied from somebody else does not open.
	f.exec("UPDATE staff_users SET totp_secret_encrypted = $2 WHERE id = $1", damaged.id, oldSealer.Seal(p.secret, p.id.String()))

	const customers = rotationBatch + 3
	userIDs := make([]uuid.UUID, customers)
	for i := range userIDs {
		userIDs[i] = ids.New()
		f.exec("INSERT INTO users (id, email, password_hash) VALUES ($1::uuid, $1::text || '@example.invalid', '!')", userIDs[i])
		f.exec("INSERT INTO user_mfa_factors (id, user_id, type, secret_encrypted) VALUES (gen_random_uuid(), $1, 'totp', $2)",
			userIDs[i], oldSealer.Seal([]byte("dev-only-"+userIDs[i].String()), userIDs[i].String()))
	}

	staffUsers, customerCount, err := f.operator.RotateTOTPKeys(t.Context(), f.other, next, next)
	f.wantErr(err, errNotOpened, "one damaged secret")
	f.want(staffUsers, 1, "staff")
	f.want(customerCount, customers, "customers")
	var sealed []byte
	f.must(f.owner.QueryRow(t.Context(), "SELECT totp_secret_encrypted FROM staff_users WHERE id = $1", p.id).Scan(&sealed))
	secret, _, err := newSealer.Open(sealed, p.id.String())
	f.must(err)
	f.want(string(secret), string(p.secret), "the secret of a staff user")
	for _, id := range userIDs {
		f.must(f.owner.QueryRow(t.Context(), "SELECT secret_encrypted FROM user_mfa_factors WHERE user_id = $1", id).Scan(&sealed))
		secret, _, err := newSealer.Open(sealed, id.String())
		f.must(err)
		f.want(string(secret), "dev-only-"+id.String(), "the secret of a customer")
	}
	f.want(f.one("SELECT totp_secret_encrypted FROM staff_users WHERE id = $1", without.id), "null", "no secret")
	f.want(f.one("SELECT string_agg(after::text, ' ' ORDER BY seq) FROM audit_logs WHERE action = 'secrets.totp_keys_rotated'"),
		`{"count": 1, "surface": "staff", "key_version": 2} {"count": 200, "surface": "customers", "key_version": 2} {"count": 3, "surface": "customers", "key_version": 2}`, "audit")

	f.exec("UPDATE staff_users SET totp_secret_encrypted = NULL WHERE id = $1", damaged.id)
	staffUsers, customerCount, err = f.operator.RotateTOTPKeys(t.Context(), f.other, next, next)
	f.must(err)
	f.want(staffUsers+customerCount, 0, "a second run")
	f.want(f.one("SELECT count(*) FROM audit_logs"), "3", "audit rows after a second run")
}
