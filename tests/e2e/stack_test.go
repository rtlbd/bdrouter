//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// jobInterval is the pause between two rounds of every background job of Core.
const jobInterval = time.Second

const (
	repo        = "../.."
	composeFile = "deploy/compose/docker-compose.dev.yml"
	gatewayFile = "tests/e2e/gateway.compose.yml" // puts the configuration of these tests into the gateway
	resultsDir  = repo + "/tests/results/e2e"
)

// stack is the development environment of the Compose file under a name of its own, with
// free ports, the values of .env.example, a customer with credit and background jobs that hurry.
// The defaults of the jobs have tests of their own; here they would only cost time.
type stack struct {
	project string
	env     []string
	temp    string // has the configuration of the gateway

	management string    // base URL of the Management API
	admin      string    // base URL of the Admin API
	customer   *customer // who signed up when the stack was started
	staff      *visitor  // the first staff user, once a test has made one
	second     *visitor  // a second one, for what needs two people

	apiKey  string        // the first key of the customer
	core    string        // base URL of the Inference API
	mail    string        // base URL of the mail catcher
	mock    string        // base URL of the mock upstream
	db      *pgxpool.Pool // reads only
	gateway *pgxpool.Pool // the database of the gateway, to see what reached it
	owner   *pgxpool.Pool // lets time pass and stops Core at a step; never touches money
	worker  *pgxpool.Pool // ends connections of Core: this role may do so for the edge as well
	appURL  string        // the database as the edge sees it, for the replay test
}

var env *stack

func TestMain(m *testing.M) {
	code := 1
	s, err := newStack()
	if err == nil {
		var remove func() error
		if remove, err = s.removeAtEnd(); err == nil {
			if err = s.start(); err == nil {
				env = s
				code = m.Run()
			}
			err = errors.Join(err, writeResults(code), s.saveLogs(), remove())
		}
	}
	if s != nil {
		err = errors.Join(err, os.RemoveAll(s.temp))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		code = max(code, 1)
	}
	os.Exit(code)
}

func newStack() (*stack, error) {
	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	s := &stack{project: "bdre2e-" + hex.EncodeToString(id)}
	files := os.Getenv("COMPOSE_FILE") // may add an override file, as for scripts/check-dev-stack.sh
	if files == "" {
		files = composeFile
	}
	var err error
	if s.temp, err = os.MkdirTemp("", s.project+"-"); err != nil {
		return nil, err
	}
	if err := s.configureGateway(secondModel); err != nil {
		return s, err
	}
	s.env = append(os.Environ(), "COMPOSE_PROJECT_NAME="+s.project, "COMPOSE_FILE="+files+":"+gatewayFile, "E2E_GATEWAY_CONFIG="+s.gatewayConfig())
	for _, port := range []string{"INFERENCE", "MANAGEMENT", "ADMIN", "WEB", "ADMIN_WEB", "MAILPIT"} {
		s.env = append(s.env, port+"_PORT=0") // Docker chooses a free one.
	}
	for _, job := range []string{"SETTLEMENT", "OUTBOX", "SWEEPER", "RECONCILIATION", "AUDIT_EXPORT", "AUDIT_VERIFY", "CLEAN_UP",
		"ROUTE_PROBE", "GATEWAY_CHECK", "SPEND_CHECK"} {
		s.env = append(s.env, job+"_INTERVAL="+jobInterval.String())
	}
	s.env = append(s.env, "DRIFT_CHECK_INTERVAL=5s") // each check is a call that the mock upstream answers
	// The money tests start many requests at once and expect that nothing but the balance refuses
	// them. A test of the limits gives its organization a row in org_limits.
	s.env = append(s.env, "DEFAULT_ORG_REQUESTS_PER_MINUTE=100000", "DEFAULT_ORG_TOKENS_PER_MINUTE=1000000000",
		"DEFAULT_ORG_CONCURRENT_REQUESTS=1000")
	return s, os.MkdirAll(resultsDir, 0o755)
}

// secondModel is a model of the mock upstream that the tracked configuration of the gateway does not
// have. The mock answers any name.
const secondModel = "mock-chat-2"

func (s *stack) gatewayConfig() string { return filepath.Join(s.temp, "config.json") }

