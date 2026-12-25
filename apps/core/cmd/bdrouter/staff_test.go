package main

import (
	"strings"
	"testing"
)

func TestStaffCommandLine(t *testing.T) {
	for _, c := range []struct {
		args, text string
	}{
		{"staff", "a command is missing"},
		{"staff remove", `unknown command "remove"`},
		{"staff create", "-email is required"},
		{"staff create -email a@example.invalid", "-role is required"},
		{"staff create -email a@example.invalid -role owner extra", `unexpected argument "extra"`},
		{"staff create -password x", "flag provided but not defined"},
		{"staff reset-password", "-email is required"},
		{"staff reset-totp -role owner", "flag provided but not defined"},
		{"staff rotate-totp-keys now", "takes no arguments"},
		{"staff create -email a@example.invalid -role owner", "STAFF_DATABASE_URL is required"},
		{"staff reset-password -email a@example.invalid", "STAFF_DATABASE_URL is required"},
		{"staff reset-totp -email a@example.invalid", "STAFF_DATABASE_URL is required"},
		{"staff rotate-totp-keys", "STAFF_TOTP_KEY is required"},
	} {
		code, stdout, stderr := command(t.Context(), nil, strings.Fields(c.args)...)
		if code != exitFailure || !strings.Contains(stderr, c.text) || stdout != "" {
			t.Errorf("%s: exit code %d, stdout %q, stderr %q", c.args, code, stdout, stderr)
		}
	}
	if code, stdout, stderr := command(t.Context(), nil, "staff", "help"); code != exitOK || !strings.HasPrefix(stdout, "Usage:") || stderr != "" {
		t.Errorf("help: exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}
