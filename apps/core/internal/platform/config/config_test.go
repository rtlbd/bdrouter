package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func validEnv() map[string]string {
	return map[string]string{
		"DATABASE_URL":                        "postgres://app:dev-only-password@db:5432/bdrouter?sslmode=disable",
		"API_KEY_PEPPER":                      "dev-only-api-key-pepper",
		"GATEWAY_BASE_URL":                    "http://gateway:8080",
		"GATEWAY_PROFILE_KEY_MANAGED_DEFAULT": "dev-only-profile-key",
	}
}

func lookup(env map[string]string) func(string) string {
	return func(name string) string { return env[name] }
}

func TestLoadServeDefaults(t *testing.T) {
	c, err := LoadServe(lookup(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.LogLevel != slog.LevelInfo || c.MaxRequestBodyBytes != 10485760 {
		t.Errorf("level %v, body limit %d", c.LogLevel, c.MaxRequestBodyBytes)
	}
	for _, addr := range []string{c.InferenceAddr, c.ManagementAddr, c.AdminAddr, c.InternalAddr} {
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			t.Errorf("default address %s is reachable from other machines", addr)
		}
	}
	if c.APIKeyPepper.Reveal() != "dev-only-api-key-pepper" || c.Gateway.BaseURL.String() != "http://gateway:8080" {
		t.Error("values were not read")
	}
}

func TestLoadServeReportsEveryProblem(t *testing.T) {
	_, err := LoadServe(lookup(nil))
	if err == nil {
		t.Fatal("an empty environment was accepted")
	}
	for name := range validEnv() {
		if !strings.Contains(err.Error(), name+" is required") {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
}

func TestLoadServeRejectsWithoutEchoingTheValue(t *testing.T) {
	const marker = "s3cr3t-marker"
	cases := map[string]string{
		"DATABASE_URL":           "mysql://user:" + marker + "@db/bdrouter",
		"API_KEY_PEPPER":         marker,
		"GATEWAY_BASE_URL":       "http://user:" + marker + "@gateway",
		"INFERENCE_LISTEN_ADDR":  marker,
		"MANAGEMENT_LISTEN_ADDR": ":" + marker,
		"ADMIN_LISTEN_ADDR":      ":99999" + marker,
		"INTERNAL_LISTEN_ADDR":   marker,
		"MAX_REQUEST_BODY_BYTES": marker,
		"LOG_LEVEL":              marker,
		"MIGRATE_DATABASE_URL":   "postgres://owner:" + marker + "@db/bdrouter",
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			env := validEnv()
			env[name] = value
			_, err := LoadServe(lookup(env))
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error does not name the variable: %v", err)
			}
			if strings.Contains(err.Error(), marker) {
				t.Errorf("error contains the value: %v", err)
			}
		})
	}
	t.Run("unparsable URL", func(t *testing.T) {
		env := validEnv()
		env["DATABASE_URL"] = "postgres://user:" + marker + "%zz@db/bdrouter"
		if _, err := LoadServe(lookup(env)); err == nil || strings.Contains(err.Error(), marker) {
			t.Errorf("got %v", err)
		}
	})
}

func TestLoadMigrateNeedsOnlyTheOwnerURL(t *testing.T) {
	if _, err := LoadMigrate(lookup(map[string]string{"DATABASE_URL": "postgres://app@db/bdrouter"})); err == nil {
		t.Error("the application URL was accepted in place of the owner URL")
	}
	c, err := LoadMigrate(lookup(map[string]string{"MIGRATE_DATABASE_URL": "postgres://owner@db/bdrouter"}))
	if err != nil || c.DatabaseURL.Reveal() != "postgres://owner@db/bdrouter" {
		t.Errorf("got %v", err)
	}
}

func TestSecretNeverPrints(t *testing.T) {
	const marker = "s3cr3t-marker"
	c := Serve{APIKeyPepper: NewSecret(marker)}
	asJSON, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var logged strings.Builder
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("config", "pepper", c.APIKeyPepper, "config", c)
	outputs := []string{fmt.Sprint(c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), string(asJSON), logged.String()}
	for _, out := range outputs {
		if strings.Contains(out, marker) {
			t.Errorf("secret printed: %s", out)
		}
	}
}

func TestLoadDevSeedAcceptsDevelopmentPlaceholdersOnly(t *testing.T) {
	env := validEnv()
	if _, err := LoadDevSeed(lookup(env)); err != nil {
		t.Errorf("the development values were refused: %v", err)
	}
	env["API_KEY_PEPPER"] = "s3cr3t-marker-of-sufficient-length"
	if _, err := LoadDevSeed(lookup(env)); err == nil || strings.Contains(err.Error(), "s3cr3t-marker") {
		t.Errorf("another pepper: %v", err)
	}
	if _, err := LoadDevSeed(lookup(nil)); err == nil || !strings.Contains(err.Error(), "DATABASE_URL is required") {
		t.Errorf("an empty environment: %v", err)
	}
}
