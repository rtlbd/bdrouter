package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// bootTimeout is generous: a first start runs several hundred migrations, which
// takes about 13 s on an idle machine and longer when stacks start in parallel.
const bootTimeout = 2 * time.Minute

// Options says how a stack differs from the committed gateway configuration. The
// zero value is deploy/bifrost/config.json as it is, with the development values
// of .env.example.
type Options struct {
	// Patch is applied to deploy/bifrost/config.json.
	Patch []PatchOp
	// Env adds or replaces environment variables of Bifrost.
	Env map[string]string
	// UnsetEnv leaves variables out.
	UnsetEnv []string
	// Files are mounted read-only at /app/variant/<name>, for example a datasheet
	// to which Patch points a file:// URL.
	Files map[string][]byte
	// EmptyDatabase makes the start of a new stack a true first start. Otherwise
	// the database is the one that a first start with the template leaves behind,
	// which saves the 13 s of Bifrost's migrations. Needed with another
	// BIFROST_ENCRYPTION_KEY. Reconfigure ignores it.
	EmptyDatabase bool
}

// Boot is the outcome of one start of Bifrost.
type Boot struct {
	Healthy  bool
	ExitCode int           // Set when the process ended. -1 when it was neither healthy nor ended in time.
	Took     time.Duration // Until /health answered 200, or until the exit was seen.
}

// Stack is a running set of PostgreSQL, Bifrost and the mock upstream on a
// network without egress. A forwarder container publishes their ports to the
// test process on 127.0.0.1.
type Stack struct {
	Postgres *Container
	Bifrost  *Container
	Mock     *Mock
	// FirstBoot is the start of Bifrost that came with the stack.
	FirstBoot Boot

	name       string
	network    string
	dataVolume string
	shared     bool
	addresses  map[string]string // Service name to host:port.

	mu    sync.Mutex
	env   map[string]string // What Bifrost currently runs with.
	admin *Admin
}

const baseName = "base"

type sharedStack struct {
	once  sync.Once
	stack *Stack
	err   error
}

// Base returns the stack that runs the unchanged template. All tests of the
// process share it, so a test must leave it as it found it.
func Base(t testing.TB) *Stack {
	t.Helper()
	return Shared(t, baseName, Options{EmptyDatabase: true})
}

// Shared returns the stack of that name and starts it on first use. Every caller
// of one name must pass the same options. A shared stack cannot be stopped,
// killed or reconfigured. It is removed at the end of the run.
func Shared(t testing.TB, name string, opts Options) *Stack {
	t.Helper()
	stack, err := shared(name, opts)
	if err != nil {
		t.Fatalf("shared stack %q: %v", name, err)
	}
	return stack
}

func shared(name string, opts Options) (*Stack, error) {
	current.mu.Lock()
	entry := current.shared[name]
	if entry == nil {
		entry = &sharedStack{}
		current.shared[name] = entry
	}
	current.mu.Unlock()
	entry.once.Do(func() {
		if entry.stack, entry.err = start(name, opts); entry.err != nil {
			return
		}
		entry.stack.shared = true
		if entry.err = entry.stack.requireHealthy(entry.stack.FirstBoot); entry.err == nil && name == baseName {
			entry.err = entry.stack.dumpDatabase()
		}
	})
	return entry.stack, entry.err
}

func dumpPath() string { return filepath.Join(current.scratch, "database.dump") }

// dumpDatabase saves the database of the base stack before any test has used it.
func (s *Stack) dumpDatabase() error {
	const inContainer = "/tmp/database.dump"
	if _, err := s.Postgres.Exec("pg_dump", "--username", "postgres", "--format", "custom", "--file", inContainer, "bifrost"); err != nil {
		return err
	}
	_, err := docker("cp", s.Postgres.Name+":"+inContainer, dumpPath())
	return err
}

func (s *Stack) restoreDatabase() error {
	const inContainer = "/tmp/database.dump"
	if _, err := docker("cp", dumpPath(), s.Postgres.Name+":"+inContainer); err != nil {
		return err
	}
	_, err := s.Postgres.Exec("pg_restore", "--username", "postgres", "--exit-on-error", "--dbname", "bifrost", inContainer)
	return err
}

