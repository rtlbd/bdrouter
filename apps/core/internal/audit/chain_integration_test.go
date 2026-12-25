//go:build integration

package audit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

type fixture struct {
	*testing.T
	owner    *pgx.Conn
	pool     *pgxpool.Pool // role bdrouter_worker
	app      *pgxpool.Pool // role bdrouter_app
	staff    *pgxpool.Pool // role bdrouter_staff
	store    FileStore
	service  *Service
	registry *prometheus.Registry
	logged   *bytes.Buffer // read it only when Run has ended
}

func newFixture(t *testing.T) *fixture {
	roles := migrationstest.New(t)
	open := func(db config.Database) *pgxpool.Pool {
		pool, err := database.OpenPool(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	pool := open(roles.Worker)
	f := &fixture{T: t, owner: migrationstest.Connect(t, roles.Owner), staff: open(roles.Staff), app: open(roles.App), pool: pool, registry: prometheus.NewRegistry(),
		store: FileStore{Path: filepath.Join(t.TempDir(), "heads.jsonl")}, logged: &bytes.Buffer{}}
	f.service = New(pool, f.store, config.Intervals{AuditExport: time.Hour, AuditVerify: time.Hour},
		slog.New(slog.NewTextHandler(f.logged, nil)), f.registry)
	return f
}

// write adds rows of every shape.
func (f *fixture) write(n int) {
	f.Helper()
	user, org := ids.New(), ids.New()
	shapes := []Entry{
		{Actor: User(user), OrgID: &org, Action: KeyUpdated, TargetType: "api_key", TargetID: ids.New().String(),
			Client: webapi.Client{IP: netip.MustParseAddr("192.0.2.1"), UserAgent: "ব্রাউজার 5:x -"},
			Before: map[string]any{"rpm_limit": nil}, After: map[string]any{"rpm_limit": 5, "name": "ক\"\\\n", "models": []string{"a", "b"}}},
		{Actor: System, Action: ApprovalExpired, TargetType: "approval_request"},
		{Actor: Staff(user), Action: UsersViewed, TargetType: "user", After: map[string]any{},
			Client: webapi.Client{IP: netip.MustParseAddr("2001:db8::1")}},
	}
	for i := range n {
		row := shapes[i%len(shapes)]
		begin := f.staff.Begin
		if row.Actor.kind == "user" {
			begin = f.app.Begin
		}
		tx, err := begin(f.Context())
		if err == nil {
			err = errors.Join(Write(f.Context(), tx, row), tx.Commit(f.Context()))
		}
		if err != nil {
			f.Fatal(err)
		}
	}
}

// tamper runs statements as somebody who owns the database and can switch the triggers off.
func (f *fixture) tamper(statements string) {
	f.Helper()
	const triggers = `ALTER TABLE audit_logs %[1]s TRIGGER USER; ALTER TABLE audit_head_exports %[1]s TRIGGER USER;`
	if _, err := f.owner.Exec(f.Context(), fmt.Sprintf(triggers, "DISABLE")+statements+";"+fmt.Sprintf(triggers, "ENABLE")); err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) export() {
	f.Helper()
	if err := f.service.Export(f.Context()); err != nil {
		f.Fatal(err)
	}
}

// verify compares the findings, each as "event seq".
func (f *fixture) verify(want ...string) Head {
	f.Helper()
	head, findings, err := f.service.Verify(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	f.compare(findings, want...)
	return head
}

func (f *fixture) compare(findings []Finding, want ...string) {
	f.Helper()
	got := make([]string, len(findings))
	for i, finding := range findings {
		got[i] = fmt.Sprint(finding.Event, " ", finding.Seq)
	}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		f.Errorf("findings %v, want %v", got, want)
	}
}

// stored returns the positions of the heads in the store.
func (f *fixture) stored() []int64 {
	f.Helper()
	heads, err := f.store.Heads(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	seqs := []int64{}
	for _, h := range heads {
		seqs = append(seqs, h.Seq)
	}
	return seqs
}

func (f *fixture) count(sql string) (n int) {
	f.Helper()
	if err := f.pool.QueryRow(f.Context(), sql).Scan(&n); err != nil {
		f.Fatal(err)
	}
	return n
}

func TestExportAndVerifyAnIntactChain(t *testing.T) {
	f := newFixture(t)
	// An empty log has no head.
	f.export()
	if head := f.verify(); head != (Head{}) || len(f.stored()) != 0 {
		t.Errorf("an empty log: head %v, stored %v", head, f.stored())
	}

	f.write(7)
	head := f.verify()
	var inDatabase []byte
	if err := f.pool.QueryRow(t.Context(), "SELECT row_hash FROM audit_logs WHERE seq = 7").Scan(&inDatabase); err != nil {
		t.Fatal(err)
	}
	if head.Seq != 7 || !bytes.Equal(head.RowHash[:], inDatabase) {
		t.Errorf("head %v, want the row 7 with %x", head, inDatabase)
	}
	f.export()
	f.export() // the same head again
	f.write(1)
	f.export()
	heads, err := f.store.Heads(t.Context())
	if err != nil || len(heads) != 2 || heads[0].place() != head || heads[1].Seq != 8 || time.Since(heads[0].ExportedAt) > time.Minute {
		t.Errorf("stored %v, %v", heads, err)
	}
	if n := f.count("SELECT count(*) FROM audit_head_exports JOIN audit_logs USING (seq, row_hash) WHERE seq IN (7, 8)"); n != 2 {
		t.Errorf("%d heads are listed, want 2", n)
	}
	f.verify()

	// A crash between the store and the table: the next round completes the list.
	f.tamper("DELETE FROM audit_head_exports WHERE seq = 8")
	f.verify()
	f.export()
	if n := f.count("SELECT count(*) FROM audit_head_exports"); n != 2 || !reflect.DeepEqual(f.stored(), []int64{7, 8}) {
		t.Errorf("%d heads are listed, stored %v", n, f.stored())
	}
}

// rewrite computes the chain again from a row on, as the owner of the database can.
const rewrite = `
	DO $$ DECLARE r audit_logs; prev bytea; BEGIN
		FOR r IN SELECT * FROM audit_logs ORDER BY seq LOOP
			IF prev IS NOT NULL THEN r.prev_hash := prev; END IF;
			prev := audit_row_hash(r);
			UPDATE audit_logs SET prev_hash = r.prev_hash, row_hash = prev WHERE seq = r.seq;
		END LOOP;
		UPDATE audit_chain SET row_hash = prev;
	END $$`

func TestVerifyFindsWhatWasAltered(t *testing.T) {
	const change = "UPDATE audit_logs SET action = 'user.viewed' WHERE seq = 2"
	const unlist = "DELETE FROM audit_head_exports WHERE seq = 5;"
	// Six rows, of which the heads 3 and 5 are exported.
	for name, c := range map[string]struct {
		tamper string
		store  func(raw string) string // the content of the file afterwards; "" deletes it
		intact int64                   // the head that Verify returns
		want   []string
	}{
		"nothing": {intact: 6},
		"a changed row, and a function that hides it": {
			tamper: change + "; CREATE OR REPLACE FUNCTION audit_row_hash(r audit_logs) RETURNS bytea LANGUAGE sql STABLE AS 'SELECT r.row_hash'",
			intact: 1, want: []string{"chain_broken 2"}},
		"a changed address":                    {tamper: "UPDATE audit_logs SET ip = NULL WHERE seq = 4", intact: 3, want: []string{"chain_broken 4"}},
		"a changed time":                       {tamper: "UPDATE audit_logs SET created_at = created_at + interval '1 microsecond' WHERE seq = 6", intact: 5, want: []string{"chain_broken 6"}},
		"a changed row with a hash of its own": {tamper: change + "; UPDATE audit_logs l SET row_hash = audit_row_hash(l) WHERE seq = 2", intact: 2, want: []string{"chain_broken 3"}},
		"a removed row":                        {tamper: "DELETE FROM audit_logs WHERE seq = 2", intact: 1, want: []string{"chain_gap 2"}},
		"a removed first row":                  {tamper: "DELETE FROM audit_logs WHERE seq = 1", intact: 0, want: []string{"chain_gap 1"}},
		"removed last rows":                    {tamper: unlist + "DELETE FROM audit_logs WHERE seq >= 5", intact: 4, want: []string{"head_mismatch 5"}},
		"an emptied log":                       {tamper: "TRUNCATE audit_logs, audit_head_exports", intact: 0, want: []string{"head_mismatch 3"}},
		"a chain rewritten consistently":       {tamper: change + ";" + rewrite, intact: 6, want: []string{"head_mismatch 3"}},
		"a chain and a list rewritten consistently": {
			tamper: change + ";" + rewrite + "; UPDATE audit_head_exports e SET row_hash = l.row_hash FROM audit_logs l WHERE l.seq = e.seq",
			intact: 6, want: []string{"head_mismatch 3", "head_store_incomplete 3"}},
		// Rows that nobody appended. The API shows them like every other row.
		"a row before the first one": {tamper: "INSERT INTO audit_logs SELECT (jsonb_populate_record(l, jsonb_build_object('id', gen_random_uuid(), 'seq', 0))).* FROM audit_logs l WHERE seq = 1",
			intact: 6, want: []string{"chain_broken 0"}},
		"a deleted store": {store: func(string) string { return "" }, intact: 6, want: []string{"head_store_incomplete 3"}},
		"a cut store": {store: func(raw string) string { return raw[:strings.Index(raw, "\n")+1] },
			intact: 6, want: []string{"head_store_incomplete 5"}},
		"a changed store": {store: func(raw string) string { return strings.Replace(raw, `"seq":5`, `"seq":4`, 1) },
			intact: 6, want: []string{"head_mismatch 4", "head_store_incomplete 5"}},
		"a deleted store and a chain rewritten consistently": {tamper: change + ";" + rewrite, store: func(string) string { return "" },
			intact: 6, want: []string{"head_store_incomplete 3"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.write(3)
			f.export()
			f.write(2)
			f.export()
			f.write(1)
			if c.tamper != "" {
				f.tamper(c.tamper)
			}
			if c.store != nil {
				raw, err := os.ReadFile(f.store.Path)
				if err != nil {
					t.Fatal(err)
				}
				if changed := c.store(string(raw)); changed == "" {
					err = os.Remove(f.store.Path)
				} else {
					err = os.WriteFile(f.store.Path, []byte(changed), 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if head := f.verify(c.want...); head.Seq != c.intact {
				t.Errorf("intact up to %d, want %d", head.Seq, c.intact)
			}

			// A head of a log that was altered never gets into the store.
			before, altered := f.stored(), false
			for _, event := range c.want {
				altered = altered || !strings.HasPrefix(event, "head_store_incomplete")
			}
			err := f.service.Export(t.Context())
			if after := f.stored(); (err != nil) != altered || altered != reflect.DeepEqual(after, before) {
				t.Errorf("the export: %v, stored %v, then %v", err, before, after)
			}
		})
	}
}

// Any process of BDRouter can add a row to audit_head_exports. It raises an alert, and it does not
// switch the export off.
func TestAForgedListDoesNotStopTheExport(t *testing.T) {
	f := newFixture(t)
	f.write(3)
	if _, err := f.pool.Exec(t.Context(), "INSERT INTO audit_head_exports (seq, row_hash) VALUES (2, sha256('a')), (3, sha256('b'))"); err != nil {
		t.Fatal(err)
	}
	f.verify("head_store_incomplete 2")
	f.export()
	f.write(1)
	f.export()
	if got := f.stored(); !reflect.DeepEqual(got, []int64{3, 4}) {
		t.Errorf("stored %v, want 3 and 4", got)
	}
	f.verify("head_store_incomplete 2") // until somebody has looked at it
	f.tamper(rewrite + "; UPDATE audit_logs SET action = 'user.viewed' WHERE seq = 1;" + rewrite)
	f.verify("head_mismatch 3", "head_store_incomplete 2")
}

func TestRowsThatNoHeadCoversInTimeAreStale(t *testing.T) {
	f := newFixture(t)
	f.write(2)
	f.export()
	f.write(2)
	f.verify()
	f.service.intervals.AuditExport = time.Millisecond
	time.Sleep(10 * time.Millisecond)
	f.verify("export_stale 3")
	// A row in the list covers nothing.
	if _, err := f.pool.Exec(t.Context(), "INSERT INTO audit_head_exports (seq, row_hash) SELECT seq, row_hash FROM audit_logs WHERE seq = 4"); err != nil {
		t.Fatal(err)
	}
	f.verify("head_store_incomplete 4", "export_stale 3")
	f.export()
	f.verify()
}

func TestALogOfSeveralBatches(t *testing.T) {
	f := newFixture(t)
	if _, err := f.owner.Exec(t.Context(), `
		INSERT INTO audit_logs (id, actor_type, action, target_type)
		SELECT gen_random_uuid(), 'system', 'approval_request.expired', 'approval_request' FROM generate_series(1, $1)`, 2*batchRows); err != nil {
		t.Fatal(err)
	}
	if head := f.verify(); head.Seq != 2*batchRows {
		t.Errorf("head %d", head.Seq)
	}
	f.tamper(fmt.Sprintf("UPDATE audit_logs SET target_id = 'x' WHERE seq = %d; DELETE FROM audit_logs WHERE seq = %d", batchRows+1, batchRows+3))
	if head := f.verify(fmt.Sprint("chain_broken ", batchRows+1)); head.Seq != batchRows {
		t.Errorf("head %d", head.Seq)
	}
	f.tamper(fmt.Sprintf("DELETE FROM audit_logs WHERE seq = %d", batchRows+1))
	f.verify(fmt.Sprint("chain_gap ", batchRows+1))
}

// Two rows with one place: the owner of the database can drop the constraint. At the end of a batch
// the second one is neither in this batch nor in the next.
func TestASecondRowWithTheSamePlaceIsFound(t *testing.T) {
	f := newFixture(t)
	if _, err := f.owner.Exec(t.Context(), `
		INSERT INTO audit_logs (id, actor_type, action, target_type)
		SELECT gen_random_uuid(), 'system', 'approval_request.expired', 'approval_request' FROM generate_series(1, $1)`, batchRows+1); err != nil {
		t.Fatal(err)
	}
	f.tamper("ALTER TABLE audit_logs DROP CONSTRAINT audit_logs_seq_key CASCADE")
	for _, seq := range []int{batchRows, 2} {
		f.tamper(fmt.Sprintf("INSERT INTO audit_logs SELECT (jsonb_populate_record(l, jsonb_build_object('id', gen_random_uuid()))).* FROM audit_logs l WHERE seq = %d", seq))
		f.verify(fmt.Sprint("chain_broken ", seq))
	}
}

// Between two full rounds the job reads the new rows only, and what it has verified it remembers.
func TestARoundReadsTheNewRowsAndOnceADayAllOfThem(t *testing.T) {
	f := newFixture(t)
	f.write(3)
	var p progress
	round := func(want ...string) {
		t.Helper()
		c, err := f.service.check(t.Context(), &p)
		if err != nil {
			t.Fatal(err)
		}
		f.compare(c.findings, want...)
	}
	round()
	f.write(2)
	round()
	if p.verified.Seq != 5 {
		t.Errorf("verified up to %d, want 5", p.verified.Seq)
	}
	f.tamper("UPDATE audit_logs SET action = 'user.viewed' WHERE seq = 1")
	round() // an old row
	p.fullAt = time.Now().Add(-fullEvery)
	round("chain_broken 1")
	round("chain_broken 1") // in every round, not once a day
	f.tamper("UPDATE audit_logs SET action = 'api_key.updated' WHERE seq = 1")
	round()
	round()
	// The last row, which was never exported: the job knows that it was there.
	f.tamper("DELETE FROM audit_logs WHERE seq = 5")
	round("head_mismatch 5")
	round("head_mismatch 5")
	f.write(1)
	round("head_mismatch 5")
	p.fullAt = time.Now().Add(-fullEvery)
	round("chain_gap 5", "head_mismatch 5")
}

func TestRun(t *testing.T) {
	f := newFixture(t)
	f.write(2)
	f.service.intervals = config.Intervals{AuditExport: 20 * time.Millisecond, AuditVerify: 30 * time.Millisecond}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.service.Run(ctx) }()
	wait := func(what string, reached func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !reached(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("not reached: %s", what)
			}
		}
	}
	exported := func(seq int64) func() bool {
		return func() bool { s := f.stored(); return len(s) > 0 && s[len(s)-1] == seq }
	}
	alert := func(event string, atLeast float64) func() bool {
		return func() bool { return f.alerts(event) >= atLeast }
	}
	wait("the first export", exported(2))
	f.write(1)
	wait("the next one", exported(3))
	if n := f.alerts(chainBroken) + f.alerts(chainGap) + f.alerts(headMismatch) + f.alerts(headStoreIncomplete) + f.alerts("export_failed") + f.alerts("verify_failed"); n != 0 {
		t.Errorf("%v alerts about an intact chain", n)
	}
	if err := os.Remove(f.store.Path); err != nil {
		t.Fatal(err)
	}
	wait("the lost store, again and again", alert(headStoreIncomplete, 3))
	f.tamper("DELETE FROM audit_head_exports; DELETE FROM audit_logs WHERE seq = 3")
	wait("the removed row, again and again", alert(headMismatch, 3))
	f.pool.Close() // the database is away
	wait("a failed verification", alert("verify_failed", 2))
	wait("a failed export", alert("export_failed", 2))
	select {
	case err := <-done:
		t.Fatalf("Run returned %v before its end", err)
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run: %v", err)
	}
	if !strings.Contains(f.logged.String(), `msg="audit alert" event=head_mismatch seq=3`) {
		t.Errorf("logged %s", f.logged.String())
	}
}

func (f *fixture) alerts(event string) float64 {
	f.Helper()
	families, err := f.registry.Gather()
	if err != nil {
		f.Fatal(err)
	}
	for _, family := range families {
		for _, m := range family.GetMetric() {
			if m.GetLabel()[0].GetValue() == event {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

type failingStore struct{ FileStore }

func (failingStore) Append(context.Context, Head) error { return errors.New("the disk is full") }

// A head that the store did not take is in no list, or it would look like a lost copy.
func TestAHeadIsListedOnlyWhenItIsStored(t *testing.T) {
	f := newFixture(t)
	f.write(1)
	f.service.store = failingStore{f.store}
	if err := f.service.Export(t.Context()); err == nil || !strings.Contains(err.Error(), "the disk is full") {
		t.Errorf("Export: %v", err)
	}
	if n := f.count("SELECT count(*) FROM audit_head_exports"); n != 0 {
		t.Errorf("%d heads are listed", n)
	}
	f.verify()
}

// Two workers export and verify while the log grows. Neither takes the work of the other for a loss.
func TestWorkersSideBySideFindNothing(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	var writers, workers sync.WaitGroup
	for range 2 {
		writers.Go(func() { f.write(150) })
		workers.Go(func() {
			var p progress
			for ctx.Err() == nil {
				if findings, err := f.service.export(t.Context(), &p); err != nil || len(findings) > 0 {
					t.Errorf("export: %v, %v", findings, err)
				}
			}
		})
		workers.Go(func() {
			for ctx.Err() == nil {
				if _, findings, err := f.service.Verify(t.Context()); err != nil || len(findings) > 0 {
					t.Errorf("verify: %v, %v", findings, err)
				}
			}
		})
	}
	writers.Wait()
	cancel()
	workers.Wait()
	f.export()
	if head := f.verify(); head.Seq != 300 {
		t.Errorf("head %d, want 300", head.Seq)
	}
	if len(f.stored()) < 3 {
		t.Errorf("only %v were stored: the workers did not overlap", f.stored())
	}
}
