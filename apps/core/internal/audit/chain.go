package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const (
	// fullEvery is the time after which the job computes the whole chain again.
	fullEvery = 24 * time.Hour
	// batchRows bounds one statement that reads the log.
	batchRows = 5000
	// readTimeout bounds the reads of one round. A full one reads the whole log.
	readTimeout = 30 * time.Minute
	// writeTimeout bounds the export of one head. An export that has begun does not stop when the
	// process is asked to stop.
	writeTimeout = 10 * time.Second
	// staleAfter is the age, in export intervals, at which a row must be covered by a head outside.
	staleAfter = 3
)

// Head is the end of the chain at one moment. It fixes every row up to Seq.
type Head struct {
	Seq        int64
	RowHash    [sha256.Size]byte
	ExportedAt time.Time
}

// place is the head without the time of its export, for comparisons.
func (h Head) place() Head { return Head{Seq: h.Seq, RowHash: h.RowHash} }

func places(heads []Head) map[Head]bool {
	set := make(map[Head]bool, len(heads))
	for _, h := range heads {
		set[h.place()] = true
	}
	return set
}

// HeadStore keeps heads outside the database. Its production form waits for OD-11.
type HeadStore interface {
	// Append adds a head. It returns only when the head is stored.
	Append(ctx context.Context, h Head) error
	// Heads returns every head, oldest first.
	Heads(ctx context.Context) ([]Head, error)
}

// Service exports the head and verifies the chain. Any number of processes may run it.
type Service struct {
	pool      *pgxpool.Pool
	store     HeadStore
	intervals config.Intervals
	log       *slog.Logger
	alerts    *prometheus.CounterVec
}

// New returns the job of the worker.
func New(pool *pgxpool.Pool, store HeadStore, intervals config.Intervals, log *slog.Logger, registry prometheus.Registerer) *Service {
	s := &Service{pool: pool, store: store, intervals: intervals, log: log, alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bdrouter_audit_alerts_total",
		Help: "Findings about the audit chain that staff must look at.",
	}, []string{"event"})}
	registry.MustRegister(s.alerts)
	return s
}

// progress is what the job remembers between two rounds.
type progress struct {
	verified Head      // the chain was intact up to here
	fullAt   time.Time // when every row was last verified without a finding
}

// Run exports and verifies until ctx ends. A round that fails is an alert, never an error. It
// begins with the whole log.
func (s *Service) Run(ctx context.Context) error {
	export, verify := time.NewTicker(s.intervals.AuditExport), time.NewTicker(s.intervals.AuditVerify)
	defer export.Stop()
	defer verify.Stop()
	var p progress
	// The export comes first, so that a worker that was away does not call its own delay stale.
	s.exportRound(ctx, &p)
	s.verifyRound(ctx, &p)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-export.C:
			s.exportRound(ctx, &p)
		case <-verify.C:
			s.verifyRound(ctx, &p)
		}
	}
}

func (s *Service) exportRound(ctx context.Context, p *progress) {
	s.report(ctx, "export_failed", func() ([]Finding, error) { return s.export(ctx, p) })
}

func (s *Service) verifyRound(ctx context.Context, p *progress) {
	s.report(ctx, "verify_failed", func() ([]Finding, error) {
		c, err := s.check(ctx, p)
		if err != nil {
			return nil, err
		}
		stale, err := s.stale(ctx, c)
		return append(c.findings, stale...), err
	})
}

// report turns the result of a round into alerts. Work that was cut off by the end of the process
// is no failure.
func (s *Service) report(ctx context.Context, failure string, round func() ([]Finding, error)) {
	findings, err := round()
	for _, f := range findings {
		s.alert(f.Event, "seq", f.Seq)
	}
	if err != nil && ctx.Err() == nil {
		s.alert(failure, "error", err.Error())
	}
}

func (s *Service) alert(event string, attrs ...any) {
	s.alerts.WithLabelValues(event).Inc()
	s.log.Error("audit alert", append([]any{"event", event}, attrs...)...)
}

// Export copies the present head, unless the store has it already. What was exported before is what
// the store says: every process with the role bdrouter_worker can add a row to audit_head_exports. It
// verifies the whole chain before, and refuses a head that does not follow from it or that
// contradicts the store.
func (s *Service) Export(ctx context.Context) error {
	findings, err := s.export(ctx, &progress{})
	for _, f := range findings {
		if f.altered() {
			err = errors.Join(err, fmt.Errorf("the head is not exported: %s at %d", f.Event, f.Seq))
		}
	}
	return err
}

