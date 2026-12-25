package harness

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	postgresImage = "postgres:16-alpine@sha256:e7642ac3e515e24afb33f63eb6a21f3326e4c0ae6110129f5ef206ee48502c93"
	labelName     = "bdrouter.contract.run"
)

// Pin identifies what was tested. It is part of every result.
type Pin struct {
	Version string `json:"version"`
	Image   string `json:"image"`
	Digest  string `json:"digest"`
	// Datasheets maps each pinned datasheet to the SHA-256 of the file that was used.
	Datasheets map[string]string `json:"datasheets"`
}

// run is the state of one test process. Main fills it before any test starts.
type run struct {
	id           string // Part of every Docker object name, so that runs do not collide.
	pin          Pin
	mockImage    string
	scratch      string            // Holds the rendered configurations.
	env          map[string]string // Development values of the variables Bifrost gets.
	dispositions map[string][]Disposition

	mu     sync.Mutex
	stacks int
	shared map[string]*sharedStack
}

var current *run

// Main runs the tests of a package. TestMain calls it:
//
//	func TestMain(m *testing.M) { os.Exit(harness.Main(m)) }
//
// Everything that this process creates in Docker is removed by a separate
// process that waits for this one to end. It therefore also happens after a
// panic, a test timeout or an interrupt.
func Main(m *testing.M) int {
	r, err := prepare()
	if err != nil {
		fmt.Fprintln(os.Stderr, "contract harness:", err)
		return 1
	}
	cleanUp, err := r.startReaper()
	if err != nil {
		fmt.Fprintln(os.Stderr, "contract harness: start the clean-up process:", err)
		return 1
	}
	current = r
	code := m.Run()
	if err := cleanUp(code == 0); err != nil {
		fmt.Fprintln(os.Stderr, "contract harness: clean-up:", err)
		return max(code, 1)
	}
	return code
}

func prepare() (*run, error) {
	env, err := readEnvFile(repoPath(".env.example"))
	if err != nil {
		return nil, err
	}
	r := &run{id: "bdrct-" + randomHex(4), shared: map[string]*sharedStack{}, env: map[string]string{}}
	for name, value := range env {
		if strings.HasPrefix(name, "BIFROST_") || name == "MOCK_UPSTREAM_API_KEY" ||
			strings.HasSuffix(name, "_PASSWORD") {
			r.env[name] = value
		}
	}
	if r.pin, err = readPin(); err != nil {
		return nil, err
	}
	if r.dispositions, err = loadDispositions(repoPath("tests/contract/dispositions.json")); err != nil {
		return nil, err
	}
	// Pulled here, so that no measured start includes a download.
	for _, image := range []string{r.pin.Image, postgresImage} {
		if _, err := docker("image", "inspect", image); err != nil {
			if _, err := docker("pull", "--quiet", image); err != nil {
				return nil, err
			}
		}
	}
	// The tag belongs to this run. With a shared one, a build of another run takes the
	// tag away, and Docker's containerd image store then deletes the image in use.
	r.mockImage = "bdrouter/mock-upstream:" + r.id
	if _, err = docker("build", "--quiet", "--provenance=false", "--tag", r.mockImage,
		"--file", repoPath("tests/mock-upstream/Dockerfile"), repoPath("tests")); err != nil {
		return nil, err
	}
	if r.scratch, err = os.MkdirTemp("", r.id+"-"); err != nil {
		return nil, err
	}
	return r, os.Chmod(r.scratch, 0o755) //nolint:gosec // G302: uid 1000 of the container reads the configurations.
}

func readPin() (Pin, error) {
	version, err := readEnvFile(repoPath("deploy/bifrost/VERSION"))
	if err != nil {
		return Pin{}, err
	}
	pin := Pin{Version: version["BIFROST_VERSION"], Digest: version["BIFROST_IMAGE_DIGEST"], Datasheets: map[string]string{}}
	pin.Image = version["BIFROST_IMAGE_REPOSITORY"] + ":" + pin.Version + "@" + pin.Digest
	for _, name := range []string{"pricing.json", "model-parameters.json"} {
		data, err := os.ReadFile(repoPath("deploy/bifrost/datasheets/" + name))
		if err != nil {
			return Pin{}, err
		}
		sum := sha256.Sum256(data)
		pin.Datasheets[name] = hex.EncodeToString(sum[:])
	}
	return pin, nil
}

// reaperScript waits for a verdict on its standard input and then removes every
// Docker object and temporary file of the run. The input ends without a verdict when the test
// process dies. It then looks twice, because a docker command that was running
// at that moment may still create something.
const reaperScript = `
read -r verdict || verdict=died
if [ "$verdict" != ok ]; then
  mkdir -p "$LOGS"
  docker ps --all --filter "label=$LABEL" --format '{{.Names}}' | while read -r name; do
    docker logs --timestamps "$name" >"$LOGS/$name.log" 2>&1
  done
fi
sweep() {
  docker ps --all --quiet --filter "label=$LABEL" | xargs -r docker rm --force --volumes
  docker volume ls --quiet --filter "label=$LABEL" | xargs -r docker volume rm --force
  docker network ls --quiet --filter "label=$LABEL" | xargs -r docker network rm
  if [ -n "$(docker image ls --quiet "$IMAGE")" ]; then docker image rm "$IMAGE"; fi
}
sweep
if [ "$verdict" = died ]; then sleep 3; sweep; fi
rm -rf "$SCRATCH"
left=$( { docker ps --all --quiet --filter "label=$LABEL"
          docker volume ls --quiet --filter "label=$LABEL"
          docker network ls --quiet --filter "label=$LABEL"
          docker image ls --quiet "$IMAGE"; } | wc -l)
[ "$left" -eq 0 ]
`

func (r *run) startReaper() (cleanUp func(ok bool) error, err error) {
	cmd := exec.Command("sh", "-c", reaperScript) //nolint:noctx // It must outlive this process.
	cmd.Env = append(os.Environ(), "LABEL="+labelName+"="+r.id, "IMAGE="+r.mockImage, "LOGS="+logsDir(), "SCRATCH="+r.scratch)
	// An own process group: Ctrl-C in the terminal must not reach it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// No output pipe: a pipe would keep `go test` waiting for this process.
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func(ok bool) error {
		verdict := "failed\n"
		if ok {
			verdict = "ok\n"
		}
		_, writeErr := io.WriteString(stdin, verdict)
		return errors.Join(writeErr, stdin.Close(), cmd.Wait())
	}, nil
}

// docker runs one docker command and returns its trimmed standard output.
func docker(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // G204: the arguments come from the tests.
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// combinedLogs returns the standard output and error of a container, merged.
func combinedLogs(name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "logs", "--timestamps", name).CombinedOutput() //nolint:gosec // G204: a name of this package.
	return string(out), err
}

// envArgs returns the docker arguments that set env, in a stable order.
func envArgs(env map[string]string) []string {
	var args []string
	for _, name := range slices.Sorted(maps.Keys(env)) {
		args = append(args, "--env", name+"="+env[name])
	}
	return args
}

// ResultsDir is where results are written: one JSON file per test.
func ResultsDir() string { return repoPath("tests/results/contract") }

func logsDir() string { return filepath.Join(ResultsDir(), "logs") }

// repoPath returns the absolute path of a file of the repository.
func repoPath(relative string) string {
	_, file, _, _ := runtime.Caller(0) // tests/contract/harness/run.go
	return filepath.Join(filepath.Dir(file), "../../..", relative)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // Never fails.
	return hex.EncodeToString(b)
}

// PinnedVersion is the release named in deploy/bifrost/VERSION.
func PinnedVersion() string { return current.pin.Version }
