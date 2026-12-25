//go:build adapter

// Package adapter runs the tests of Core's gateway adapter against the pinned Bifrost and
// the mock upstream (work package 1.9 of docs/DEVELOPMENT_ROADMAP.md).
//
// The adapter is an internal package of another module, so its tests are there, in
// apps/core/internal/aigateway/bifrost/pinned_test.go. This package starts the stacks with
// the harness of the contract tests and runs one of those tests against each of them.
package adapter

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
)

func TestMain(m *testing.M) { os.Exit(harness.Main(m)) }

func TestAdapter(t *testing.T) {
	core, err := filepath.Abs("../../apps/core")
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "adapter.test")
	build := exec.CommandContext(t.Context(), "go", "test", "-c", "-tags", "gateway", "-o", binary, "./internal/aigateway/bifrost")
	build.Dir = core
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile the tests of the adapter: %v\n%s", err, output)
	}
	const replaced = "dev-only-without-prefix" // a value that Bifrost does not take
	s := harness.New(t, harness.Options{})

	// run runs the test of that name with the key that Core is configured with, which is not
	// always the one that Bifrost has.
	key := s.VirtualKey()
	steps := t.TempDir()
	run := func(name string) ([]byte, error) {
		test := exec.CommandContext(t.Context(), binary, "-test.v", "-test.count=1", "-test.run", "^TestPinned"+name+"$")
		test.Dir = filepath.Join(core, "internal/aigateway/bifrost") // where go test would run it
		test.Env = append(os.Environ(), "TEST_GATEWAY_URL="+s.BifrostURL(), "TEST_MOCK_URL="+s.MockURL(),
			"TEST_REPLACED_VALUE="+replaced, "TEST_GATEWAY_KEY="+key, "TEST_STEPS="+steps,
			"TEST_ADMIN_USERNAME="+s.Env("BIFROST_ADMIN_USERNAME"), "TEST_ADMIN_PASSWORD="+s.Env("BIFROST_ADMIN_PASSWORD"))
		return test.CombinedOutput()
	}
	report := func(t *testing.T, name string, output []byte, err error) {
		t.Helper()
		t.Logf("\n%s", output)
		// A test that was renamed or skipped must not look like one that passed.
		if err != nil || !strings.Contains(string(output), "\n--- PASS: TestPinned"+name+" ") {
			t.Errorf("the test failed or did not run: %v", err)
		}
	}
	check := func(name string) {
		t.Run(name, func(t *testing.T) {
			output, err := run(name)
			report(t, name, output, err)
		})
	}

	check("Template")
	check("Answers")
	check("Stream")
	check("Evidence")

	// The test says when it is ready for the next step.
	t.Run("EvidenceOutage", func(t *testing.T) {
		var output []byte
		var failure error
		ended := make(chan struct{})
		go func() {
			output, failure = run("EvidenceOutage")
			close(ended)
		}()
		wait := func(step string) {
			for {
				select {
				case <-ended:
					report(t, "EvidenceOutage", output, failure)
					t.Fatalf("the test ended before the step %q", step)
				case <-time.After(20 * time.Millisecond):
				}
				if _, err := os.Stat(filepath.Join(steps, step)); err == nil {
					return
				}
			}
		}
		wait("stop")
		s.Postgres.Stop(t)
		wait("start")
		lost := harness.Eventually(30*time.Second, func() bool {
			return strings.Contains(s.Bifrost.Logs(t), "dropped after transient store failure")
		})
		for line := range strings.Lines(s.Bifrost.Logs(t)) {
			if strings.Contains(line, "batch insert of") {
				t.Log(strings.TrimSpace(line)) // how many rows were lost
			}
		}
		s.Postgres.Start(t)
		if !lost {
			t.Error("Bifrost did not report the loss of the row within 30 s")
		}
		wait("restart")
		s.Bifrost.Restart(t)
		<-ended
		report(t, "EvidenceOutage", output, failure)
	})

	s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{harness.Replace("/client/enable_logging", false)}})
	check("EvidenceWithoutLog")

	s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{
		harness.Replace("/providers/mock-upstream/network_config/default_request_timeout_in_seconds", 1),
		harness.Replace("/providers/mock-upstream/network_config/stream_idle_timeout_in_seconds", 2),
	}})
	check("Timeout")
	check("StreamTimeout")

	// The template lets Bifrost shed a request when its queue is full. Here it is soon full.
	s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{
		harness.Replace("/providers/mock-upstream/concurrency_and_buffer_size", map[string]any{"concurrency": 1, "buffer_size": 1}),
	}})
	check("FullQueue")

	// The compatibility plugin, which the template switches off, removes the output cap when a
	// datasheet does not list it, and converts the request type.
	compat := func(flag, model string) harness.Options {
		return harness.Options{
			Patch: []harness.PatchOp{
				harness.Replace("/framework/pricing/model_parameters_url", "file:///app/variant/model-parameters.json"),
				harness.Replace("/client/compat/"+flag, true),
			},
			Files: map[string][]byte{"model-parameters.json": []byte(`{"mock-chat-1":` + model + `}`)},
		}
	}
	s.Reconfigure(t, compat("should_drop_params", `{"provider":"openai","mode":"chat","model_parameters":[{"id":"temperature"}]}`))
	check("CapNotEnforced")
	s.Reconfigure(t, compat("convert_chat_to_responses", `{"provider":"openai","mode":"responses","supported_endpoints":["/v1/responses"]}`))
	check("CapNotEnforced")

	// Without the prefix, Bifrost replaces the key and still calls itself healthy. It counts
	// this as a rotation: with the cooldown of the template, the value that was configured
	// goes on working for an hour and only then stops. Core does not start with such a key.
	s.Reconfigure(t, harness.Options{
		Env:   map[string]string{"BIFROST_VK_MANAGED_DEFAULT": replaced},
		Patch: []harness.PatchOp{harness.Remove("/client/vk_rotation_cooldown")},
	})
	check("KeyReplaced")

	s.Reconfigure(t, harness.Options{})
	s.Mock.Stop(t)
	check("ProviderDown")

	// A key can stop working later all the same, here because only Bifrost got a new one. The
	// canary does not need the provider. This is last: Bifrost remembers the rotation and does
	// not go back to the key of the template.
	s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{
		harness.Replace("/governance/virtual_keys/0/value", "sk-bf-dev-only-next"),
		harness.Replace("/client/vk_rotation_cooldown", "8s"),
	}})
	check("KeyStopsWorking")
}
