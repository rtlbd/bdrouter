package main

import (
	"bytes"
	"strings"
	"testing"
)

func command(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(t.Context(), args, func(name string) string { return env[name] }, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestRefusesToRunOutsideDevelopment(t *testing.T) {
	// The address is closed, so an attempt to connect would fail with another message.
	env := map[string]string{
		"BDROUTER_ENVIRONMENT": "development",
		"MIGRATE_DATABASE_URL": "postgres://bdrouter_owner:dev-only-password@127.0.0.1:1/bdrouter",
		"API_KEY_PEPPER":       "dev-only-test-pepper",
	}
	for _, args := range [][]string{{}, {"-dev=false"}, {"-dev", "extra"}, {"-production"}} {
		if code, stdout, _ := command(t, env, args...); code != exitUsage || stdout != "" {
			t.Errorf("%q: exit code %d, output %q", args, code, stdout)
		}
	}

	env["API_KEY_PEPPER"] = "a-pepper-without-the-marker"
	code, stdout, stderr := command(t, env, "-dev")
	if code != exitFailure || stdout != "" || !strings.Contains(stderr, `API_KEY_PEPPER must start with "dev-only-"`) {
		t.Errorf("exit code %d, output %q, error %q", code, stdout, stderr)
	}
	if strings.Contains(stderr, env["API_KEY_PEPPER"]) {
		t.Error("the error quotes the pepper")
	}
}