// New starts a stack that belongs to this test and is removed with it. It takes
// a few seconds, once the base stack runs. To test several configurations, start
// one stack and call Reconfigure, which takes about one second.
func New(t testing.TB, opts Options) *Stack {
	t.Helper()
	s := NewUnchecked(t, opts)
	if err := s.requireHealthy(s.FirstBoot); err != nil {
		t.Fatal(err)
	}
	return s
}

// NewUnchecked is New for a configuration with which Bifrost may refuse to
// start. It returns when Bifrost is healthy or has exited; see Stack.FirstBoot.
func NewUnchecked(t testing.TB, opts Options) *Stack {
	t.Helper()
	s, err := start(t.Name(), opts)
	if s != nil {
		t.Cleanup(func() {
			if t.Failed() {
				s.saveLogs()
			}
			if err := s.remove(); err != nil {
				t.Errorf("remove the stack: %v", err)
			}
		})
	}
	if err != nil {
		t.Fatalf("start a stack: %v", err)
	}
	return s
}

// Reconfigure replaces the Bifrost container by one with other options. The
// database stays, which is what a deployment with a changed configuration does.
// The options replace those of the start; they do not add to them.
func (s *Stack) Reconfigure(t testing.TB, opts Options) Boot {
	t.Helper()
	boot := s.ReconfigureUnchecked(t, opts)
	if err := s.requireHealthy(boot); err != nil {
		t.Fatal(err)
	}
	return boot
}

// ReconfigureUnchecked is Reconfigure for a configuration with which Bifrost may
// refuse to start.
func (s *Stack) ReconfigureUnchecked(t testing.TB, opts Options) Boot {
	t.Helper()
	s.mustOwn(t)
	if err := s.Bifrost.do("stop"); err != nil {
		t.Fatal(err)
	}
	if t.Failed() { // The log would be gone with the container.
		s.saveLogs()
	}
	if _, err := docker("rm", "--force", s.Bifrost.Name); err != nil {
		t.Fatal(err)
	}
	boot, err := s.runBifrost(opts)
	if err != nil {
		t.Fatal(err)
	}
	return boot
}

var notInNames = regexp.MustCompile(`[^a-zA-Z0-9]+`)

// start may return a stack also with an error, so that the caller can remove it.
func start(name string, opts Options) (*Stack, error) {
	if !opts.EmptyDatabase {
		if _, err := shared(baseName, Options{EmptyDatabase: true}); err != nil {
			return nil, fmt.Errorf("the base stack, whose database is copied: %w", err)
		}
	}
	current.mu.Lock()
	current.stacks++
	number := current.stacks
	current.mu.Unlock()
	name = notInNames.ReplaceAllString(name, "-")
	prefix := fmt.Sprintf("%s-%02d-%.40s", current.id, number, name)

	s := &Stack{name: name, network: prefix, dataVolume: prefix + "-data", addresses: map[string]string{}}
	container := func(service string) *Container { return &Container{Name: prefix + "-" + service, stack: s} }
	s.Postgres, s.Bifrost, s.Mock = container("postgres"), container("bifrost"), &Mock{Container: container("mock")}

	label := "--label=" + labelName + "=" + current.id
	// Isolated: not even the host has an address on this network.
	_, err := docker("network", "create", label, "--internal",
		"--opt", "com.docker.network.bridge.gateway_mode_ipv4=isolated", s.network)
	if err != nil {
		return s, err
	}
	run := func(c *Container, args ...string) error {
		_, err := docker(append([]string{"run", "--detach", label, "--name", c.Name, "--network", s.network}, args...)...)
		return err
	}
	// The image runs init.sql once, before it listens on TCP. It is the script
	// that creates the roles and databases of the development environment.
	compose := repoPath("deploy/compose/postgres")
	databaseEnv := map[string]string{}
	for name, value := range current.env {
		if strings.HasSuffix(name, "_PASSWORD") {
			databaseEnv[name] = value
		}
	}
	postgres := append([]string{"--network-alias", "postgres",
		"--volume", compose + "/pg_hba.conf:/etc/postgresql/pg_hba.conf:ro",
		"--volume", compose + "/init.sql:/docker-entrypoint-initdb.d/init.sql:ro"}, envArgs(databaseEnv)...)
	forwarder := container("forwarder")
	forward := func() error {
		// Created on the ordinary network, which publishes ports, then joined to
		// the internal one. It relays to these three targets only.
		_, err := docker("create", label, "--name", forwarder.Name,
			"--publish", "127.0.0.1::8080", "--publish", "127.0.0.1::8090", "--publish", "127.0.0.1::5432",
			current.mockImage, "forward", ":8080=bifrost:8080", ":8090=mock-upstream:8080", ":5432=postgres:5432")
		if err != nil {
			return err
		}
		if _, err := docker("network", "connect", s.network, forwarder.Name); err != nil {
			return err
		}
		return forwarder.do("start")
	}
	err = inParallel(
		func() error {
			return run(s.Postgres, append(postgres, postgresImage, "postgres", "-c", "hba_file=/etc/postgresql/pg_hba.conf")...)
		},
		func() error {
			return run(s.Mock.Container, "--network-alias", "mock-upstream", current.mockImage, "serve")
		},
		forward,
	)
	if err != nil {
		return s, err
	}
	for service, port := range map[string]string{"bifrost": "8080", "mock": "8090", "postgres": "5432"} {
		if s.addresses[service], err = docker("port", forwarder.Name, port); err != nil {
			return s, err
		}
	}
	if err := s.waitForPostgres(); err != nil {
		return s, err
	}
	if !opts.EmptyDatabase {
		if err := s.restoreDatabase(); err != nil {
			return s, err
		}
	}
	if _, err := docker("volume", "create", label, s.dataVolume); err != nil {
		return s, err
	}
	s.FirstBoot, err = s.runBifrost(opts)
	return s, err
}

