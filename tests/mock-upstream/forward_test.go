package mockupstream

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func listen(t *testing.T) net.Listener { return listenAt(t, "127.0.0.1:0") }

func listenAt(t *testing.T, addr string) net.Listener {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(patience))
	return conn
}

// startForward returns the address of a forwarder to target. The cleanup fails
// the test if the forwarder does not stop with its context.
func startForward(t *testing.T, target string) string {
	t.Helper()
	ln := listen(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Forward(ctx, ln, target) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Forward: %v", err)
			}
		case <-time.After(patience):
			t.Error("Forward did not stop")
		}
	})
	return ln.Addr().String()
}

func TestForwardCarriesHTTPAndDisconnects(t *testing.T) {
	srv := start(t, Options{})
	forwarded := "http://" + startForward(t, srv.Listener.Addr().String())
	mustOK(t, send(t, forwarded+"/v1/chat/completions", chatBody("hello", nil)))

	// A connection stays idle in the client's pool here, so that the cleanup also
	// shows that the forwarder ends open connections.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	resp, err := post(t, ctx, forwarded+"/v1/chat/completions", "dev-only-key",
		chatBody(Directive{ID: "gone", Scenario: Hang}.String(), nil))
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("a hanging request was answered")
	}
	awaitRecord(t, srv, "gone", disconnected)
}

func TestForwardPassesOnHalfClose(t *testing.T) {
	target := listen(t)
	defer func() { _ = target.Close() }()
	go func() {
		conn, err := target.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		b, _ := io.ReadAll(conn) // Returns only when the end of the input arrives.
		_, _ = conn.Write([]byte(strings.ToUpper(string(b))))
	}()

	conn := dial(t, startForward(t, target.Addr().String()))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(conn); err != nil || string(b) != "PING" {
		t.Errorf("answer %q, error %v", b, err)
	}
}

func TestForwardOutlivesItsTarget(t *testing.T) {
	ln := listen(t)
	target := ln.Addr().String()
	_ = ln.Close()
	addr := startForward(t, target)

	if _, err := dial(t, addr).Read(make([]byte, 1)); err == nil {
		t.Error("read from an absent target")
	}

	srv := &httptest.Server{Listener: listenAt(t, target), Config: &http.Server{Handler: New(Options{})}}
	srv.Start()
	defer srv.Close()
	if r := get(t, "http://"+addr+"/_mock/healthz"); r.status != 200 {
		t.Errorf("after the target came back: %d", r.status)
	}
}