func (s *Service) export(ctx context.Context, p *progress) ([]Finding, error) {
	c, err := s.check(ctx, p)
	if err != nil || c.altered() || c.head.Seq == 0 {
		return c.findings, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	// The store comes first: a head in the table that the store lacks means that a copy was lost.
	if !c.stored[c.head] {
		h := c.head
		h.ExportedAt = time.Now().UTC()
		if err := s.store.Append(ctx, h); err != nil {
			return c.findings, fmt.Errorf("store the head %d: %w", h.Seq, err)
		}
	}
	if c.listed[c.head] {
		return c.findings, nil
	}
	_, err = s.pool.Exec(ctx, "INSERT INTO audit_head_exports (seq, row_hash) VALUES ($1, $2) ON CONFLICT DO NOTHING", c.head.Seq, c.head.RowHash[:])
	if err != nil {
		return c.findings, fmt.Errorf("list the head %d: %w", c.head.Seq, err)
	}
	return c.findings, nil
}

// Finding says what is wrong with the chain.
type Finding struct {
	Event string // chain_broken, chain_gap, head_mismatch, head_store_incomplete or export_stale
	Seq   int64
}

const (
	chainBroken         = "chain_broken"          // the row does not have the hash of its content and its predecessor, or was never appended
	chainGap            = "chain_gap"             // the row is missing, and later ones exist
	headMismatch        = "head_mismatch"         // the row is missing or not the one that was there when its head was copied
	headStoreIncomplete = "head_store_incomplete" // the head was exported, and the store lacks it
	exportStale         = "export_stale"          // the first row that no head outside covers in time
)

// altered tells whether the log is not what it was.
func (f Finding) altered() bool {
	return f.Event == chainBroken || f.Event == chainGap || f.Event == headMismatch
}

// Verify computes the hashes of all rows from the first one, outside the database, and compares
// them with the stored ones and with every head in the store. It also looks for heads of
// audit_head_exports that the store lacks: then the copy outside was lost or cut, and an empty one
// proves nothing. No finding means that the chain is intact up to the head that it returns. Of each
// event it reports the first place only.
func (s *Service) Verify(ctx context.Context) (Head, []Finding, error) {
	c, err := s.check(ctx, &progress{})
	if err != nil {
		return Head{}, nil, err
	}
	stale, err := s.stale(ctx, c)
	if err != nil {
		return Head{}, nil, err
	}
	return c.head, append(c.findings, stale...), nil
}

// check is the result of one verification.
type check struct {
	head     Head          // the end of the part that is intact
	covered  int64         // the last row that a head in the store confirms
	stored   map[Head]bool // what the store has
	listed   map[Head]bool // what audit_head_exports has
	findings []Finding
}

func (c check) altered() bool { return slices.ContainsFunc(c.findings, Finding.altered) }

// check verifies the rows after the last verified one, or all of them when it is time for that, and
// compares every head with the row that it belongs to. Progress moves only when nothing was
// altered, so that a finding comes back in every round.
func (s *Service) check(ctx context.Context, p *progress) (check, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	// The order matters while another worker exports: it stores the head of a row that exists, and
	// lists it after that. Whoever reads in the opposite order finds everything that must be there.
	listed, err := s.heads(ctx, "SELECT seq, row_hash FROM audit_head_exports ORDER BY seq")
	if err != nil {
		return check{}, fmt.Errorf("read the exported heads: %w", err)
	}
	stored, err := s.store.Heads(ctx)
	if err != nil {
		return check{}, fmt.Errorf("read the store of heads: %w", err)
	}
	c := check{stored: places(stored), listed: places(listed)}

	began, from, full := time.Now(), p.verified, time.Since(p.fullAt) >= fullEvery
	if full {
		from = Head{}
	}
	head, broken, err := s.follow(ctx, from)
	if err == nil && full && broken == nil {
		broken, err = s.inserted(ctx, head)
	}
	if err != nil {
		return check{}, fmt.Errorf("read the audit log: %w", err)
	}
	c.head = head
	mismatch, covered, err := s.compare(ctx, stored)
	if err == nil && mismatch == nil && p.verified.Seq > 0 {
		// The memory of the job is a place outside the database, too.
		mismatch, _, err = s.compare(ctx, []Head{p.verified})
	}
	if err != nil {
		return check{}, fmt.Errorf("compare the heads: %w", err)
	}
	c.covered = covered
	for _, f := range []*Finding{broken, mismatch, missing(listed, c.stored)} {
		if f != nil {
			c.findings = append(c.findings, *f)
		}
	}
	if !c.altered() {
		p.verified = c.head
		if full {
			p.fullAt = began
		}
	}
	return c, nil
}

// follow computes the chain from a verified head to its end. It returns the last intact head and
// the first row that is wrong. The columns are the canonical serialisation of migration 0014; the
// hash is computed here, because whoever rewrites the log can replace a function of the database.
func (s *Service) follow(ctx context.Context, head Head) (Head, *Finding, error) {
	for {
		rows, err := s.pool.Query(ctx, `
			SELECT seq, ARRAY[seq::text, id::text, actor_type, actor_id::text, org_id::text, action, target_type, target_id,
			                  ip::text, user_agent, before::text, after::text, (extract(epoch FROM created_at) * 1000000)::bigint::text],
			       prev_hash, row_hash
			  FROM audit_logs WHERE seq > $1 ORDER BY seq LIMIT $2`, head.Seq, batchRows)
		if err != nil {
			return Head{}, nil, err
		}
		var (
			seq       int64
			fields    []*string
			prev, own []byte
			broken    *Finding
		)
		tag, err := pgx.ForEachRow(rows, []any{&seq, &fields, &prev, &own}, func() error {
			if broken != nil {
				return nil
			}
			if seq != head.Seq+1 {
				if broken = (&Finding{chainGap, head.Seq + 1}); seq == head.Seq {
					broken = &Finding{chainBroken, seq} // a second row with this place
				}
				return nil
			}
			sum := rowHash(head.RowHash, fields)
			if !bytes.Equal(prev, head.RowHash[:]) || !bytes.Equal(own, sum[:]) {
				broken = &Finding{chainBroken, seq}
				return nil
			}
			head = Head{Seq: seq, RowHash: sum}
			return nil
		})
		if err != nil {
			return Head{}, nil, err
		}
		if broken != nil || tag.RowsAffected() < batchRows {
			return head, broken, nil
		}
	}
}

// inserted looks for a row up to the intact head that is no part of the chain: one before the first
// row, or a second one with the same place, which needs a dropped constraint. The API would show it
// like every other row.
func (s *Service) inserted(ctx context.Context, head Head) (*Finding, error) {
	var seq int64
	err := s.pool.QueryRow(ctx, `
		SELECT seq FROM audit_logs WHERE seq <= $1 GROUP BY seq HAVING seq < 1 OR count(*) > 1 ORDER BY seq LIMIT 1`, head.Seq).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Finding{chainBroken, seq}, nil
}

// rowHash is the hash of a row after another one: every field as "<length in bytes>:<text>", and
// "-" for null.
func rowHash(prev [sha256.Size]byte, fields []*string) [sha256.Size]byte {
	content := slices.Clone(prev[:])
	for _, field := range fields {
		if field == nil {
			content = append(content, '-')
			continue
		}
		content = strconv.AppendInt(content, int64(len(*field)), 10)
		content = append(content, ':')
		content = append(content, *field...)
	}
	return sha256.Sum256(content)
}

// missing returns the first listed head that the store lacks.
func missing(listed []Head, stored map[Head]bool) *Finding {
	for _, h := range listed {
		if !stored[h] {
			return &Finding{headStoreIncomplete, h.Seq}
		}
	}
	return nil
}

// compare looks for the first known head whose row is missing or has another hash, and for the
// last one that the log confirms. The stored hashes of the intact rows are those that follow
// computed, now or in an earlier round.
func (s *Service) compare(ctx context.Context, known []Head) (mismatch *Finding, confirmed int64, err error) {
	seqs := make([]int64, len(known))
	for i, h := range known {
		seqs[i] = h.Seq
	}
	rows, err := s.heads(ctx, "SELECT seq, row_hash FROM audit_logs WHERE seq = ANY($1)", seqs)
	if err != nil {
		return nil, 0, err
	}
	inLog := places(rows)
	for _, h := range known {
		if inLog[h.place()] {
			confirmed = max(confirmed, h.Seq)
		} else if mismatch == nil || h.Seq < mismatch.Seq {
			mismatch = &Finding{headMismatch, h.Seq}
		}
	}
	return mismatch, confirmed, nil
}

// heads reads positions and hashes. A hash of another length becomes zeros, which no row has.
func (s *Service) heads(ctx context.Context, sql string, args ...any) ([]Head, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Head, error) {
		var h Head
		var hash []byte
		err := row.Scan(&h.Seq, &hash)
		if len(hash) == len(h.RowHash) {
			copy(h.RowHash[:], hash)
		}
		return h, err
	})
}

// stale looks for a row that no head in the store covers although it is old enough.
func (s *Service) stale(ctx context.Context, c check) ([]Finding, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var seq int64
	err := s.pool.QueryRow(ctx, `
		SELECT seq FROM (SELECT seq, created_at FROM audit_logs WHERE seq > $1 ORDER BY seq LIMIT 1) AS first
		 WHERE created_at < now() - $2::interval`, c.covered, staleAfter*s.intervals.AuditExport).Scan(&seq)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("look for rows that are not exported: %w", err)
	}
	return []Finding{{exportStale, seq}}, nil
}