// configureGateway writes the tracked configuration, with more models of the mock upstream. The gateway
// reads it when its container is made.
func (s *stack) configureGateway(models ...any) error {
	text, err := os.ReadFile(repo + "/deploy/bifrost/config.json")
	if err != nil {
		return err
	}
	var config struct {
		Governance struct {
			VirtualKeys []struct {
				ProviderConfigs []struct {
					AllowedModels []any `json:"allowed_models"`
				} `json:"provider_configs"`
			} `json:"virtual_keys"`
		}
		Providers map[string]struct{ Keys []struct{ Models []any } }
	}
	if err := json.Unmarshal(text, &config); err != nil {
		return err
	}
	if keys := config.Governance.VirtualKeys; len(keys) != 1 || len(keys[0].ProviderConfigs) != 1 || len(config.Providers["mock-upstream"].Keys) != 1 {
		return errors.New("the configuration of the gateway has another form than these tests know")
	}
	var all map[string]any
	if err := json.Unmarshal(text, &all); err != nil {
		return err
	}
	key := all["governance"].(map[string]any)["virtual_keys"].([]any)[0].(map[string]any)["provider_configs"].([]any)[0].(map[string]any)
	key["allowed_models"] = append(key["allowed_models"].([]any), models...)
	provider := all["providers"].(map[string]any)["mock-upstream"].(map[string]any)["keys"].([]any)[0].(map[string]any)
	provider["models"] = append(provider["models"].([]any), models...)
	if text, err = json.MarshalIndent(all, "", "  "); err != nil {
		return err
	}
	// A new file and not new content: the container that runs keeps the one that it has. It has no secret,
	// and the user of the gateway has to read it.
	draft := s.gatewayConfig() + ".new"
	if err := os.WriteFile(draft, text, 0o644); err != nil {
		return err
	}
	return os.Rename(draft, s.gatewayConfig())
}

func (s *stack) forwarder() string { return s.project + "-forwarder" }

// adminRelay publishes the port of core-admin, which the Compose file does not.
func (s *stack) adminRelay() string { return s.project + "-admin-relay" }

