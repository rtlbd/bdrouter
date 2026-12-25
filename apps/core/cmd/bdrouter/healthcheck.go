package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// healthcheck asks the serving process in the same container whether it is ready. The
// runtime image has no shell and no HTTP client, so the binary brings its own.
func healthcheck(ctx context.Context, env environment) error {
	addr, err := config.LoadInternalAddr(env.getenv)
	if err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/readyz", nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("not ready (HTTP %d)", response.StatusCode)
	}
	return nil
}
