//go:build integration

package valkey_test

import (
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
)

func TestCommandsAndScripts(t *testing.T) {
	c, ctx := valkeytest.Open(t), t.Context()
	if err := valkey.Ping(ctx, c); err != nil {
		t.Fatal(err)
	}
	key := "bdr:test:" + ids.New().String()
	if err := c.Do(ctx, c.B().Get().Key(key).Build()).Error(); !valkey.IsMissing(err) {
		t.Errorf("a missing key: %v", err)
	}
	count := valkey.NewScript(`local n = redis.call('INCRBY', KEYS[1], ARGV[1]) redis.call('PEXPIRE', KEYS[1], 60000) return n`)
	for _, want := range []int64{2, 4} {
		if got, err := count.Exec(ctx, c, []string{key}, []string{"2"}).AsInt64(); err != nil || got != want {
			t.Errorf("got %d, %v, want %d", got, err, want)
		}
	}
}

func TestWithoutAServerEveryCommandFailsSoon(t *testing.T) {
	start := time.Now()
	c := valkeytest.Away(t)
	for range 3 {
		if err := valkey.Ping(t.Context(), c); err == nil || valkey.IsMissing(err) {
			t.Errorf("got %v", err)
		}
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("four attempts took %s", took)
	}
}

// A process that starts before Valkey uses it as soon as it is there.
func TestTheClientConnectsLater(t *testing.T) {
	target, err := url.Parse(valkeytest.URL(t).Reveal())
	if err != nil {
		t.Fatal(err)
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	_ = free.Close()
	c, err := valkey.Open(config.NewSecret("valkey://"+address), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := valkey.Ping(t.Context(), c); err == nil {
		t.Fatal("there is a server already")
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go forward(listener, target.Host)
	deadline := time.Now().Add(5 * time.Second)
	for valkey.Ping(t.Context(), c) != nil {
		if time.Now().After(deadline) {
			t.Fatal("the client does not come back")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestErrorsDoNotQuoteTheAddress(t *testing.T) {
	if _, err := valkey.Open(config.NewSecret("valkey://u:dev-only-marker@host:1/%zz"), "test"); err == nil || strings.Contains(err.Error(), "marker") {
		t.Errorf("got %v", err)
	}
}
