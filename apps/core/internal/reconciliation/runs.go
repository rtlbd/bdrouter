package reconciliation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// kind is reconciliation_runs.kind. The database fixes the list.
type kind string

const (
	ledgerIntegrity   kind = "ledger_integrity"
	requestSettlement kind = "request_settlement"
)

// level is a set of checks with its own runs.
type level struct {
	kind   kind
	checks []check
}

var levels = []level{{ledgerIntegrity, ledgerChecks}, {requestSettlement, requestChecks}}

// The window of a full run begins here. That is also how a full run is recognised.
var epoch = time.Unix(0, 0).UTC()

// fullEvery is the pause between two full runs of a level.
const fullEvery = 24 * time.Hour

// run is one row of reconciliation_runs.
type run struct {
	id         uuid.UUID
	start, end time.Time // by the clock of the database

	// droppedRecords is the gateway's counter of lost evidence at the last run that has it.
	droppedRecords int64
}

func (r run) full() bool { return r.start.Equal(epoch) }

// summary is reconciliation_runs.summary.
type summary struct {
	Found       map[billing.ItemCode]int `json:"found"`               // by code, with those that have an open item already
	Opened      int                      `json:"opened"`              // new items
	Truncated   []billing.ItemCode       `json:"truncated,omitempty"` // these checks may have found more
	Checkpoints int                      `json:"checkpoints,omitempty"`
	*evidence
}

// evidence says how far the gateway's records of the window can be trusted.
type evidence struct {
	// DroppedRecords is the last known value of the gateway's counter.
	DroppedRecords int64 `json:"dropped_records"`
	// Incomplete: the counter has changed. A higher value means lost records; a lower one means
	// a restart, which may have lost any number of them. A restart between two equal values
	// cannot be seen.
	Incomplete bool `json:"evidence_incomplete"`
	// Unknown: the gateway did not answer, so the value is the one of the run before. The next
	// answer is compared with it.
	Unknown bool `json:"evidence_unknown,omitempty"`
}

// run runs one level: over everything when that has not happened for a day, else over what is
// new since the last run. The reads share one snapshot. A settlement is one transaction, so a
// snapshot contains all of it or nothing, and traffic cannot cause a false finding.
func (s *Service) run(ctx context.Context, l level) error {
	r, err := s.begin(ctx, l.kind)
	if err != nil {
		return fmt.Errorf("begin the run: %w", err)
	}
	var sum summary
	if l.kind == requestSettlement {
		sum.evidence = s.evidence(ctx, r.droppedRecords)
	}
	opened, err := s.execute(ctx, l, r, &sum)
	if err != nil {
		return errors.Join(err, s.abort(ctx, r))
	}
	s.report(opened, "run_id", r.id.String())
	if sum.evidence != nil && sum.Incomplete {
		s.alert("evidence_incomplete", "run_id", r.id.String(), "dropped_records", sum.DroppedRecords,
			"dropped_records_before", r.droppedRecords)
	}
	if len(sum.Truncated) > 0 {
		s.log.Warn("reconciliation found more than it reports at once", "run_id", r.id.String(), "codes", sum.Truncated)
	}
	if r.full() && l.kind == ledgerIntegrity {
		return s.tidy(ctx)
	}
	return nil
}

// begin stores a new run. Its window starts where the last successful run ended, so a failed
// run leaves no gap. The end of the process does not cut the insert off: without its answer
// nobody would end a run that has been stored.
func (s *Service) begin(ctx context.Context, k kind) (run, error) {
	r := run{id: ids.New()}
	var last *time.Time
	var fullIsDue bool
	err := s.pool.QueryRow(ctx, `
		WITH done AS (
		    (SELECT window_start, window_end, summary FROM reconciliation_runs
		      WHERE kind = $1 AND status = 'succeeded' AND window_start > $2 ORDER BY window_start DESC LIMIT 1)
		    UNION ALL
		    (SELECT window_start, window_end, summary FROM reconciliation_runs
		      WHERE kind = $1 AND status = 'succeeded' AND window_start = $2 ORDER BY window_end DESC LIMIT 1))
		SELECT max(window_end), coalesce(max(window_end) FILTER (WHERE window_start = $2) < now() - $3::interval, true),
		       coalesce((SELECT (summary ->> 'dropped_records')::bigint FROM done ORDER BY window_end DESC LIMIT 1), 0)
		  FROM done`, k, epoch, fullEvery).Scan(&last, &fullIsDue, &r.droppedRecords)
	if err != nil {
		return run{}, err
	}
	r.start = epoch
	if last != nil && !fullIsDue {
		r.start = *last
	}
	work, cancel := detached(ctx)
	defer cancel()
	err = s.pool.QueryRow(work, `
		INSERT INTO reconciliation_runs (id, kind, window_start, window_end) VALUES ($1, $2, $3, now())
		RETURNING window_end`, r.id, k, r.start).Scan(&r.end)
	return r, err
}

