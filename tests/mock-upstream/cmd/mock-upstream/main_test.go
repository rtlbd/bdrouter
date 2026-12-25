package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

// background runs the command until the test ends and expects a clean exit.
func background(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, args) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%v: %v", args, err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%v did not stop", args)
		}
	})
}

func awaitHealthy(t *testing.T, url string) {
	t.Helper()
	var err error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err = run(t.Context(), []string{"healthcheck", "-url", url}); err == nil {
			return
		}
	}
	t.Fatal(err)
}

func TestServeForwardAndHealthcheck(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sheet.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	server, forwarder := freeAddr(t), freeAddr(t)
	background(t, "-listen", server, "-datasheets", dir) // "serve" is the default command.
	background(t, "forward", forwarder+"="+server)
	awaitHealthy(t, "http://"+server+"/_mock/healthz")
	awaitHealthy(t, "http://"+forwarder+"/_mock/healthz")
	awaitHealthy(t, "http://"+forwarder+"/datasheets/sheet.json")
	if err := run(t.Context(), []string{"healthcheck", "-url", "http://" + server + "/nowhere"}); err == nil {
		t.Error("the healthcheck accepts a 404")
	}
}

func TestInvalidArguments(t *testing.T) {
	for _, args := range [][]string{
		{"unknown"},
		{"serve", "extra"},
		{"serve", "-datasheets", "/does/not/exist"},
		{"forward"},
		{"forward", "no-target="},
		{"forward", "127.0.0.1:0=127.0.0.1:1", "no-separator"},
	} {
		if err := run(t.Context(), args); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
