//go:build integration

package main

import (
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestStaffCommands(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	env := map[string]string{
		"BDROUTER_ENVIRONMENT": "development", "DATABASE_URL": roles.App.Reveal(),
		"STAFF_TOTP_KEY": "dev-only-staff-totp-key-0123456789abcdef", "CUSTOMER_TOTP_KEY": "dev-only-customer-totp-key-0123456789abcdef",
	}
	run := func(want int, args string) (stdout, stderr string) {
		t.Helper()
		code, stdout, stderr := command(t.Context(), env, append([]string{"staff"}, strings.Fields(args)...)...)
		if code != want {
			t.Fatalf("%s: exit code %d, stderr %q", args, code, stderr)
		}
		return stdout, stderr
	}
	passwords := map[string]bool{}
	for _, args := range []string{"create -email first@example.invalid -role owner", "reset-password -email First@example.invalid", "reset-totp -email first@example.invalid"} {
		stdout, stderr := run(exitOK, args)
		password := strings.TrimSuffix(stdout, "\n")
		if len(password) < 16 || strings.ContainsAny(password, " \n") || strings.Contains(stderr, password) || passwords[password] {
			t.Errorf("%s: stdout %q, stderr %q", args, stdout, stderr)
		}
		passwords[password] = true
	}
	for _, args := range []string{
		"create -email first@example.invalid -role owner", "create -email second@example.invalid -role root", "reset-password -email nobody@example.invalid",
	} {
		if stdout, stderr := run(exitFailure, args); stdout != "" || !strings.HasPrefix(stderr, "bdrouter staff: ") {
			t.Errorf("%s: stdout %q, stderr %q", args, stdout, stderr)
		}
	}
	run(exitFailure, "rotate-totp-keys") // there is no old key
	env["STAFF_TOTP_KEY_VERSION"], env["STAFF_TOTP_KEY_PREVIOUS"] = "2", "dev-only-staff-totp-key-of-before-0123456789"
	if _, stderr := run(exitOK, "rotate-totp-keys"); !strings.Contains(stderr, "0 secrets of staff, 0 of customers") {
		t.Errorf("rotate-totp-keys: stderr %q", stderr)
	}
	var actions string
	if err := owner.QueryRow(t.Context(), "SELECT string_agg(actor_type || ' ' || action, ', ' ORDER BY seq) FROM audit_logs").Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if want := "system staff_user.created, system staff_user.password_reset, system staff_user.totp_reset"; actions != want {
		t.Errorf("audit: %s", actions)
	}
}