// evidence asks the gateway how many records it has lost. Without an answer the run goes on:
// its own checks do not need the gateway.
func (s *Service) evidence(ctx context.Context, before int64) *evidence {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	health, err := s.health.EvidenceHealth(ctx)
	if err != nil {
		s.log.Warn("the gateway did not say how many records it has lost", "error", err.Error())
		return &evidence{DroppedRecords: before, Unknown: true}
	}
	return &evidence{DroppedRecords: health.DroppedRecords, Incomplete: health.DroppedRecords != before}
}

// execute reads, and then writes what it found together with the end of the run. It returns the
// items that are new.
func (s *Service) execute(ctx context.Context, l level, r run, sum *summary) ([]billing.Item, error) {
	in := scope{full: r.full()}
	if !in.full {
		in.from = firstID(r.start.Add(-s.settledAfter))
	}
	var (
		items       []billing.Item
		checkpoints []checkpoint
	)
	err := s.read(ctx, func(ctx context.Context, snapshot pgx.Tx) (err error) {
		items, sum.Truncated, err = s.inspect(ctx, snapshot, l.checks, in)
		if err == nil && l.kind == ledgerIntegrity {
			checkpoints, err = s.newCheckpoints(ctx, snapshot, in.full, firstID(r.end.Add(-s.settledAfter)))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	sum.Found = map[billing.ItemCode]int{}
	for i := range items {
		items[i].RunID = &r.id
		sum.Found[items[i].Code]++
	}

	var opened []billing.Item
	work, cancel := detached(ctx)
	defer cancel()
	err = pgx.BeginFunc(work, s.pool, func(tx pgx.Tx) (err error) {
		if opened, err = open(work, tx, items); err != nil {
			return err
		}
		sum.Opened = len(opened)
		if sum.Checkpoints, err = saveCheckpoints(work, tx, checkpoints); err != nil {
			return err
		}
		return finish(work, tx, r, "succeeded", sum)
	})
	return opened, err
}

// read gives a function one consistent, read-only view of the database.
func (s *Service) read(ctx context.Context, f func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error { return f(ctx, tx) })
}

func (s *Service) abort(ctx context.Context, r run) error {
	work, cancel := detached(ctx)
	defer cancel()
	return finish(work, s.pool, r, "failed", nil)
}

func finish(ctx context.Context, db wallet.Execer, r run, status string, sum *summary) error {
	var text *string
	if sum != nil {
		encoded, err := json.Marshal(sum)
		if err != nil {
			return err
		}
		value := string(encoded)
		text = &value
	}
	tag, err := db.Exec(ctx, `UPDATE reconciliation_runs SET status = $2, summary = $3::jsonb, finished_at = now()
	                           WHERE id = $1 AND status = 'running'`, r.id, status, text)
	if err != nil {
		return fmt.Errorf("end the run: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("end the run: it has ended already")
	}
	return nil
}

// open stores items and returns those that had no open item yet. The items of one check are
// sorted by subject, so two processes that store the same ones do not lock each other out.
func open(ctx context.Context, tx pgx.Tx, items []billing.Item) ([]billing.Item, error) {
	var opened []billing.Item
	for _, i := range items {
		db := inserts{Execer: tx}
		if err := billing.AddItem(ctx, &db, i); err != nil {
			return nil, fmt.Errorf("open an item: %w", err)
		}
		if db.rows > 0 {
			opened = append(opened, i)
		}
	}
	return opened, nil
}

// inserts counts the rows of the statements that pass through it.
type inserts struct {
	wallet.Execer
	rows int64
}

func (i *inserts) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := i.Execer.Exec(ctx, sql, args...)
	i.rows += tag.RowsAffected()
	return tag, err
}

// report raises one alert for each new item. Every finding of reconciliation is critical.
func (s *Service) report(opened []billing.Item, attrs ...any) {
	for _, i := range opened {
		item := []any{"code", string(i.Code), "subject_type", string(i.SubjectType), "subject_id", i.SubjectID}
		if i.DeltaMicros != nil {
			item = append(item, "delta_micros", *i.DeltaMicros, "currency", i.Currency)
		}
		s.alert("item_opened", append(item, attrs...)...)
	}
}

// tidy deletes delivered events that nobody needs any more and closes the runs of processes
// that died.
func (s *Service) tidy(ctx context.Context) error {
	work, cancel := detached(ctx)
	defer cancel()
	_, err1 := s.pool.Exec(work, "DELETE FROM outbox_events WHERE processed_at < now() - $1::interval", keepEvents)
	_, err2 := s.pool.Exec(work, `UPDATE reconciliation_runs SET status = 'failed', finished_at = now()
	                               WHERE status = 'running' AND started_at < now() - $1::interval`, 2*readTimeout)
	if err := errors.Join(err1, err2); err != nil {
		return fmt.Errorf("tidy up: %w", err)
	}
	return nil
}
