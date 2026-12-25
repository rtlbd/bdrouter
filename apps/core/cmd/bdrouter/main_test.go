package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const secretMarker = "s3cr3t-marker"

type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// command runs one bdrouter command to its end.
func command(ctx context.Context, env map[string]string, args ...string) (code int, stdout, stderr string) {
	var out, errOut output
	code = run(ctx, args, environment{getenv: func(name string) string { return env[name] }, stdout: &out, stderr: &errOut})
	return code, out.String(), errOut.String()
}

func TestCommandsWithoutWork(t *testing.T) {
	cases := []struct {
		args []string
		code int
		text string
	}{
		{[]string{"staff"}, exitFailure, "a command is missing"},
		{[]string{"staff", "create", "-email", "a@example.invalid", "-role", "owner"}, exitFailure, "STAFF_DATABASE_URL is required"},
		{nil, exitUsage, "Usage:"},
		{[]string{"unknown"}, exitUsage, `unknown command "unknown"`},
		{[]string{"serve", "extra"}, exitUsage, "takes no arguments"},
		{[]string{"serve"}, exitFailure, "DATABASE_URL is required"},
		{[]string{"serve"}, exitFailure, "GATEWAY_ADMIN_PASSWORD is required"},
		{[]string{"edge"}, exitFailure, "API_KEY_PEPPER is required"},
		{[]string{"api"}, exitFailure, "CUSTOMER_SESSION_KEY is required"},
		{[]string{"api", "extra"}, exitUsage, "takes no arguments"},
		{[]string{"admin"}, exitFailure, "STAFF_SESSION_KEY is required"},
		{[]string{"admin", "extra"}, exitUsage, "takes no arguments"},
		{[]string{"worker"}, exitFailure, "GATEWAY_ADMIN_PASSWORD is required"},
		{[]string{"migrate"}, exitFailure, "MIGRATE_DATABASE_URL is required"},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			code, stdout, stderr := command(t.Context(), nil, c.args...)
			if code != c.code || !strings.Contains(stderr, c.text) || stdout != "" {
				t.Errorf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
	if code, stdout, stderr := command(t.Context(), nil, "help"); code != exitOK || !strings.HasPrefix(stdout, "Usage:") || stderr != "" {
		t.Errorf("help: exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// adapterData has the files of the gateway adapter that hold what only it may know (ADR-04).
const adapterData = "../../internal/aigateway/bifrost/testdata/"

// closed returns the address of a database that does not answer, with a password that must not show.
func closed(role string) string {
	return fmt.Sprintf("postgres://%s:%s@127.0.0.1:1/bdrouter", role, "dev-only-"+secretMarker)
}

// serveEnv returns the settings of a serving process on free local ports, with the addresses of the
// database for customers, for the jobs and for staff.
func serveEnv(t *testing.T, appURL, workerURL, staffURL string) map[string]string {
	t.Helper()
	key, err := os.ReadFile(adapterData + "profile-key") // a valid one that contains secretMarker
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"BDROUTER_ENVIRONMENT":                "development",
		"DATABASE_URL":                        appURL,
		"WORKER_DATABASE_URL":                 workerURL,
		"STAFF_DATABASE_URL":                  staffURL,
		"API_KEY_PEPPER":                      "dev-only-pepper-" + secretMarker,
		"GATEWAY_BASE_URL":                    "http://127.0.0.1:1",
		"GATEWAY_PROFILE_KEY_MANAGED_DEFAULT": strings.TrimSpace(string(key)),
		"GATEWAY_CANARY_PROVIDER":             "a-provider",
		"GATEWAY_ADMIN_USERNAME":              "dev-only-admin",
		"GATEWAY_ADMIN_PASSWORD":              "dev-only-" + secretMarker,
		"LOG_LEVEL":                           "debug",
		"VALKEY_URL":                          "valkey://core:dev-only-" + secretMarker + "@127.0.0.1:1",
		"CONSOLE_BASE_URL":                    "http://localhost:3000",
		"ADMIN_BASE_URL":                      "http://localhost:3001",
		"MAIL_SMTP_ADDR":                      "127.0.0.1:1",
		"MAIL_FROM":                           "no-reply@example.invalid",
		"AUDIT_HEAD_FILE":                     filepath.Join(t.TempDir(), "heads.jsonl"),
	}
	for _, name := range append(customerAndStaffKeys, "AUTH_CACHE_MAC_KEY") {
		env[name] = "dev-only-" + name + "-0123456789abcdef-" + secretMarker
	}
	for _, name := range []string{"INFERENCE", "MANAGEMENT", "ADMIN", "INTERNAL"} {
		free, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		env[name+"_LISTEN_ADDR"] = free.Addr().String()
		_ = free.Close()
	}
	return env
}

var (
	customerKeys = []string{"CUSTOMER_SESSION_KEY", "CUSTOMER_CSRF_KEY", "CUSTOMER_TOTP_KEY"}
	staffKeys    = []string{"STAFF_SESSION_KEY", "STAFF_CSRF_KEY", "STAFF_TOTP_KEY"}
	gatewayAdmin = []string{"GATEWAY_ADMIN_USERNAME", "GATEWAY_ADMIN_PASSWORD"}

	customerAndStaffKeys = slices.Concat(customerKeys, staffKeys)
)

// foreign has the secrets that each process refuses (docs/SECURITY.md, section 10.3).
var foreign = map[string][]string{
	"edge":   slices.Concat(customerKeys, staffKeys, gatewayAdmin, []string{"STAFF_DATABASE_URL", "WORKER_DATABASE_URL"}),
	"api":    slices.Concat(staffKeys, gatewayAdmin, []string{"STAFF_DATABASE_URL", "WORKER_DATABASE_URL", "AUTH_CACHE_MAC_KEY", "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT"}),
	"admin":  slices.Concat(customerKeys, gatewayAdmin, []string{"DATABASE_URL", "WORKER_DATABASE_URL", "AUTH_CACHE_MAC_KEY", "API_KEY_PEPPER", "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT"}),
	"worker": slices.Concat(customerKeys, staffKeys, []string{"DATABASE_URL", "STAFF_DATABASE_URL", "AUTH_CACHE_MAC_KEY", "API_KEY_PEPPER", "VALKEY_URL"}),
}

// envOf turns the settings of "bdrouter serve" into those of one of its parts.
func envOf(process string, env map[string]string) map[string]string {
	env = maps.Clone(env)
	for _, name := range foreign[process] {
		delete(env, name)
	}
	return env
}

func edgeEnv(env map[string]string) map[string]string   { return envOf("edge", env) }
func workerEnv(env map[string]string) map[string]string { return envOf("worker", env) }

func startServe(t *testing.T, env map[string]string) (stop func() (int, string)) {
	t.Helper()
	return start(t, env, "serve")
}

// start runs a command until the returned function stops it. That function returns the exit
// code and everything the process printed.
func start(t *testing.T, env map[string]string, name string) (stop func() (int, string)) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	type result struct {
		code int
		text string
	}
	done := make(chan result, 1)
	go func() {
		code, stdout, stderr := command(ctx, env, name)
		done <- result{code, stdout + stderr}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := net.Dial("tcp", env["INTERNAL_LISTEN_ADDR"])
		if err == nil {
			_ = conn.Close()
			break
		}
		select {
		case r := <-done:
			t.Fatalf("%s ended with code %d: %s", name, r.code, r.text)
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not listen", name)
		}
	}
	return func() (int, string) {
		cancel()
		r := <-done
		return r.code, r.text
	}
}

func get(t *testing.T, addr, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}

func readiness(t *testing.T, env map[string]string) (int, map[string]string) {
	t.Helper()
	code, body := get(t, env["INTERNAL_LISTEN_ADDR"], "/readyz")
	var answer struct{ Checks map[string]string }
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatal(err)
	}
	return code, answer.Checks
}

// A key in a form that the gateway would silently replace stops the start, so that nobody
// takes the deployment for a good one.
func TestServeRefusesAKeyThatTheGatewayWouldReplace(t *testing.T) {
	env := serveEnv(t, closed(config.RoleApp), closed(config.RoleWorker), closed(config.RoleStaff))
	env["GATEWAY_PROFILE_KEY_MANAGED_DEFAULT"] = "dev-only-key-" + secretMarker
	code, stdout, stderr := command(t.Context(), env, "serve")
	if code != exitFailure || stdout != "" || !strings.Contains(stderr, "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT must start with") ||
		strings.Contains(stderr, secretMarker) {
		t.Errorf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// The placeholders of .env.example are public. Every process needs a word before it takes them.
func TestDevelopmentSecretsNeedDevelopment(t *testing.T) {
	env := serveEnv(t, closed(config.RoleApp), closed(config.RoleWorker), closed(config.RoleStaff))
	env["MIGRATE_DATABASE_URL"] = closed(config.RoleOwner)
	env["BDROUTER_ENVIRONMENT"] = "staging"
	for _, name := range []string{"serve", "edge", "api", "admin", "worker", "migrate"} {
		code, stdout, stderr := command(t.Context(), env, name)
		if code != exitFailure || stdout != "" || !strings.Contains(stderr, "DATABASE_URL has a development secret") || strings.Contains(stderr, secretMarker) {
			t.Errorf("%s: exit code %d, stdout %q, stderr %q", name, code, stdout, stderr)
		}
	}
	// A variable that two parts of the process read is reported once.
	if _, _, stderr := command(t.Context(), env, "serve"); strings.Count(stderr, "\nDATABASE_URL has") != 1 {
		t.Errorf("serve: %s", stderr)
	}
}

func listens(addr string) bool {
	conn, err := net.Dial("tcp", addr)
	if err == nil {
		_ = conn.Close()
	}
	return err == nil
}

// Each process has the listeners and the dependencies of its own part only.
func TestEachProcessIsAPart(t *testing.T) {
	for _, c := range []struct {
		name   string
		public []string
		checks map[string]string
		jobs   int
	}{
		{"serve", []string{"INFERENCE", "MANAGEMENT", "ADMIN"}, map[string]string{"postgres": "unavailable", "postgres_staff": "unavailable", "postgres_worker": "unavailable", "gateway": "unavailable"}, 6},
		{"edge", []string{"INFERENCE"}, map[string]string{"postgres": "unavailable", "gateway": "unavailable"}, 0},
		{"api", []string{"MANAGEMENT"}, map[string]string{"postgres": "unavailable"}, 1},
		{"admin", []string{"ADMIN"}, map[string]string{"postgres": "unavailable"}, 0},
		{"worker", nil, map[string]string{"postgres": "unavailable"}, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := envOf(c.name, serveEnv(t, closed(config.RoleApp), closed(config.RoleWorker), closed(config.RoleStaff)))
			stop := start(t, env, c.name)
			if code, checks := readiness(t, env); code != 503 || !maps.Equal(checks, c.checks) {
				t.Errorf("/readyz: %d %v", code, checks)
			}
			for _, name := range []string{"INFERENCE", "MANAGEMENT", "ADMIN"} {
				if got, want := listens(env[name+"_LISTEN_ADDR"]), slices.Contains(c.public, name); got != want {
					t.Errorf("%s listens: %t, want %t", name, got, want)
				}
			}
			code, text := stop()
			if code != exitOK || strings.Contains(text, secretMarker) || strings.Count(text, `"msg":"job started"`) != c.jobs {
				t.Errorf("exit code %d, output %s", code, text)
			}
		})
	}
}

// With the environment of "bdrouter serve" no part of it starts, and each names every secret that
// it must not have.
func TestAPartRefusesTheSecretsOfTheOthers(t *testing.T) {
	env := serveEnv(t, closed(config.RoleApp), closed(config.RoleWorker), closed(config.RoleStaff))
	for name, secrets := range foreign {
		code, stdout, stderr := command(t.Context(), env, name)
		if code != exitFailure || stdout != "" || strings.Contains(stderr, secretMarker) || strings.Count(stderr, "must not be given") != len(secrets) {
			t.Errorf("%s: exit code %d, stdout %q, stderr %q", name, code, stdout, stderr)
		}
		for _, secret := range secrets {
			if !strings.Contains(stderr, secret+` must not be given to "bdrouter `+name+`"`) {
				t.Errorf("%s says nothing about %s", name, secret)
			}
		}
	}
}

// Core starts, and says that it is alive but not ready, while its dependencies are down.
func TestServeWithoutDependencies(t *testing.T) {
	env := serveEnv(t, closed(config.RoleApp), closed(config.RoleWorker), closed(config.RoleStaff))
	stop := startServe(t, env)

	if code, body := get(t, env["INTERNAL_LISTEN_ADDR"], "/healthz"); code != 200 {
		t.Errorf("/healthz: %d %s", code, body)
	}
	if code, checks := readiness(t, env); code != 503 || checks["postgres"] != "unavailable" || checks["gateway"] != "unavailable" {
		t.Errorf("/readyz: %d %v", code, checks)
	}
	if code, _, stderr := command(t.Context(), env, "healthcheck"); code != exitFailure || !strings.Contains(stderr, "not ready (HTTP 503)") {
		t.Errorf("healthcheck: %d %s", code, stderr)
	}
	for name, format := range map[string]string{"INFERENCE": `"type":"not_found_error"`, "MANAGEMENT": "urn:bdrouter:problem:", "ADMIN": "urn:bdrouter:problem:"} {
		// The internal endpoints must not exist on a public listener.
		for _, path := range []string{"/nothing", "/healthz", "/readyz", "/metrics"} {
			if code, body := get(t, env[name+"_LISTEN_ADDR"], path); code != 404 || !strings.Contains(body, format) {
				t.Errorf("%s %s: %d %s", name, path, code, body)
			}
		}
	}
	if code, body := get(t, env["INTERNAL_LISTEN_ADDR"], "/metrics"); code != 200 ||
		!strings.Contains(body, `bdrouter_http_requests_total{method="GET",route="unmatched",status="404",surface="inference"} 4`) {
		t.Errorf("/metrics: %d %s", code, body)
	}

	code, text := stop()
	if code != exitOK {
		t.Errorf("exit code %d", code)
	}
	if strings.Contains(text, secretMarker) {
		t.Errorf("a secret was printed: %s", text)
	}
	for line := range strings.Lines(text) {
		if !json.Valid([]byte(line)) {
			t.Errorf("not a structured log line: %s", line)
		}
	}
}
