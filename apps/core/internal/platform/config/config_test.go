package config

import (
	"log/slog"
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func validEnv() map[string]string {
	return map[string]string{
		"BDROUTER_ENVIRONMENT":                "development",
		"DATABASE_URL":                        "postgres://app:dev-only-password@db:5432/bdrouter?sslmode=disable",
		"API_KEY_PEPPER":                      "dev-only-api-key-pepper",
		"GATEWAY_BASE_URL":                    "http://gateway:8080",
		"GATEWAY_PROFILE_KEY_MANAGED_DEFAULT": "dev-only-profile-key",
		"GATEWAY_CANARY_PROVIDER":             "a-provider",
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
		if name != environment && !strings.Contains(err.Error(), name+" is required") {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
}

func TestLoadServeRejectsWithoutEchoingTheValue(t *testing.T) {
	const marker = "s3cr3t-marker"
	cases := map[string]string{
		"DATABASE_URL":            "mysql://user:" + marker + "@db/bdrouter",
		"API_KEY_PEPPER":          marker,
		"GATEWAY_BASE_URL":        "http://user:" + marker + "@gateway",
		"GATEWAY_CANARY_PROVIDER": marker + "/model",
		"INFERENCE_LISTEN_ADDR":   marker,
		"MANAGEMENT_LISTEN_ADDR":  ":" + marker,
		"ADMIN_LISTEN_ADDR":       ":99999" + marker,
		"INTERNAL_LISTEN_ADDR":    marker,
		"MAX_REQUEST_BODY_BYTES":  marker,
		"LOG_LEVEL":               marker,
		"MIGRATE_DATABASE_URL":    "postgres://owner:" + marker + "@db/bdrouter",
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

func workerEnv() map[string]string {
	return map[string]string{
		"BDROUTER_ENVIRONMENT":   "development",
		"DATABASE_URL":           "postgres://app:dev-only-password@db:5432/bdrouter?sslmode=disable",
		"GATEWAY_BASE_URL":       "http://gateway:8080",
		"GATEWAY_ADMIN_USERNAME": "dev-only-admin",
		"GATEWAY_ADMIN_PASSWORD": "dev-only-admin-password",
	}
}

func TestLoadWorker(t *testing.T) {
	c, err := LoadWorker(lookup(workerEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Evidence.Username.Reveal() != "dev-only-admin" || c.Evidence.Password.Reveal() != "dev-only-admin-password" ||
		c.Evidence.BaseURL.String() != "http://gateway:8080" || c.InternalAddr != "127.0.0.1:9090" {
		t.Error("values were not read")
	}
	if want := (Intervals{5 * time.Second, 30 * time.Second, 5 * time.Second, 5 * time.Minute}); c.Intervals != want {
		t.Errorf("intervals %+v, want %+v", c.Intervals, want)
	}
	_, err = LoadWorker(lookup(nil))
	for name := range workerEnv() {
		if name != environment && (err == nil || !strings.Contains(err.Error(), name+" is required")) {
			t.Errorf("an empty environment: %v", err)
		}
	}
	for name, values := range map[string][]string{
		"SETTLEMENT_INTERVAL": {"5", "0s", "-1s", "99ms", "61m", "soon"}, "SWEEPER_INTERVAL": {"x"},
		"OUTBOX_INTERVAL": {"x"}, "RECONCILIATION_INTERVAL": {"x"}, "MIGRATE_DATABASE_URL": {"postgres://owner@db/bdrouter"},
	} {
		for _, value := range values {
			env := workerEnv()
			env[name] = value
			if _, err := LoadWorker(lookup(env)); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("%s=%s: %v", name, value, err)
			}
		}
	}
	env := workerEnv()
	env["SWEEPER_INTERVAL"] = "250ms"
	if c, err := LoadWorker(lookup(env)); err != nil || c.Intervals.Sweeper != 250*time.Millisecond {
		t.Errorf("interval %v, %v", c.Intervals.Sweeper, err)
	}
}

func TestLoadEdgeRefusesTheAdministrativeCredential(t *testing.T) {
	c, err := LoadEdge(lookup(validEnv()))
	if err != nil || c.InferenceAddr != "127.0.0.1:8080" || c.InternalAddr != "127.0.0.1:9090" || c.MaxRequestBodyBytes != 10485760 ||
		c.APIKeyPepper.Reveal() != "dev-only-api-key-pepper" || c.Gateway.CanaryProvider != "a-provider" || c.DatabaseURL.Reveal() == "" {
		t.Errorf("got %+v, %v", c, err)
	}
	for _, name := range []string{"GATEWAY_ADMIN_USERNAME", "GATEWAY_ADMIN_PASSWORD"} {
		env := validEnv()
		env[name] = "s3cr3t-marker"
		if _, err := LoadEdge(lookup(env)); err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "s3cr3t-marker") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := LoadEdge(lookup(nil)); err == nil || !strings.Contains(err.Error(), "DATABASE_URL is required") {
		t.Errorf("an empty environment: %v", err)
	}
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

// deployed replaces every placeholder of an environment, as a deployment does.
func deployed(env map[string]string) map[string]string {
	for name, value := range env {
		env[name] = strings.ReplaceAll(value, "dev-only-", "s3cr3t-marker-")
	}
	return env
}

func TestDevelopmentSecretsAreRefusedOutsideDevelopment(t *testing.T) {
	load := map[string]func(func(string) string) error{
		"serve":   func(get func(string) string) error { _, err := LoadServe(get); return err },
		"edge":    func(get func(string) string) error { _, err := LoadEdge(get); return err },
		"worker":  func(get func(string) string) error { _, err := LoadWorker(get); return err },
		"migrate": func(get func(string) string) error { _, err := LoadMigrate(get); return err },
		"seed":    func(get func(string) string) error { _, err := LoadDevSeed(get); return err },
	}
	migrate := map[string]string{"MIGRATE_DATABASE_URL": "postgres://owner:dev-only-owner@db/bdrouter", environment: development}
	for _, c := range []struct {
		command string
		env     func() map[string]string
		secrets []string
	}{
		{"serve", validEnv, []string{"DATABASE_URL", "API_KEY_PEPPER", "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT"}},
		{"edge", validEnv, []string{"DATABASE_URL", "API_KEY_PEPPER", "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT"}},
		{"worker", workerEnv, []string{"DATABASE_URL", "GATEWAY_ADMIN_USERNAME", "GATEWAY_ADMIN_PASSWORD"}},
		{"migrate", func() map[string]string { return maps.Clone(migrate) }, []string{"MIGRATE_DATABASE_URL"}},
		{"seed", validEnv, []string{"DATABASE_URL", "API_KEY_PEPPER"}},
	} {
		if err := load[c.command](lookup(c.env())); err != nil {
			t.Errorf("%s in development: %v", c.command, err)
		}
		// An unset variable and a misspelled one must not open the door.
		for _, value := range []string{"", "staging", "production", "Development", "dev"} {
			env := c.env()
			env[environment] = value
			err := load[c.command](lookup(env))
			for _, name := range c.secrets {
				if err == nil || !strings.Contains(err.Error(), name+" has a development secret") {
					t.Errorf("%s with %q accepts %s: %v", c.command, value, name, err)
				}
			}
			if c.command == "seed" {
				continue
			}
			env = deployed(env)
			if err := load[c.command](lookup(env)); err != nil {
				t.Errorf("%s with %q refuses other secrets: %v", c.command, value, err)
			}
			// One placeholder that was left over is enough.
			for _, name := range c.secrets {
				left := maps.Clone(env)
				left[name] = c.env()[name]
				if err := load[c.command](lookup(left)); err == nil || !strings.HasPrefix(err.Error(), name+" has") || strings.Contains(err.Error(), "s3cr3t-marker") {
					t.Errorf("%s with %q and only %s left over: %v", c.command, value, name, err)
				}
			}
		}
	}
}

func TestPlaceholdersAreRecognisedInsideAValue(t *testing.T) {
	for _, value := range []string{
		"dev-only-x", "sk-example-dev-only-managed-default", "DEV-ONLY-x", "postgres://u:dev-only-x@db/d",
		"postgres://u:" + "dev%2Donly%2Dx@db/d", // in two parts: the secret scan knows only the plain form
		"postgres://db/d?user=u&password=dev-only-x",
	} {
		if !isPlaceholder(value) {
			t.Errorf("%s was not recognised", value)
		}
	}
	for _, value := range []string{"", "development", "postgres://u:devonly@db/d", "100%"} {
		if isPlaceholder(value) {
			t.Errorf("%s was taken for a placeholder", value)
		}
	}
}

// The values of .env.example are public, so each secret in it must be one that is refused.
func TestEverySecretOfTheExampleIsAPlaceholder(t *testing.T) {
	data, err := os.ReadFile("../../../../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	secret := regexp.MustCompile(`(PASSWORD|KEY|TOKEN|PEPPER|USERNAME|DEFAULT|SECRET)$`)
	found := 0
	for line := range strings.Lines(string(data)) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.HasPrefix(name, "#") || !secret.MatchString(name) || strings.HasPrefix(value, "${") {
			continue
		}
		found++
		if !isPlaceholder(value) {
			t.Errorf("%s is no placeholder", name)
		}
	}
	if found < 10 {
		t.Errorf("only %d secrets found", found)
	}
}
