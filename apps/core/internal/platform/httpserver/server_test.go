package httpserver

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func get(t *testing.T, url string) (int, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	return response.StatusCode, response.Body.Close()
}

func TestShutdownLetsRunningRequestsFinish(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	slow := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusAccepted)
	})
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	group, err := Listen(t.Context(), quiet, Listener{"public", "127.0.0.1:0", slow}, Listener{"internal", "127.0.0.1:0", ok})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- group.Serve(ctx, 5*time.Second) }()

	answered := make(chan int, 1)
	go func() {
		code, _ := get(t, "http://"+group.Addr("public"))
		answered <- code
	}()
	<-started
	stop()

	// The public listener refuses new work while the internal one still answers.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := get(t, "http://"+group.Addr("public")); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the public listener still accepts connections")
		}
	}
	if code, err := get(t, "http://"+group.Addr("internal")); err != nil || code != 200 {
		t.Errorf("internal listener while draining: %d %v", code, err)
	}
	close(release)
	if code := <-answered; code != http.StatusAccepted {
		t.Errorf("the running request got %d", code)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

func TestShutdownEndsAfterTheGracePeriod(t *testing.T) {
	started := make(chan struct{})
	stuck := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	group, err := Listen(t.Context(), quiet, Listener{"public", "127.0.0.1:0", stuck})
	if err != nil {
		t.Fatal(err)
	}
	group.lastWords = 50 * time.Millisecond
	ctx, stop := context.WithCancel(t.Context())
	go func() {
		_, _ = get(t, "http://"+group.Addr("public"))
	}()
	go func() { <-started; stop() }()
	if err := group.Serve(ctx, 50*time.Millisecond); err == nil {
		t.Error("cutting a running request was not reported")
	}
}

// A handler that outlives the grace period can still put its work in order and answer.
func TestGraceOver(t *testing.T) {
	if GraceOver(t.Context()) != nil {
		t.Error("a request outside a group has a grace period")
	}
	started, waited := make(chan struct{}), make(chan bool, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-GraceOver(r.Context())
		waited <- r.Context().Err() == nil
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	group, err := Listen(t.Context(), quiet, Listener{"public", "127.0.0.1:0", handler}, Listener{"internal", "127.0.0.1:0", ok})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	answered := make(chan int, 1)
	go func() {
		code, _ := get(t, "http://"+group.Addr("public"))
		answered <- code
	}()
	go func() { <-started; stop() }()
	if err := group.Serve(ctx, 50*time.Millisecond); err == nil {
		t.Error("a request that did not end in time was not reported")
	}
	if !<-waited {
		t.Error("the end of the grace period looks like a caller who has gone")
	}
	if code := <-answered; code != http.StatusServiceUnavailable {
		t.Errorf("got %d", code)
	}
}

func TestListenBindsAllOrNothing(t *testing.T) {
	first, err := Listen(t.Context(), quiet, Listener{"a", "127.0.0.1:0", http.NotFoundHandler()})
	if err != nil {
		t.Fatal(err)
	}
	defer first.close()
	_, err = Listen(t.Context(), quiet, Listener{"b", "127.0.0.1:0", http.NotFoundHandler()}, Listener{"c", first.Addr("a"), http.NotFoundHandler()})
	if err == nil || !strings.Contains(err.Error(), "listen for c") {
		t.Errorf("got %v", err)
	}
}
