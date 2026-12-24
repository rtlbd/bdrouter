//go:build integration

package main

import (
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestPrintsTheKeyAloneAndOnce(t *testing.T) {
	env := map[string]string{
		"BDROUTER_ENVIRONMENT": "development",
		"DATABASE_URL":         migrationstest.New(t).App.Reveal(),
		"API_KEY_PEPPER":       "dev-only-test-pepper",
	}
	code, stdout, stderr := command(t, env, "-dev")
	key, err := apikeys.Parse(strings.TrimSuffix(stdout, "\n"))
	if code != exitOK || err != nil {
		t.Fatalf("exit code %d, error output %q, key: %v", code, stderr, err)
	}
	if strings.Contains(stderr, key.Reveal()) {
		t.Error("the key is printed twice")
	}
	if _, second, _ := command(t, env, "-dev"); second == stdout {
		t.Error("the second run printed the same key")
	}
}
