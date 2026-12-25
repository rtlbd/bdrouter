package database

import (
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

func TestErrorsDoNotQuoteTheURL(t *testing.T) {
	const marker = "s3cr3t-marker"
	url := config.Database{Secret: config.NewSecret("postgres://app:" + marker + "@db:notaport/bdrouter"), Role: "app"}
	if _, err := OpenPool(t.Context(), url); err == nil || strings.Contains(err.Error(), marker) {
		t.Errorf("OpenPool: %v", err)
	}
	if _, err := Connect(t.Context(), url); err == nil || strings.Contains(err.Error(), marker) {
		t.Errorf("Connect: %v", err)
	}

	unreachable := config.Database{Secret: config.NewSecret("postgres://app:" + marker + "@127.0.0.1:1/bdrouter"), Role: "app"}
	if _, err := Connect(t.Context(), unreachable); err == nil || strings.Contains(err.Error(), marker) {
		t.Errorf("Connect to a closed port: %v", err)
	}
	pool, err := OpenPool(t.Context(), unreachable)
	if err != nil {
		t.Fatalf("OpenPool must not need a running server: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(t.Context()); err == nil || strings.Contains(err.Error(), marker) {
		t.Errorf("Ping: %v", err)
	}
}