func inParallel(steps ...func() error) error {
	errs := make([]error, len(steps))
	var all sync.WaitGroup
	for i, step := range steps {
		all.Go(func() { errs[i] = step() })
	}
	all.Wait()
	return errors.Join(errs...)
}

// runBifrost starts a new Bifrost container the way the Compose file does.
func (s *Stack) runBifrost(opts Options) (Boot, error) {
	template := repoPath("deploy/bifrost/config.json")
	config := template
	if len(opts.Patch) > 0 || len(opts.Files) > 0 {
		// Bind mounts: the files must exist as long as the container.
		dir, err := os.MkdirTemp(current.scratch, "")
		if err != nil {
			return Boot{}, err
		}
		if err := os.Mkdir(filepath.Join(dir, "variant"), 0o755); err != nil { //nolint:gosec // G301: uid 1000 of the container reads it.
			return Boot{}, err
		}
		for name, data := range opts.Files {
			if err := writePublic(filepath.Join(dir, "variant", name), data); err != nil {
				return Boot{}, err
			}
		}
		data, err := os.ReadFile(template) //nolint:gosec // G304: a fixed file of this repository.
		if err != nil {
			return Boot{}, err
		}
		if data, err = applyPatch(data, opts.Patch); err != nil {
			return Boot{}, fmt.Errorf("patch deploy/bifrost/config.json: %w", err)
		}
		config = filepath.Join(dir, "config.json")
		if err := errors.Join(writePublic(config, data), os.Chmod(dir, 0o755)); err != nil { //nolint:gosec // G302: as above.
			return Boot{}, err
		}
	}
	env := map[string]string{}
	for name, value := range current.env {
		if name == "MOCK_UPSTREAM_API_KEY" || strings.HasPrefix(name, "BIFROST_") {
			env[name] = value
		}
	}
	maps.Copy(env, opts.Env)
	for _, name := range opts.UnsetEnv {
		delete(env, name)
	}
	args := []string{"run", "--detach", "--label=" + labelName + "=" + current.id, "--name", s.Bifrost.Name,
		"--network", s.network, "--network-alias", "bifrost",
		"--read-only", "--tmpfs", "/tmp", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
		"--volume", s.dataVolume + ":/app/data",
		"--volume", config + ":/app/data/config.json:ro",
		"--volume", repoPath("deploy/bifrost/datasheets") + ":/app/datasheets:ro",
	}
	if len(opts.Files) > 0 {
		args = append(args, "--volume", filepath.Join(filepath.Dir(config), "variant")+":/app/variant:ro")
	}
	args = append(append(args, envArgs(env)...), current.pin.Image)
	started := time.Now()
	if _, err := docker(args...); err != nil {
		return Boot{}, err
	}
	s.mu.Lock()
	s.env = env
	s.mu.Unlock()
	return s.waitForBoot(started, bootTimeout)
}

