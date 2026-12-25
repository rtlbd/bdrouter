package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

func testBase(t *testing.T) base {
	t.Helper()
	b, err := newBase(t.Context(), environment{stdout: io.Discard}, 0, config.Database{Secret: config.NewSecret("postgres://bdrouter_app@127.0.0.1:1/bdrouter"), Role: config.RoleApp})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func untilStopped(ctx context.Context) error { <-ctx.Done(); return nil }

// A request that is still running may leave work for the jobs, so they stop after it.
func TestJobsOutliveTheRequests(t *testing.T) {
	arrived, finish := make(chan struct{}), make(chan struct{})
	requestDone := false
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan error, 1)
	go func() {
		ended <- testBase(t).run(ctx, parts{
			internalAddr: "127.0.0.1:0", grace: time.Minute,
			surfaces: []httpserver.Listener{{Name: "public", Addr: addr, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				close(arrived)
				<-finish
				requestDone = true
			})}},
			jobs: []job{{"check", func(ctx context.Context) error {
				<-ctx.Done()
				if !requestDone {
					return errors.New("stopped before the request")
				}
				return nil
			}}},
		})
	}()
	go func() {
		<-arrived
		stop()
		time.Sleep(200 * time.Millisecond) // long enough for a job that is stopped at once
		close(finish)
	}()
	for range 100 {
		if listens(addr) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	response, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

// Without one of its jobs a process looks healthy and leaves holds open, so it ends.
func TestAProcessEndsWithItsJobs(t *testing.T) {
	for name, test := range map[string]struct {
		run  func(context.Context) error
		text string
	}{
		"error":     {func(context.Context) error { return errors.New("broken") }, "job second: broken"},
		"early end": {func(context.Context) error { return nil }, "job second: ended without being asked to"},
	} {
		err := testBase(t).run(t.Context(), parts{
			internalAddr: "127.0.0.1:0", grace: time.Second,
			jobs: []job{{"first", untilStopped}, {"second", test.run}},
		})
		if err == nil || err.Error() != test.text {
			t.Errorf("%s: got %v, want %s", name, err, test.text)
		}
	}
}

func TestAJobThatDoesNotStopIsLeftBehind(t *testing.T) {
	b := testBase(t)
	b.jobGrace = 50 * time.Millisecond
	ctx, stop := context.WithCancel(t.Context())
	stop()
	release := make(chan struct{})
	defer close(release)
	err := b.run(ctx, parts{internalAddr: "127.0.0.1:0", grace: time.Second,
		jobs: []job{{"stuck", func(context.Context) error { <-release; return nil }}}})
	if err == nil || !strings.Contains(err.Error(), "a job did not stop within 50ms") {
		t.Errorf("got %v", err)
	}
}
