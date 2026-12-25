package config

import (
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func validEnv() map[string]string {
	env := edgeEnv()
	maps.Copy(env, apiEnv())
	maps.Copy(env, adminEnv())
	return env
}

const (
	appURL    = "postgres://bdrouter_app:dev-only-password@db:5432/bdrouter?sslmode=disable"
	workerURL = "postgres://bdrouter_worker:dev-only-password@db:5432/bdrouter?sslmode=disable"
	staffURL  = "postgres://bdrouter_staff:dev-only-password@db:5432/bdrouter?sslmode=disable"
	ownerURL  = "postgres://bdrouter_owner:dev-only-password@db:5432/bdrouter?sslmode=disable"
)

func customerEnv() map[string]string {
	return with(commonEnv(), map[string]string{"DATABASE_URL": appURL})
}

func staffEnv() map[string]string {
	return with(commonEnv(), map[string]string{"STAFF_DATABASE_URL": staffURL})
}

func seedEnv() map[string]string {
	return map[string]string{
		"BDROUTER_ENVIRONMENT": "development", "MIGRATE_DATABASE_URL": ownerURL, "API_KEY_PEPPER": "dev-only-api-key-pepper",
	}
}

func commonEnv() map[string]string {
	return map[string]string{
		"BDROUTER_ENVIRONMENT": "development",
		"VALKEY_URL":           "valkey://core:dev-only-password@valkey:6379",
	}
}

func with(env, more map[string]string) map[string]string {
	maps.Copy(env, more)
	return env
}

func edgeEnv() map[string]string {
	return with(customerEnv(), map[string]string{
		"API_KEY_PEPPER":                      "dev-only-api-key-pepper",
		"AUTH_CACHE_MAC_KEY":                  "dev-only-auth-cache-key-0123456789abcdef",
		"GATEWAY_BASE_URL":                    "http://gateway:8080",
		"GATEWAY_PROFILE_KEY_MANAGED_DEFAULT": "dev-only-profile-key",
		"GATEWAY_CANARY_PROVIDER":             "a-provider",
	})
}

func apiEnv() map[string]string {
	return with(customerEnv(), map[string]string{
		"API_KEY_PEPPER":       "dev-only-api-key-pepper",
		"CONSOLE_BASE_URL":     "http://localhost:3000",
		"CUSTOMER_SESSION_KEY": "dev-only-customer-session-key-0123456789",
		"CUSTOMER_CSRF_KEY":    "dev-only-customer-csrf-key-0123456789abc",
		"CUSTOMER_TOTP_KEY":    "dev-only-customer-totp-key-0123456789abc",
		"MAIL_SMTP_ADDR":       "mail:1025",
		"MAIL_FROM":            "no-reply@example.invalid",
	})
}

func adminEnv() map[string]string {
	return with(staffEnv(), map[string]string{
		"ADMIN_BASE_URL":    "http://localhost:3001",
		"STAFF_SESSION_KEY": "dev-only-staff-session-key-0123456789abc",
		"STAFF_CSRF_KEY":    "dev-only-staff-csrf-key-0123456789abcdef",
		"STAFF_TOTP_KEY":    "dev-only-staff-totp-key-0123456789abcdef",
	})
}

func rotateEnv() map[string]string {
	env := with(staffEnv(), customerEnv())
	for _, name := range []string{"STAFF_TOTP_KEY", "CUSTOMER_TOTP_KEY"} {
		env[name], env[name+"_VERSION"] = "dev-only-new-totp-key-0123456789abcdef", "2"
		env[name+"_PREVIOUS"] = "dev-only-old-totp-key-0123456789abcdef"
	}
	return env
}

func lookup(env map[string]string) func(string) string {
	return func(name string) string { return env[name] }
}

func TestLoadServeDefaults(t *testing.T) {
	c, err := LoadServe(lookup(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Edge.LogLevel != slog.LevelInfo || c.Edge.MaxRequestBodyBytes != 10485760 {
		t.Errorf("level %v, body limit %d", c.Edge.LogLevel, c.Edge.MaxRequestBodyBytes)
	}
	for _, addr := range []string{c.Edge.InferenceAddr, c.API.ManagementAddr, c.Admin.AdminAddr, c.Edge.InternalAddr} {
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			t.Errorf("default address %s is reachable from other machines", addr)
		}
	}
	if c.Edge.APIKeyPeppers.Current.Reveal() != "dev-only-api-key-pepper" || c.Edge.Gateway.BaseURL.String() != "http://gateway:8080" ||
		c.API.APIKeyPeppers.Version != 1 || c.API.APIKeyPeppers.Previous.Reveal() != "" ||
		c.API.Console.String() != "http://localhost:3000" || c.Admin.Console.String() != "http://localhost:3001" ||
		c.API.Mail != (Mail{"mail:1025", "no-reply@example.invalid"}) || c.Edge.TrustedProxies != nil {
		t.Error("values were not read")
	}
	if c.API.Sessions.Idle != 14*24*time.Hour || c.API.Sessions.Lifetime != 30*24*time.Hour ||
		c.Admin.Sessions.Idle != 30*time.Minute || c.Admin.Sessions.Lifetime != 12*time.Hour {
		t.Errorf("lifetimes of customers %v %v, of staff %v %v", c.API.Sessions.Idle, c.API.Sessions.Lifetime,
			c.Admin.Sessions.Idle, c.Admin.Sessions.Lifetime)
	}
	if c.API.Sessions.Key.Reveal() == c.Admin.Sessions.Key.Reveal() || c.API.TOTPKeys.Current.Reveal() == c.Admin.TOTPKeys.Current.Reveal() {
		t.Error("customers and staff share a key")
	}
	if want := (Limits{300, 1_000_000, 20, 600, 2048}); c.Edge.Limits != want {
		t.Errorf("limits %+v", c.Edge.Limits)
	}
}

func TestTrustedProxies(t *testing.T) {
	env := validEnv()
	env["TRUSTED_PROXIES"] = " 10.1.2.3/8, ::1/128,"
	c, err := LoadServe(lookup(env))
	if want := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("::1/128")}; err != nil ||
		!slices.Equal(c.Admin.TrustedProxies, want) || !slices.Equal(c.Edge.TrustedProxies, want) {
		t.Errorf("got %v, %v", c.Admin.TrustedProxies, err)
	}

	// Outside development somebody has to say that there is no proxy.
	for name, load := range map[string]func(func(string) string) error{
		"edge":  func(get func(string) string) error { _, err := LoadEdge(get); return err },
		"api":   func(get func(string) string) error { _, err := LoadAPI(get); return err },
		"admin": func(get func(string) string) error { _, err := LoadAdmin(get); return err },
	} {
		env := map[string]map[string]string{"edge": edgeEnv(), "api": apiEnv(), "admin": adminEnv()}[name]
		env = deployed(env)
		env[environment] = "production"
		for value, accepted := range map[string]bool{"none": true, "10.0.0.0/8": true, "::ffff:10.0.0.0/104": false, "": false, " ": false, ",": false, "None, 10.0.0.0/8": false} {
			env["TRUSTED_PROXIES"] = value
			err := load(lookup(env))
			if (err == nil) != accepted || err != nil && !strings.Contains(err.Error(), "TRUSTED_PROXIES") {
				t.Errorf("%s with %q: %v", name, value, err)
			}
		}
	}
}

func TestVersionedKeys(t *testing.T) {
	c, err := LoadRotateTOTP(lookup(rotateEnv()))
	if err != nil || c.StaffKeys.Version != 2 || c.CustomerKeys.Previous.Reveal() != "dev-only-old-totp-key-0123456789abcdef" {
		t.Errorf("got %+v, %v", c, err)
	}
	for name, change := range map[string][2]string{
		"STAFF_TOTP_KEY_VERSION must be raised":         {"STAFF_TOTP_KEY_VERSION", ""},
		"STAFF_TOTP_KEY_VERSION must be a number":       {"STAFF_TOTP_KEY_VERSION", "256"},
		"CUSTOMER_TOTP_KEY_VERSION must be a number":    {"CUSTOMER_TOTP_KEY_VERSION", "0"},
		"STAFF_TOTP_KEY_PREVIOUS must differ":           {"STAFF_TOTP_KEY_PREVIOUS", "dev-only-new-totp-key-0123456789abcdef"},
		"STAFF_TOTP_KEY_PREVIOUS must be at least":      {"STAFF_TOTP_KEY_PREVIOUS", "dev-only-short"},
		"STAFF_TOTP_KEY_PREVIOUS has a development sec": {environment, "production"},
	} {
		env := rotateEnv()
		env[change[0]] = change[1]
		if _, err := LoadRotateTOTP(lookup(env)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	env := rotateEnv()
	delete(env, "STAFF_TOTP_KEY_PREVIOUS")
	if _, err := LoadRotateTOTP(lookup(env)); err != nil {
		t.Errorf("one key alone: %v", err)
	}
	delete(env, "CUSTOMER_TOTP_KEY_PREVIOUS")
	if _, err := LoadRotateTOTP(lookup(env)); err == nil || !strings.Contains(err.Error(), "nothing to rotate") {
		t.Errorf("no old key: %v", err)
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
		"STAFF_DATABASE_URL":      "postgres://bdrouter_app:" + marker + "@db/bdrouter",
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

		"VALKEY_URL":                      "http://user:" + marker + "@valkey:6379",
		"API_KEY_PEPPER_VERSION":          marker,
		"AUTH_CACHE_MAC_KEY":              marker,
		"CUSTOMER_SESSION_KEY":            marker,
		"STAFF_CSRF_KEY":                  marker,
		"STAFF_TOTP_KEY":                  marker,
		"CUSTOMER_SESSION_IDLE_TIMEOUT":   "2161h",
		"STAFF_SESSION_IDLE_TIMEOUT":      "13h", // longer than the lifetime
		"STAFF_SESSION_LIFETIME":          "59s",
		"CONSOLE_BASE_URL":                "http://console/" + marker,
		"ADMIN_BASE_URL":                  marker,
		"MAIL_SMTP_ADDR":                  ":1025",
		"MAIL_FROM":                       "Name <" + marker + "@example.invalid>",
		"TRUSTED_PROXIES":                 "0.0.0.0/0",
		"DEFAULT_ORG_REQUESTS_PER_MINUTE": "0",
		"MAX_MESSAGES_PER_REQUEST":        marker,
		"MAX_ACTIVE_API_KEYS_PER_ORG":     "0",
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
	t.Run("one key for two purposes", func(t *testing.T) {
		env := validEnv()
		env["STAFF_CSRF_KEY"] = env["STAFF_SESSION_KEY"]
		if _, err := LoadServe(lookup(env)); err == nil || !strings.Contains(err.Error(), "STAFF_CSRF_KEY must differ") {
			t.Errorf("got %v", err)
		}
	})
}

func workerEnv() map[string]string {
	return map[string]string{
		"BDROUTER_ENVIRONMENT":                "development",
		"WORKER_DATABASE_URL":                 workerURL,
		"GATEWAY_BASE_URL":                    "http://gateway:8080",
		"GATEWAY_PROFILE_KEY_MANAGED_DEFAULT": "dev-only-profile-key",
		"GATEWAY_CANARY_PROVIDER":             "a-provider",
		"GATEWAY_ADMIN_USERNAME":              "dev-only-admin",
		"GATEWAY_ADMIN_PASSWORD":              "dev-only-admin-password",
		"AUDIT_HEAD_FILE":                     "/var/lib/audit-heads/heads.jsonl",
	}
}

func TestLoadWorker(t *testing.T) {
	c, err := LoadWorker(lookup(workerEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Database.Reveal() != workerURL || c.Gateway.ManagedDefaultKey.Reveal() != "dev-only-profile-key" || c.Gateway.CanaryProvider != "a-provider" ||
		c.Gateway.BaseURL.String() != "http://gateway:8080" || c.Evidence.Username.Reveal() != "dev-only-admin" || c.Evidence.Password.Reveal() != "dev-only-admin-password" ||
		c.Evidence.BaseURL.String() != "http://gateway:8080" || c.InternalAddr != "127.0.0.1:9090" {
		t.Error("values were not read")
	}
	if want := (Intervals{5 * time.Second, 30 * time.Second, 5 * time.Second, 5 * time.Minute,
		5 * time.Minute, 15 * time.Minute, 15 * time.Minute, 2 * time.Second, 15 * time.Minute, time.Minute, time.Minute}); c.Intervals != want {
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
		"AUDIT_EXPORT_INTERVAL": {"x"}, "AUDIT_VERIFY_INTERVAL": {"x"}, "CLEAN_UP_INTERVAL": {"x"},
		"ROUTE_PROBE_INTERVAL": {"x"}, "DRIFT_CHECK_INTERVAL": {"x"}, "GATEWAY_CHECK_INTERVAL": {"x"}, "SPEND_CHECK_INTERVAL": {"x"}, "AUDIT_HEAD_FILE": {"heads.jsonl"},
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

// Each process starts with its own secrets alone and refuses those of the others.
func TestEveryProcessHasItsOwnSecrets(t *testing.T) {
	load := map[string]func(func(string) string) error{
		"edge":   func(get func(string) string) error { _, err := LoadEdge(get); return err },
		"api":    func(get func(string) string) error { _, err := LoadAPI(get); return err },
		"admin":  func(get func(string) string) error { _, err := LoadAdmin(get); return err },
		"worker": func(get func(string) string) error { _, err := LoadWorker(get); return err },
	}
	withPassword := workerEnv()
	withPassword["VALKEY_URL"] = "valkey://core:" + "s3cr3t-marker" + "@valkey:6379"
	if _, err := LoadWorker(lookup(withPassword)); err == nil || !strings.Contains(err.Error(), "VALKEY_URL must not be given") {
		t.Errorf("worker with VALKEY_URL: %v", err)
	}
	secrets := map[string][]string{ // by the process that has them
		"edge": {"AUTH_CACHE_MAC_KEY", "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT", "API_KEY_PEPPER", "API_KEY_PEPPER_PREVIOUS"},
		"api": {"CUSTOMER_SESSION_KEY", "CUSTOMER_CSRF_KEY", "CUSTOMER_TOTP_KEY", "CUSTOMER_TOTP_KEY_PREVIOUS", "API_KEY_PEPPER",
			"API_KEY_PEPPER_PREVIOUS"},
		"admin":   {"STAFF_DATABASE_URL", "STAFF_SESSION_KEY", "STAFF_CSRF_KEY", "STAFF_TOTP_KEY", "STAFF_TOTP_KEY_PREVIOUS"},
		"worker":  {"WORKER_DATABASE_URL", "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT", "GATEWAY_ADMIN_USERNAME", "GATEWAY_ADMIN_PASSWORD"},
		"migrate": {"MIGRATE_DATABASE_URL"},
	}
	for command, env := range map[string]func() map[string]string{"edge": edgeEnv, "api": apiEnv, "admin": adminEnv, "worker": workerEnv} {
		if err := load[command](lookup(env())); err != nil {
			t.Errorf("%s: %v", command, err)
		}
		err := load[command](lookup(nil))
		for name := range env() {
			if name != environment && (err == nil || !strings.Contains(err.Error(), name+" is required")) {
				t.Errorf("%s with an empty environment does not ask for %s: %v", command, name, err)
			}
		}
		for _, names := range secrets {
			for _, name := range names {
				if slices.Contains(secrets[command], name) {
					continue
				}
				env := env()
				env[name] = "s3cr3t-marker"
				if err := load[command](lookup(env)); err == nil || !strings.Contains(err.Error(), name+" must ") || strings.Contains(err.Error(), "s3cr3t-marker") {
					t.Errorf("%s with %s: %v", command, name, err)
				}
			}
		}
	}
	c, err := LoadEdge(lookup(edgeEnv()))
	if err != nil || c.InferenceAddr != "127.0.0.1:8080" || c.InternalAddr != "127.0.0.1:9090" || c.MaxRequestBodyBytes != 10485760 ||
		c.APIKeyPeppers.Current.Reveal() != "dev-only-api-key-pepper" || c.Gateway.CanaryProvider != "a-provider" || c.Database.Reveal() != appURL {
		t.Errorf("got %+v, %v", c, err)
	}
}

// The jobs of serve run beside the secrets of every surface.
func TestLoadJobsToleratesTheSecretsOfServe(t *testing.T) {
	c, err := LoadJobs(lookup(with(validEnv(), workerEnv())))
	if worker, workerErr := LoadWorker(lookup(workerEnv())); err != nil || workerErr != nil || c.Intervals != worker.Intervals ||
		c.AuditHeadFile != worker.AuditHeadFile || c.Evidence.Password.Reveal() != worker.Evidence.Password.Reveal() {
		t.Errorf("got %+v, %v", c, err)
	}
	if _, err := LoadJobs(lookup(with(workerEnv(), map[string]string{"MIGRATE_DATABASE_URL": "postgres://owner@db/bdrouter"}))); err == nil {
		t.Error("the owner's credential was accepted")
	}
}

func TestTheOperatorCommandsRefuseTheOwnerCredential(t *testing.T) {
	owner := map[string]string{"MIGRATE_DATABASE_URL": "postgres://owner@db/bdrouter"}
	_, staffErr := LoadStaff(lookup(with(staffEnv(), owner)))
	_, rotateErr := LoadRotateTOTP(lookup(with(rotateEnv(), owner)))
	for name, err := range map[string]error{"staff": staffErr, "rotate": rotateErr} {
		if err == nil || !strings.HasPrefix(err.Error(), "MIGRATE_DATABASE_URL") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLoadStaffNeedsOnlyTheDatabase(t *testing.T) {
	env := map[string]string{"STAFF_DATABASE_URL": "postgres://bdrouter_staff@db/bdrouter"}
	if c, err := LoadStaff(lookup(env)); err != nil || c.Database.Reveal() != env["STAFF_DATABASE_URL"] {
		t.Errorf("got %v", err)
	}
	if _, err := LoadStaff(lookup(nil)); err == nil || !strings.Contains(err.Error(), "STAFF_DATABASE_URL is required") {
		t.Errorf("an empty environment: %v", err)
	}
}

// An address with the credential of another role is refused before anything is opened, wherever it
// stands: a process with the wrong role has rights that it must not have.
func TestEachAddressHasItsRole(t *testing.T) {
	load := map[string]func(func(string) string) error{
		"serve":   func(get func(string) string) error { _, err := LoadServe(get); return err },
		"edge":    func(get func(string) string) error { _, err := LoadEdge(get); return err },
		"api":     func(get func(string) string) error { _, err := LoadAPI(get); return err },
		"admin":   func(get func(string) string) error { _, err := LoadAdmin(get); return err },
		"jobs":    func(get func(string) string) error { _, err := LoadJobs(get); return err },
		"worker":  func(get func(string) string) error { _, err := LoadWorker(get); return err },
		"staff":   func(get func(string) string) error { _, err := LoadStaff(get); return err },
		"rotate":  func(get func(string) string) error { _, err := LoadRotateTOTP(get); return err },
		"migrate": func(get func(string) string) error { _, err := LoadMigrate(get); return err },
		"seed":    func(get func(string) string) error { _, err := LoadDevSeed(get); return err },
	}
	urls := map[string]string{RoleApp: appURL, RoleWorker: workerURL, RoleStaff: staffURL, RoleOwner: ownerURL, "postgres": "postgres://postgres@db/bdrouter", "": "postgres://db/bdrouter"}
	for _, c := range []struct {
		command, address, role string
		env                    func() map[string]string
	}{
		{"serve", "DATABASE_URL", RoleApp, validEnv}, {"serve", "STAFF_DATABASE_URL", RoleStaff, validEnv},
		{"jobs", "WORKER_DATABASE_URL", RoleWorker, workerEnv},
		{"edge", "DATABASE_URL", RoleApp, edgeEnv}, {"api", "DATABASE_URL", RoleApp, apiEnv}, {"worker", "WORKER_DATABASE_URL", RoleWorker, workerEnv},
		{"admin", "STAFF_DATABASE_URL", RoleStaff, adminEnv}, {"staff", "STAFF_DATABASE_URL", RoleStaff, staffEnv},
		{"rotate", "DATABASE_URL", RoleApp, rotateEnv}, {"rotate", "STAFF_DATABASE_URL", RoleStaff, rotateEnv},
		{"migrate", "MIGRATE_DATABASE_URL", RoleOwner, seedEnv}, {"seed", "MIGRATE_DATABASE_URL", RoleOwner, seedEnv},
	} {
		for role, url := range urls {
			err := load[c.command](lookup(with(c.env(), map[string]string{c.address: url})))
			if role == c.role && err != nil {
				t.Errorf("%s with the role %s in %s: %v", c.command, role, c.address, err)
			}
			if want := c.address + " must have the credential of the role " + c.role; role != c.role && (err == nil || strings.Split(err.Error(), "\n")[0] != want) {
				t.Errorf("%s with the role %q in %s: %v", c.command, role, c.address, err)
			}
		}
		// SET ROLE at the start of the session decides, not the name of the login.
		if err := load[c.command](lookup(with(c.env(), map[string]string{c.address: urls[c.role] + "&role=postgres"}))); err == nil {
			t.Errorf("%s accepts another role by a parameter of %s", c.command, c.address)
		}
	}
	addresses := map[string]string{"DATABASE_URL": appURL, "WORKER_DATABASE_URL": workerURL, "STAFF_DATABASE_URL": staffURL}
	for command, env := range map[string]func() map[string]string{"edge": edgeEnv, "api": apiEnv, "worker": workerEnv, "admin": adminEnv, "staff": staffEnv} {
		own := env()
		for name, url := range addresses {
			if own[name] != "" {
				continue
			}
			if err := load[command](lookup(with(env(), map[string]string{name: url}))); err == nil ||
				!strings.Contains(err.Error(), name+" must not be given to \"bdrouter "+command+"\"") {
				t.Errorf("%s with %s: %v", command, name, err)
			}
		}
	}
	if err := load["rotate"](lookup(with(rotateEnv(), map[string]string{"WORKER_DATABASE_URL": workerURL}))); err == nil ||
		!strings.Contains(err.Error(), "WORKER_DATABASE_URL must not be given") {
		t.Errorf("rotate with the address of the worker: %v", err)
	}
}

func TestLoadMigrateNeedsOnlyTheOwnerURL(t *testing.T) {
	if _, err := LoadMigrate(lookup(map[string]string{"DATABASE_URL": "postgres://bdrouter_owner@db/bdrouter"})); err == nil {
		t.Error("the application URL was accepted in place of the owner URL")
	}
	c, err := LoadMigrate(lookup(map[string]string{"MIGRATE_DATABASE_URL": "postgres://bdrouter_owner@db/bdrouter"}))
	if err != nil || c.Database.Reveal() != "postgres://bdrouter_owner@db/bdrouter" {
		t.Errorf("got %v", err)
	}
}

func TestLoadDevSeedAcceptsDevelopmentPlaceholdersOnly(t *testing.T) {
	env := seedEnv()
	if _, err := LoadDevSeed(lookup(env)); err != nil {
		t.Errorf("the development values were refused: %v", err)
	}
	env["API_KEY_PEPPER"] = "s3cr3t-marker-of-sufficient-length"
	if _, err := LoadDevSeed(lookup(env)); err == nil || strings.Contains(err.Error(), "s3cr3t-marker") {
		t.Errorf("another pepper: %v", err)
	}
	if _, err := LoadDevSeed(lookup(nil)); err == nil || !strings.Contains(err.Error(), "MIGRATE_DATABASE_URL is required") {
		t.Errorf("an empty environment: %v", err)
	}
}

// deployed replaces every placeholder of an environment, as a deployment does.
func deployed(env map[string]string) map[string]string {
	for name, value := range env {
		env[name] = strings.ReplaceAll(value, "dev-only-", "s3cr3t-marker-")
		if name == "CONSOLE_BASE_URL" || name == "ADMIN_BASE_URL" {
			env[name] = "https://console.example.invalid"
		}
	}
	env["TRUSTED_PROXIES"] = "none"
	return env
}

// What only a developer machine may do stays there, also when every secret was replaced.
func TestSettingsForDevelopmentOnly(t *testing.T) {
	loadAPI := func(get func(string) string) error { _, err := LoadAPI(get); return err }
	loadAdmin := func(get func(string) string) error { _, err := LoadAdmin(get); return err }
	loadEdge := func(get func(string) string) error { _, err := LoadEdge(get); return err }
	for _, c := range []struct {
		name        string
		load        func(func(string) string) error
		env         func() map[string]string
		value, want string
	}{
		// Links in emails have a token in them, and a browser keeps the session cookie for https only.
		{"CONSOLE_BASE_URL", loadAPI, apiEnv, "http://console.example.invalid", "CONSOLE_BASE_URL must begin with https://"},
		{"ADMIN_BASE_URL", loadAdmin, adminEnv, "http://console.example.invalid", "ADMIN_BASE_URL must begin with https://"},
		// Valkey without a user of its own for the process: whoever reaches it, writes to it.
		{"VALKEY_URL", loadEdge, edgeEnv, "valkey://valkey:6379", "VALKEY_URL must have the user and the password"},
		{"VALKEY_URL", loadAPI, apiEnv, "valkey://core@valkey:6379", "VALKEY_URL must have the user and the password"},
		{"VALKEY_URL", loadAdmin, adminEnv, "valkey://:" + "s3cr3t-marker" + "@valkey:6379", "VALKEY_URL must have the user and the password"},
		// The login of a superuser that begins as the right role: SET ROLE has a way back, and the
		// process would hold the credential.
		{"DATABASE_URL", loadEdge, edgeEnv, "postgres://postgres:" + "s3cr3t-marker" + "@db/bdrouter?role=bdrouter_app", "DATABASE_URL must not have the parameter role"},
		{"STAFF_DATABASE_URL", loadAdmin, adminEnv, "postgres://bdrouter_staff:" + "s3cr3t-marker" + "@db/bdrouter?user=postgres", "STAFF_DATABASE_URL must not have the parameter user"},
		{"DATABASE_URL", loadAPI, apiEnv, "postgres://bdrouter_app@db/bdrouter?user=postgres&session_authorization=bdrouter_app", "DATABASE_URL must not have the parameter session_authorization"},
		{"DATABASE_URL", loadAPI, apiEnv, "postgres://bdrouter_app@db/bdrouter?user=postgres&options=-c%20role%3Dbdrouter_app", "DATABASE_URL must not have the parameter options"},
	} {
		env := c.env()
		env[c.name] = c.value
		if err := c.load(lookup(env)); err != nil {
			t.Errorf("%s=%s in development: %v", c.name, c.value, err)
		}
		env = deployed(c.env())
		env[environment], env[c.name] = "production", c.value
		if err := c.load(lookup(env)); err == nil || !strings.HasPrefix(err.Error(), c.want) || strings.Contains(err.Error(), "s3cr3t-marker") {
			t.Errorf("%s=%s in production: %v", c.name, c.value, err)
		}
	}

	// serve has the secrets of every process and the listener of the staff beside that of the public.
	env := deployed(validEnv())
	for _, value := range []string{"", "staging", "production"} {
		env[environment] = value
		if _, err := LoadServe(lookup(env)); err == nil || !strings.HasPrefix(err.Error(), "BDROUTER_ENVIRONMENT") {
			t.Errorf("serve with %q: %v", value, err)
		}
	}
	env[environment] = development
	if _, err := LoadServe(lookup(env)); err != nil {
		t.Errorf("serve with other secrets in development: %v", err)
	}
}

func TestDevelopmentSecretsAreRefusedOutsideDevelopment(t *testing.T) {
	load := map[string]func(func(string) string) error{
		"serve":   func(get func(string) string) error { _, err := LoadServe(get); return err },
		"edge":    func(get func(string) string) error { _, err := LoadEdge(get); return err },
		"api":     func(get func(string) string) error { _, err := LoadAPI(get); return err },
		"admin":   func(get func(string) string) error { _, err := LoadAdmin(get); return err },
		"staff":   func(get func(string) string) error { _, err := LoadStaff(get); return err },
		"rotate":  func(get func(string) string) error { _, err := LoadRotateTOTP(get); return err },
		"worker":  func(get func(string) string) error { _, err := LoadWorker(get); return err },
		"migrate": func(get func(string) string) error { _, err := LoadMigrate(get); return err },
		"seed":    func(get func(string) string) error { _, err := LoadDevSeed(get); return err },
	}
	migrate := map[string]string{"MIGRATE_DATABASE_URL": ownerURL, environment: development}
	for _, c := range []struct {
		command string
		env     func() map[string]string
		secrets []string
	}{
		{"serve", validEnv, []string{"DATABASE_URL", "STAFF_DATABASE_URL", "VALKEY_URL", "API_KEY_PEPPER", "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT", "CUSTOMER_CSRF_KEY"}},
		{"edge", edgeEnv, []string{"DATABASE_URL", "VALKEY_URL", "API_KEY_PEPPER", "AUTH_CACHE_MAC_KEY", "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT"}},
		{"api", apiEnv, []string{"DATABASE_URL", "VALKEY_URL", "API_KEY_PEPPER", "CUSTOMER_SESSION_KEY", "CUSTOMER_CSRF_KEY", "CUSTOMER_TOTP_KEY"}},
		{"admin", adminEnv, []string{"STAFF_DATABASE_URL", "VALKEY_URL", "STAFF_SESSION_KEY", "STAFF_CSRF_KEY", "STAFF_TOTP_KEY"}},
		{"staff", staffEnv, []string{"STAFF_DATABASE_URL"}},
		{"rotate", rotateEnv, []string{"STAFF_DATABASE_URL", "DATABASE_URL", "STAFF_TOTP_KEY", "STAFF_TOTP_KEY_PREVIOUS", "CUSTOMER_TOTP_KEY"}},
		{"worker", workerEnv, []string{"WORKER_DATABASE_URL", "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT", "GATEWAY_ADMIN_USERNAME", "GATEWAY_ADMIN_PASSWORD"}},
		{"migrate", func() map[string]string { return maps.Clone(migrate) }, []string{"MIGRATE_DATABASE_URL"}},
		{"seed", seedEnv, []string{"MIGRATE_DATABASE_URL", "API_KEY_PEPPER"}},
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
			if c.command == "seed" || c.command == "serve" { // both run in development only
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