func writePublic(path string, data []byte) error {
	return errors.Join(os.WriteFile(path, data, 0o600), os.Chmod(path, 0o644)) //nolint:gosec // G302: uid 1000 of the container reads it.
}

func (s *Stack) waitForPostgres() error {
	deadline := time.Now().Add(time.Minute)
	for {
		conn, err := s.connect()
		if err == nil {
			return conn.Close(context.Background())
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("PostgreSQL did not become ready: %w", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitForBoot returns when Bifrost answers /health with 200 or has exited.
func (s *Stack) waitForBoot(started time.Time, timeout time.Duration) (Boot, error) {
	s.mu.Lock()
	s.admin = nil // A start with another admin password ends all sessions.
	s.mu.Unlock()
	for polls := 1; ; polls++ {
		if s.healthy() {
			return Boot{Healthy: true, Took: time.Since(started)}, nil
		}
		if polls%10 == 0 {
			if code, exited, err := s.Bifrost.exited(); exited || err != nil {
				return Boot{ExitCode: code, Took: time.Since(started)}, err
			}
		}
		if time.Since(started) > timeout {
			return Boot{ExitCode: -1, Took: time.Since(started)}, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *Stack) healthy() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := s.TrySend(ctx, Request{Method: http.MethodGet, Path: "/health", Bare: true})
	return err == nil && resp.Status == http.StatusOK
}

func (s *Stack) requireHealthy(boot Boot) error {
	if boot.Healthy {
		return nil
	}
	logs, _ := s.Bifrost.logs()
	return fmt.Errorf("bifrost did not become healthy (exit code %d after %s); its last log lines:\n%s",
		boot.ExitCode, boot.Took.Round(time.Millisecond), lastLines(logs, 15))
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// VirtualKey is the value of the managed-default virtual key in the environment
// that Bifrost was last started with.
func (s *Stack) VirtualKey() string { return s.Env("BIFROST_VK_MANAGED_DEFAULT") }

// BifrostURL is where the test process reaches Bifrost, for a client that is not the harness.
func (s *Stack) BifrostURL() string { return "http://" + s.addresses["bifrost"] }

// MockURL is where the test process reaches the mock upstream.
func (s *Stack) MockURL() string { return "http://" + s.addresses["mock"] }

// Env returns an environment variable that Bifrost was last started with.
func (s *Stack) Env(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.env[name]
}

// DB opens a read-only connection to Bifrost's database, as the role bifrost.
func (s *Stack) DB(t testing.TB) *pgx.Conn {
	t.Helper()
	conn, err := s.connect()
	if err != nil {
		t.Fatalf("connect to Bifrost's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// QueryStrings runs a read-only query on Bifrost's database and returns every
// value as text, NULL as "".
func (s *Stack) QueryStrings(t testing.TB, query string, args ...any) [][]string {
	t.Helper()
	// The simple protocol returns every column in its text form.
	rows, err := s.DB(t).Query(t.Context(), query, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		var row []string
		for _, value := range rows.RawValues() {
			row = append(row, string(value))
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func (s *Stack) connect() (*pgx.Conn, error) {
	config, err := pgx.ParseConfig("sslmode=disable dbname=bifrost user=bifrost")
	if err != nil {
		return nil, err
	}
	host, port, _ := strings.Cut(s.addresses["postgres"], ":")
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, err
	}
	config.Host, config.Port, config.Password = host, uint16(number), current.env["BIFROST_DB_PASSWORD"]
	config.RuntimeParams["default_transaction_read_only"] = "on"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return pgx.ConnectConfig(ctx, config)
}

func (s *Stack) mustOwn(t testing.TB) {
	t.Helper()
	if s.shared {
		t.Fatalf("stack %q is shared: a test that stops or reconfigures a stack must start its own with New", s.name)
	}
}

func (s *Stack) containers() []*Container {
	return []*Container{s.Postgres, s.Bifrost, s.Mock.Container, {Name: s.network + "-forwarder"}}
}

func (s *Stack) saveLogs() {
	_ = os.MkdirAll(logsDir(), 0o755) //nolint:gosec // G301: test output without secrets.
	for _, c := range s.containers() {
		if logs, err := c.logs(); err == nil {
			// Appended: Reconfigure saves the log of the container it replaces.
			file, err := os.OpenFile(filepath.Join(logsDir(), c.Name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644) //nolint:gosec // G302: as above.
			if err == nil {
				_, _ = file.WriteString(logs)
				_ = file.Close()
			}
		}
	}
}

func (s *Stack) remove() error {
	args := []string{"rm", "--force", "--volumes"}
	for _, c := range s.containers() {
		args = append(args, c.Name)
	}
	var errs []error
	for _, args := range [][]string{args, {"volume", "rm", "--force", s.dataVolume}, {"network", "rm", s.network}} {
		_, err := docker(args...)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Container is one container of a stack.
type Container struct {
	Name string

	stack *Stack
}

func (c *Container) do(command string, args ...string) error {
	_, err := docker(append(append([]string{command}, args...), c.Name)...)
	return err
}

func (c *Container) change(t testing.TB, command string, args ...string) {
	t.Helper()
	c.stack.mustOwn(t)
	if err := c.do(command, args...); err != nil {
		t.Fatal(err)
	}
}

// Exited reports whether the process has ended, and its exit code.
func (c *Container) Exited(t testing.TB) (code int, exited bool) {
	t.Helper()
	code, exited, err := c.exited()
	if err != nil {
		t.Fatal(err)
	}
	return code, exited
}

func (c *Container) exited() (code int, exited bool, err error) {
	state, err := docker("inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", c.Name)
	if err != nil {
		return 0, false, err
	}
	number, exited := strings.CutPrefix(state, "exited ")
	if !exited {
		return 0, false, nil
	}
	code, err = strconv.Atoi(number)
	return code, true, err
}

// Stop sends SIGTERM and waits for the end of the process. Docker sends SIGKILL
// after 30 s.
func (c *Container) Stop(t testing.TB) {
	t.Helper()
	c.change(t, "stop", "--timeout", "30")
}

// Kill sends SIGKILL.
func (c *Container) Kill(t testing.TB) {
	t.Helper()
	c.change(t, "kill")
}

// Pause freezes every process of the container: connections stay open, but
// nothing is answered any more. Unpause ends it.
func (c *Container) Pause(t testing.TB) {
	t.Helper()
	c.change(t, "pause")
}

// Unpause resumes a paused container.
func (c *Container) Unpause(t testing.TB) {
	t.Helper()
	c.change(t, "unpause")
}

// Start starts a stopped container again and waits until it is ready.
func (c *Container) Start(t testing.TB) Boot {
	t.Helper()
	started := time.Now()
	c.change(t, "start")
	switch c {
	case c.stack.Bifrost:
		boot, err := c.stack.waitForBoot(started, bootTimeout)
		if err == nil {
			err = c.stack.requireHealthy(boot)
		}
		if err != nil {
			t.Fatal(err)
		}
		return boot
	case c.stack.Postgres:
		if err := c.stack.waitForPostgres(); err != nil {
			t.Fatal(err)
		}
	}
	return Boot{Healthy: true, Took: time.Since(started)}
}

// Restart is Stop and Start.
func (c *Container) Restart(t testing.TB) Boot {
	t.Helper()
	c.Stop(t)
	return c.Start(t)
}

// Logs returns what the container has written so far.
func (c *Container) Logs(t testing.TB) string {
	t.Helper()
	logs, err := c.logs()
	if err != nil {
		t.Fatal(err)
	}
	return logs
}

func (c *Container) logs() (string, error) {
	return combinedLogs(c.Name)
}

// Exec runs a command in the container and returns its output. The mock's image
// has no shell and no tools.
func (c *Container) Exec(command ...string) (string, error) {
	return docker(append([]string{"exec", c.Name}, command...)...)
}

// Lookup returns the value at a dotted path of decoded JSON, or nil:
// Lookup(v, "choices.0.message.content").
func Lookup(v any, path string) any {
	for key := range strings.SplitSeq(path, ".") {
		switch node := v.(type) {
		case map[string]any:
			v = node[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(node) {
				return nil
			}
			v = node[i]
		default:
			return nil
		}
	}
	return v
}

func decodeJSON(data []byte) (any, error) {
	var v any
	err := json.Unmarshal(data, &v)
	return v, err
}
