//go:build integration

package inference

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// PostgreSQL text cannot hold a NUL character, which JSON can.
func TestNULCharacters(t *testing.T) {
	t.Run("in the model name", func(t *testing.T) {
		e := newEnvironment(t)
		e.post(strings.Replace(validBody, "mock-chat-1", `mock-chat-1\u0000`, 1)).expect(t, 404, "model_not_found")
		if strings.Contains(e.log.String(), `"level":"ERROR"`) {
			t.Errorf("a wrong model name was logged as an error:\n%s", e.log)
		}
	})
	t.Run("in the served route", func(t *testing.T) {
		e := newEnvironment(t)
		odd := answer(1000, 500)
		odd.Served = aigateway.ServedRoute{Provider: "p\x00", Model: strings.Repeat("m", 100_000)}
		e.replies(odd, nil)
		r := e.post(validBody)
		e.expect("settled success 200 - -", requestRow, r.id)
		e.expect("captured 937500 inline", holdRow, r.id)
		e.invariants()
	})
}

func TestAbsurdUsage(t *testing.T) {
	for name, test := range map[string]struct {
		usage aigateway.Usage
		hold  string
		alert string
	}{
		// The model has no price for cached tokens, so they are part of the gross input.
		"all cached and more":  {aigateway.Usage{InputTokens: 10, CachedReadTokens: 1000, OutputTokens: 1, TotalTokens: 11}, "captured 4375 inline", "usage_anomaly"},
		"negative cached":      {aigateway.Usage{InputTokens: 10, CachedReadTokens: -1000, OutputTokens: 1, TotalTokens: 11}, "held - -", "usage_invalid"},
		"negative total":       {aigateway.Usage{InputTokens: 10, OutputTokens: 1, TotalTokens: -11}, "held - -", "usage_invalid"},
		"sums that overflow":   {aigateway.Usage{InputTokens: 10, CachedReadTokens: math.MaxInt64, CachedWriteTokens: math.MaxInt64, TotalTokens: 10}, "held - -", "usage_invalid"},
		"total too small":      {aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1}, "captured 937500 inline", "usage_anomaly"},
		"no output reported":   {aigateway.Usage{InputTokens: 1000, TotalTokens: 1000}, "captured 312500 inline", "usage_anomaly"},
		"largest that is kept": {aigateway.Usage{InputTokens: math.MaxInt32, OutputTokens: 1, TotalTokens: math.MaxInt32}, "captured 671088640938 inline", "overage"},
		"far above the cap":    {aigateway.Usage{InputTokens: 1, OutputTokens: math.MaxInt32, TotalTokens: math.MaxInt32}, "held - -", "output_above_cap"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvironment(t)
			odd := answer(0, 0)
			odd.Usage = &test.usage
			e.replies(odd, nil)
			r := e.post(validBody)
			if r.status != 200 {
				t.Errorf("got %d %s", r.status, r.body)
			}
			e.expect(test.hold, holdRow, r.id)
			e.alerted(test.alert)
			e.invariants()
		})
	}
}

// TestMoneyUnderChaos runs requests that end in every way against one wallet, while the
// connections to the database are cut again and again.
func TestMoneyUnderChaos(t *testing.T) {
	const requests = 300
	e := newEnvironment(t)
	e.exec("SET ROLE NONE") // only the superuser may cut connections
	e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		time.Sleep(rand.N(20 * time.Millisecond))
		switch rand.N(6) {
		case 0:
			return aigateway.ChatResponse{}, &aigateway.Error{FaultDomain: aigateway.FaultProvider}
		case 1:
			return answer(0, 0), nil
		default:
			return answer(1000, 500), nil
		}
	})
	stop, stopped := make(chan struct{}), make(chan struct{})
	cuts := 0
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
				e.exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
					WHERE datname = current_database() AND pid <> pg_backend_pid()`)
				cuts++
			}
		}
	}()
	var group sync.WaitGroup
	var answered, failed atomic.Int64
	for worker := range 20 {
		group.Go(func() {
			for range requests / 20 {
				if worker%4 == 0 { // some customers leave
					ctx, leave := context.WithTimeout(t.Context(), rand.N(40*time.Millisecond))
					r, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.server.URL+"/v1/chat/completions", strings.NewReader(validBody))
					r.Header.Set("Authorization", "Bearer "+e.key)
					if response, err := e.server.Client().Do(r); err == nil {
						_, _ = io.Copy(io.Discard, response.Body)
						_ = response.Body.Close()
					}
					leave()
					continue
				}
				if e.post(validBody).status == 200 {
					answered.Add(1)
				} else {
					failed.Add(1)
				}
			}
		})
	}
	group.Wait()
	close(stop)
	<-stopped
	e.server.Close() // waits for the requests whose customers have left

	t.Logf("%d answered, %d failed, %d cuts", answered.Load(), failed.Load(), cuts)
	e.pool.Reset() // it may still hold dead connections
	t.Log(e.text(`SELECT string_agg(s, ', ') FROM (SELECT concat_ws(' ', r.status, h.status, count(*)) AS s
		FROM inference_requests r JOIN wallet_reservations h ON h.request_id = r.id GROUP BY r.status, h.status) x`))
	// Nobody but this process closes holds, so none can have been closed by another actor.
	if strings.Contains(e.log.String(), "hold_already_closed") {
		t.Error("a settlement that succeeded was taken for one that lost")
	}
	e.expect("0", `SELECT count(*)::text FROM inference_requests r FULL JOIN wallet_reservations h ON h.request_id = r.id
		WHERE r.id IS NULL OR h.id IS NULL
		   OR (h.status = 'captured') <> (r.status = 'settled') OR (h.status = 'released') <> (r.status = 'released')`)
	e.expect("true", `SELECT (500000000 - balance_micros = 937500 * (SELECT count(*) FROM wallet_reservations WHERE status = 'captured'))::text FROM wallets`)
	e.invariants()
}

func TestDisconnectWhileSendingTheBody(t *testing.T) {
	e := newEnvironment(t)
	for _, sent := range []string{"", `{"model":"mock-chat-1",`, validBody} {
		conn, err := net.Dial("tcp", e.server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		// The declared length is never reached, not even by the complete JSON text.
		_, _ = fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s",
			e.key, len(validBody)+1, sent)
		_ = conn.(*net.TCPConn).CloseWrite()
		if response, err := http.ReadResponse(bufio.NewReader(conn), nil); err == nil {
			if response.StatusCode != 400 {
				t.Errorf("after %d bytes: %d", len(sent), response.StatusCode)
			}
			_ = response.Body.Close()
		}
		_ = conn.Close()
	}
	e.server.Close()
	e.expect("0 500000000 0", `SELECT concat_ws(' ', (SELECT count(*) FROM inference_requests), balance_micros, reserved_micros) FROM wallets`)
}
