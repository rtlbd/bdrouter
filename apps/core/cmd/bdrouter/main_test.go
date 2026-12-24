package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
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
		{[]string{"edge"}, exitNotAvailable, "not available until Phase 2"},
		{[]string{"worker"}, exitNotAvailable, "not available until Phase 2"},
		{[]string{"api"}, exitNotAvailable, "not available until Phase 3"},
		{[]string{"admin"}, exitNotAvailable, "not available until Phase 3"},
		{[]string{"staff", "create"}, exitNotAvailable, "not available until Phase 3"},
		{nil, exitUsage, "Usage:"},
		{[]string{"unknown"}, exitUsage, `unknown command "unknown"`},
		{[]string{"serve", "extra"}, exitUsage, "takes no arguments"},
		{[]string{"serve"}, exitFailure, "DATABASE_URL is required"},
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

// serveEnv returns the settings of a serving process on free local ports.
func serveEnv(t *testing.T, databaseURL string) map[string]string {
	t.Helper()
	key, err := os.ReadFile(adapterData + "profile-key") // a valid one that contains secretMarker
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"DATABASE_URL":                        databaseURL,
		"API_KEY_PEPPER":                      "dev-only-pepper-" + secretMarker,
		"GATEWAY_BASE_URL":                    "http://127.0.0.1:1",
		"GATEWAY_PROFILE_KEY_MANAGED_DEFAULT": strings.TrimSpace(string(key)),
		"GATEWAY_CANARY_PROVIDER":             "a-provider",
		"LOG_LEVEL":                           "debug",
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

// startServe runs "bdrouter serve" until the returned function stops it. That function
// returns the exit code and everything the process printed.
func startServe(t *testing.T, env map[string]string) (stop func() (int, string)) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	type result struct {
		code int
		text string
	}
	done := make(chan result, 1)
	go func() {
		code, stdout, stderr := command(ctx, env, "serve")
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
			t.Fatalf("serve ended with code %d: %s", r.code, r.text)
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("serve does not listen")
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
	env := serveEnv(t, fmt.Sprintf("postgres://app:%s@127.0.0.1:1/bdrouter", secretMarker))
	env["GATEWAY_PROFILE_KEY_MANAGED_DEFAULT"] = "dev-only-key-" + secretMarker
	code, stdout, stderr := command(t.Context(), env, "serve")
	if code != exitFailure || stdout != "" || !strings.Contains(stderr, "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT must start with") ||
		strings.Contains(stderr, secretMarker) {
		t.Errorf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// Core starts, and says that it is alive but not ready, while its dependencies are down.
func TestServeWithoutDependencies(t *testing.T) {
	env := serveEnv(t, fmt.Sprintf("postgres://app:%s@127.0.0.1:1/bdrouter", secretMarker))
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
