//go:build integration

// Package valkeytest connects an integration test to Valkey.
package valkeytest

import (
	"net"
	"os"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
)

// URL returns the address of the server named by TEST_VALKEY_URL. Tests share it and run in
// parallel, so a test uses ids of its own and never removes keys that it did not write.
func URL(t *testing.T) config.Secret {
	t.Helper()
	address := os.Getenv("TEST_VALKEY_URL")
	if address == "" {
		t.Fatal("TEST_VALKEY_URL is required by the integration tests")
	}
	return config.NewSecret(address)
}

// Open returns a client of the shared server.
func Open(t *testing.T) valkey.Client { t.Helper(); return open(t, URL(t)) }

// Away returns a client of a server that does not answer.
func Away(t *testing.T) valkey.Client {
	t.Helper()
	free, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	_ = free.Close()
	return open(t, config.NewSecret("valkey://"+address))
}

func open(t *testing.T, address config.Secret) valkey.Client {
	t.Helper()
	client, err := valkey.Open(address, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}