// removeAtEnd starts a process that removes the stack when remove is called or when this
// process ends in any other way, such as a timeout of the test.
func (s *stack) removeAtEnd() (remove func() error, err error) {
	cleaner := exec.Command("sh", "-c", `cat >/dev/null
		docker rm --force "$1" "$2" >/dev/null 2>&1
		exec docker compose --env-file .env.example --profile seed --profile split down --volumes --remove-orphans --rmi local --timeout 5 2>&1`, "sh", s.forwarder(), s.adminRelay())
	cleaner.Dir, cleaner.Env = repo, s.env
	cleaner.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // Ctrl-C must not stop it.
	log, err := os.Create(filepath.Join(resultsDir, "remove.log"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = log.Close() }()
	cleaner.Stdout, cleaner.Stderr = log, log
	end, err := cleaner.StdinPipe()
	if err != nil {
		return nil, err
	}
	return func() error {
		if err := errors.Join(end.Close(), cleaner.Wait()); err != nil {
			return fmt.Errorf("remove the stack, see remove.log: %w", err)
		}
		return nil
	}, cleaner.Start()
}

// run executes a command in the repository and returns its trimmed standard output.
func (s *stack) run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var stderr strings.Builder
	cmd.Dir, cmd.Env, cmd.Stderr = repo, s.env, &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

func (s *stack) compose(args ...string) (string, error) {
	return s.run("docker", append([]string{"compose", "--env-file", ".env.example"}, args...)...)
}

func (s *stack) start() error {
	fmt.Println("e2e: building and starting", s.project)
	if _, err := s.compose("up", "--detach", "--build", "--wait"); err != nil {
		return err
	}
	if err := s.findCore(); err != nil {
		return err
	}
	mail, err := s.compose("port", "mailpit", "8025")
	if err != nil {
		return err
	}
	s.mail = "http://" + mail
	if err := s.signUp(); err != nil {
		return fmt.Errorf("sign up: %w", err)
	}
	if err := s.credit(); err != nil {
		return err
	}

	// PostgreSQL and the mock are on networks that the host cannot reach. The relay is on
	// those networks and on the ordinary one, which can publish ports.
	if _, err := s.run("docker", "create", "--name", s.forwarder(), "--publish", "127.0.0.1::5432", "--publish", "127.0.0.1::8080",
		s.project+"-mock-upstream", "forward", ":5432=postgres:5432", ":8080=mock-upstream:8080"); err != nil {
		return err
	}
	for _, network := range []string{"db-net", "gw-net"} {
		if _, err := s.run("docker", "network", "connect", s.project+"_"+network, s.forwarder()); err != nil {
			return err
		}
	}
	if _, err := s.run("docker", "start", s.forwarder()); err != nil {
		return err
	}
	postgres, err1 := s.run("docker", "port", s.forwarder(), "5432")
	mock, err2 := s.run("docker", "port", s.forwarder(), "8080")
	password, err3 := passwords()
	if err := errors.Join(err1, err2, err3); err != nil {
		return err
	}
	s.mock = "http://" + mock
	url := func(role, password, database string) string {
		return fmt.Sprintf("postgres://%s:%s@%s/%s?sslmode=disable", role, password, postgres, database)
	}
	s.appURL = url("bdrouter_app", password["BDROUTER_APP_PASSWORD"], "bdrouter")
	var err4 error
	s.db, err1 = connect(url("bdrouter_ro", password["BDROUTER_RO_PASSWORD"], "bdrouter"))
	s.gateway, err2 = connect(url("bifrost", password["BIFROST_DB_PASSWORD"], "bifrost"))
	s.owner, err3 = connect(url("bdrouter_owner", password["BDROUTER_OWNER_PASSWORD"], "bdrouter"))
	s.worker, err4 = connect(url("bdrouter_worker", password["BDROUTER_WORKER_PASSWORD"], "bdrouter"))
	return errors.Join(err1, err2, err3, err4)
}

// findCore reads the addresses of the APIs. Docker chooses new ports at every start.
func (s *stack) findCore() error {
	inference, err1 := s.compose("port", "core", "8080")
	management, err2 := s.compose("port", "core", "8081")
	admin, err3 := s.compose("port", "core", "8082")
	s.core, s.management, s.admin = "http://"+inference, "http://"+management+"/api/v1", "http://"+admin+"/admin/v1"
	if s.customer != nil {
		s.customer.base = s.management
	}
	for _, v := range []*visitor{s.staff, s.second} {
		if v != nil {
			v.base = s.admin
		}
	}
	return errors.Join(err1, err2, err3)
}

func connect(url string) (*pgxpool.Pool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		return nil, err
	}
	for {
		err := pool.Ping(ctx)
		if err == nil {
			return pool, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(200 * time.Millisecond): // the relay may still be starting
		}
	}
}

func passwords() (map[string]string, error) {
	file, err := os.Open(repo + "/.env.example")
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	values := map[string]string{}
	for lines := bufio.NewScanner(file); lines.Scan(); {
		if name, value, ok := strings.Cut(lines.Text(), "="); ok && strings.HasSuffix(name, "_PASSWORD") {
			values[name] = value
		}
	}
	return values, nil
}

func (s *stack) saveLogs() error {
	logs, err := s.compose("--profile", "split", "logs", "--no-color", "--timestamps")
	return errors.Join(err, os.WriteFile(filepath.Join(resultsDir, "compose.log"), []byte(logs+"\n"), 0o600))
}

// The results file has what the tests observed, for the reports of the phases.
var (
	observations = map[string]any{}
	observing    sync.Mutex
)

func observe(t *testing.T, value any) {
	t.Helper()
	observing.Lock()
	defer observing.Unlock()
	observations[t.Name()] = map[string]any{"passed": !t.Failed(), "observed": value}
}

func writeResults(code int) error {
	version, err := os.ReadFile(repo + "/deploy/bifrost/VERSION")
	if err != nil {
		return err
	}
	pin := map[string]string{}
	for line := range strings.Lines(string(version)) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && strings.HasPrefix(name, "BIFROST_") {
			pin[name] = value
		}
	}
	data, err := json.MarshalIndent(map[string]any{
		"finished_at": time.Now().UTC().Format(time.RFC3339), "all_passed": code == 0, "gateway": pin, "tests": observations,
	}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(resultsDir, "results.json"), append(data, '\n'), 0o600)
}
