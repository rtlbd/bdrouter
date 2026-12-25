package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
)

// pause is how long Valkey is left alone after a failure, so that an outage does not cost every
// request the timeout of a command.
const pause = time.Second

var (
	errAnswer = errors.New("the script answered something else")
	errPaused = errors.New("the server is left alone for a moment")
)

// server runs scripts on Valkey and remembers whether it is away.
type server struct {
	client valkey.Client
	area   string // the begin of the error line of an alert
	log    *slog.Logger
	alerts *prometheus.CounterVec
	gauge  prometheus.Gauge // 1 while Valkey is away; nil for the throttles

	mu      sync.Mutex
	away    bool
	retry   time.Time // while it is away, nobody asks before this
	alerted time.Time
}

// run returns the numbers that a script answers. With an error Valkey is away or its answer makes
// no sense, and the caller goes on without it. While Valkey is away, one caller in each pause finds
// out whether it is back, and the others get errPaused. After every other error the script may have
// been carried out.
func (s *server) run(ctx context.Context, script *valkey.Script, answers int, keys []string, args ...any) ([]int64, error) {
	if !s.mayAsk() {
		return nil, errPaused
	}
	texts := make([]string, len(args))
	for i, arg := range args {
		texts[i] = fmt.Sprint(arg)
	}
	// A caller who goes away in the middle must not look like an outage.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), valkey.Timeout)
	defer cancel()
	numbers, err := script.Exec(ctx, s.client, keys, texts).AsIntSlice()
	if err == nil && len(numbers) != answers {
		err = errAnswer
	}
	s.heard(err)
	return numbers, err
}

func (s *server) mayAsk() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.away {
		return true
	}
	now := time.Now()
	if now.Before(s.retry) {
		return false
	}
	s.retry = now.Add(pause)
	return true
}

// heard keeps the result of an attempt. Requests that fail together make one alert.
func (s *server) heard(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.away = err != nil
	if s.gauge != nil {
		value := 0.0
		if s.away {
			value = 1
		}
		s.gauge.Set(value)
	}
	if !s.away {
		return
	}
	now := time.Now()
	s.retry = now.Add(pause)
	if now.Sub(s.alerted) < pause {
		return
	}
	s.alerted = now
	s.alerts.WithLabelValues("valkey_unavailable").Inc()
	s.log.Error(s.area+" alert", "event", "valkey_unavailable", "error", err.Error())
}
