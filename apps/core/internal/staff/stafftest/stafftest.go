//go:build integration

// Package stafftest gives an integration test staff users with a session, without their logins.
package stafftest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// New inserts an active staff user like one from the command line, with a complete session. Nobody
// can log in as this user: the password hash matches nothing.
func New(t *testing.T, conn *pgx.Conn, role staff.Role) staff.Session {
	t.Helper()
	s := staff.Session{ID: ids.New(), User: staff.User{ID: ids.New(), Role: role, Status: "active", TOTPConfirmed: true}}
	s.User.Email = "dev-only-" + s.User.ID.String() + "@example.invalid"
	if _, err := conn.Exec(t.Context(), `INSERT INTO staff_users (id, email, password_hash, role, totp_confirmed_at) VALUES ($1, $2, '!', $3, now())`,
		s.User.ID, s.User.Email, role); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(t.Context(), `
		INSERT INTO staff_sessions (id, staff_user_id, token_hash, mfa_verified_at, expires_at)
		VALUES ($1, $2, $3, now(), now() + interval '1 hour') RETURNING mfa_verified_at`, s.ID, s.User.ID, s.ID[:]).Scan(&s.MFAVerifiedAt); err != nil {
		t.Fatal(err)
	}
	return s
}
