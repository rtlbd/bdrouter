package retention

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const interval = 15 * time.Minute

func service(logged *strings.Builder, registry *prometheus.Registry, steps ...Step) *Service {
	return New(nil, steps, config.Intervals{CleanUp: interval}, slog.New(slog.NewTextHandler(logged, nil)), registry)
}

// metrics returns every counter as "name label value".
func metrics(t *testing.T, registry *prometheus.Registry) map[string]float64 {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, family := range families {
		for _, m := range family.GetMetric() {
			got[family.GetName()+" "+m.GetLabel()[0].GetValue()] = m.GetCounter().GetValue()
		}
	}
	return got
}

func TestEveryStepRunsInEveryRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []string
		var logged strings.Builder
		registry := prometheus.NewRegistry()
		backlog := []int64{batchRows, batchRows + 5, 7} // the function for security events has a batch of its own
		s := service(&logged, registry,
			Step{"fails", func(context.Context, *pgxpool.Pool, int) (int64, error) {
				calls = append(calls, "fails")
				return 3, errors.New("no such table")
			}},
			Step{"backlog", func(_ context.Context, _ *pgxpool.Pool, batch int) (int64, error) {
				calls = append(calls, "backlog")
				if batch != batchRows {
					t.Errorf("batch %d", batch)
				}
				if len(backlog) == 0 {
					return 0, nil
				}
				n := backlog[0]
				backlog = backlog[1:]
				return n, nil
			}},
			Step{"last", func(context.Context, *pgxpool.Pool, int) (int64, error) {
				calls = append(calls, "last")
				return 0, nil
			}})
		ctx, cancel := context.WithTimeout(t.Context(), 2*interval+time.Second)
		defer cancel()
		if err := s.Run(ctx); err != nil {
			t.Errorf("Run: %v", err)
		}
		// The first round begins at once and empties the backlog.
		if got := strings.Join(calls, " "); got != "fails backlog backlog backlog last fails backlog last fails backlog last" {
			t.Errorf("calls: %s", got)
		}
		got := metrics(t, registry)
		if got["bdrouter_retention_alerts_total step_failed"] != 3 || got["bdrouter_retention_rows_total fails"] != 9 ||
			got["bdrouter_retention_rows_total backlog"] != 2*batchRows+12 || strings.Count(logged.String(), "step=fails") != 3 {
			t.Errorf("metrics %v, logged %s", got, logged.String())
		}
	})
}

// A step that never comes to an end does not keep the others from their work.
func TestAStepWithAnEndlessBacklogEndsItsTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logged strings.Builder
		endless, last := 0, 0
		s := service(&logged, prometheus.NewRegistry(),
			Step{"endless", func(context.Context, *pgxpool.Pool, int) (int64, error) { endless++; return batchRows, nil }},
			Step{"last", func(context.Context, *pgxpool.Pool, int) (int64, error) { last++; return 0, nil }})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_ = s.Run(ctx)
		if endless != maxBatches || last != 1 {
			t.Errorf("%d and %d calls", endless, last)
		}
	})
}

func TestTheEndOfTheProcessLetsTheCallFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logged strings.Builder
		var calls []string
		s := service(&logged, prometheus.NewRegistry(),
			Step{"slow", func(ctx context.Context, _ *pgxpool.Pool, _ int) (int64, error) {
				time.Sleep(time.Second)
				calls = append(calls, "slow")
				return batchRows, ctx.Err()
			}},
			Step{"hangs", func(ctx context.Context, _ *pgxpool.Pool, _ int) (int64, error) {
				calls = append(calls, "hangs")
				<-ctx.Done()
				return 0, ctx.Err()
			}})
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		began := time.Now()
		if err := s.Run(ctx); err != nil || time.Since(began) != time.Second || strings.Join(calls, " ") != "slow" || logged.Len() > 0 {
			t.Errorf("%v after %v, calls %v, logged %s", err, time.Since(began), calls, logged.String())
		}
		// A call that hangs is given up.
		began = time.Now()
		s.run(t.Context(), s.steps[1])
		if time.Since(began) != stepTimeout || !strings.Contains(logged.String(), "step=hangs") {
			t.Errorf("given up after %v, logged %s", time.Since(began), logged.String())
		}
	})
}

// The worker gives its jobs 15 seconds after the signal and then ends with an error and leaves the
// connections open. A call that waits for a lock must not use more than its part of that time.
func TestACallThatHangsDoesNotHoldUpTheEndOfTheProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logged strings.Builder
		s := service(&logged, prometheus.NewRegistry(), Step{"hangs", func(ctx context.Context, _ *pgxpool.Pool, _ int) (int64, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		}})
		ctx, stop := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, stop)
		began := time.Now()
		if err := s.Run(ctx); err != nil {
			t.Error(err)
		}
		if took := time.Since(began); took != time.Second+stopGrace {
			t.Errorf("the job ended %s after the signal", took-time.Second)
		}
	})
}
