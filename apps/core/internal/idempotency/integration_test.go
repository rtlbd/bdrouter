//go:build integration

package idempotency_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

type fixture struct {
	*testing.T
	store *idempotency.Store // of the Management API
	staff *idempotency.Store // of the Admin API
	pool  *pgxpool.Pool      // of the Management API
	jobs  *pgxpool.Pool      // of the background jobs
	owner *pgx.Conn
}

var (
	scope = idempotency.Scope{Principal: "user:1", OrgID: uuid.MustParse("00000000-0000-7000-8000-000000000001"), Operation: "POST /things"}
	body  = []byte(`{"password": "dev-only-body-password"}`)
)

func setUp(t *testing.T) fixture {
	t.Helper()
	roles := migrationstest.New(t)
	open := func(db config.Database) *pgxpool.Pool {
		pool, err := database.OpenPool(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	hasher := crypto.NewHasher(config.NewSecret("dev-only-idempotency-key"), crypto.ForIdempotency)
	pool := open(roles.App)
	return fixture{t, idempotency.New(pool, hasher), idempotency.New(open(roles.Staff), hasher), pool, open(roles.Worker), migrationstest.Connect(t, roles.Owner)}
}

func (f fixture) move(change string) {
	f.Helper()
	if tag, err := f.owner.Exec(f.Context(), "UPDATE idempotency_keys SET "+change); err != nil || tag.RowsAffected() == 0 {
		f.Fatalf("%s: %v, %v", change, tag, err)
	}
}

func (f fixture) begin() *idempotency.Claim {
	f.Helper()
	claim, replayed, err := f.store.Begin(f.Context(), scope, "k", body)
	if claim == nil || replayed != nil || err != nil {
		f.Fatalf("no claim: %v, %v", replayed, err)
	}
	return claim
}

func (f fixture) complete(claim *idempotency.Claim, r idempotency.Result) error {
	return pgx.BeginFunc(f.Context(), f.pool, func(tx pgx.Tx) error { return claim.Complete(f.Context(), tx, r) })
}

func (f fixture) rows() (n int) {
	f.Helper()
	if err := f.owner.QueryRow(f.Context(), "SELECT count(*) FROM idempotency_keys").Scan(&n); err != nil {
		f.Fatal(err)
	}
	return n
}

// Every row of the decision table of Begin, for the same and for another body.
func TestBegin(t *testing.T) {
	f := setUp(t)
	id := ids.New()
	const lockOver, expired = "locked_until = now() - interval '1 second'", "expires_at = now() - interval '1 second'"
	thing := idempotency.Result{Status: 201, ResourceType: "api_key", ResourceID: id}
	answer := idempotency.Result{Status: 202, Body: map[string]string{"message": "ok"}}
	for _, c := range []struct {
		name        string
		result      *idempotency.Result
		change      string
		same, other error // nil for a claim or a stored answer
		replayed    bool
	}{
		{"running", nil, "", problem.IdempotencyInProgress, problem.IdempotencyKeyReused, false},
		{"lock over", nil, lockOver, nil, problem.IdempotencyKeyReused, false},
		{"resource", &thing, "", problem.Replay("", id), problem.IdempotencyKeyReused, false},
		{"answer", &answer, "", nil, problem.IdempotencyKeyReused, true},
		{"expired while running", nil, expired, nil, nil, false},
		{"expired resource", &thing, expired, nil, nil, false},
		{"expired answer", &answer, expired, nil, nil, false},
	} {
		for _, other := range []bool{false, true} {
			if _, err := f.owner.Exec(t.Context(), "DELETE FROM idempotency_keys"); err != nil {
				t.Fatal(err)
			}
			claim := f.begin()
			if c.result != nil {
				if err := f.complete(claim, *c.result); err != nil {
					t.Fatal(err)
				}
			}
			if c.change != "" {
				f.move(c.change)
			}
			sent, want := body, c.same
			if other {
				sent, want = append(bytes.Clone(body), ' '), c.other
			}
			claim, replayed, err := f.store.Begin(t.Context(), scope, "k", sent)
			if !errors.Is(err, want) || want == nil && err != nil {
				t.Errorf("%s, other body %t: got %v, want %v", c.name, other, err, want)
			}
			if stored := c.replayed && !other; (replayed != nil) != stored || (claim != nil) != (want == nil && !stored) {
				t.Errorf("%s, other body %t: claim %t, answer %t", c.name, other, claim != nil, replayed != nil)
			} else if stored && (replayed.Status != 202 || string(replayed.Body) != `{"message": "ok"}`) {
				t.Errorf("replayed %d %s", replayed.Status, replayed.Body)
			}
			if refusal := (*problem.Error)(nil); c.result == &thing && c.change == "" && !other &&
				(!errors.As(err, &refusal) || refusal.Details.ResourceType != "api_key" || *refusal.Details.ResourceID != id) {
				t.Errorf("%s: %+v", c.name, refusal)
			}
		}
	}
}

func TestAKeyBelongsToItsScope(t *testing.T) {
	f := setUp(t)
	f.begin()
	for name, change := range map[string]func(*idempotency.Scope){
		"principal":    func(s *idempotency.Scope) { s.Principal = "user:2" },
		"organization": func(s *idempotency.Scope) { s.OrgID = ids.New() },
		"none":         func(s *idempotency.Scope) { s.OrgID = uuid.Nil },
		"operation":    func(s *idempotency.Scope) { s.Operation = "POST /others" },
	} {
		other := scope
		change(&other)
		if claim, _, err := f.store.Begin(t.Context(), other, "k", []byte("x")); claim == nil || err != nil {
			t.Errorf("another %s: %v", name, err)
		}
	}
	if claim, replayed, err := f.store.Begin(t.Context(), scope, "", body); claim != nil || replayed != nil || err != nil {
		t.Errorf("without a key: %v %v %v", claim, replayed, err)
	}
}

// However many come at once, one executes the request: with a new key, with one that has expired, and
// with one whose first request was too slow.
func TestOneOfManyGetsTheClaim(t *testing.T) {
	f := setUp(t)
	for _, change := range []string{"", "expires_at = now() - interval '1 second'", "locked_until = now() - interval '1 second'"} {
		if change != "" {
			f.move(change)
		}
		var wait sync.WaitGroup
		results := make(chan error, 20)
		for range cap(results) {
			wait.Go(func() {
				claim, replayed, err := f.store.Begin(t.Context(), scope, "k", body)
				if (claim != nil) == (err != nil) || replayed != nil {
					t.Errorf("claim %v, answer %v, error %v", claim, replayed, err)
				}
				results <- err
			})
		}
		wait.Wait()
		close(results)
		claimed := 0
		for err := range results {
			if err == nil {
				claimed++
			} else if !errors.Is(err, problem.IdempotencyInProgress) {
				t.Error(err)
			}
		}
		if claimed != 1 {
			t.Errorf("after %q: %d claims", change, claimed)
		}
	}
}

// The first request comes back after its lock: it must neither complete nor release what another
// request has taken over, and its own work must be undone.
func TestASlowRequestLosesItsClaim(t *testing.T) {
	f := setUp(t)
	slow := f.begin()
	f.move("locked_until = now() - interval '1 second'")
	quick := f.begin()

	err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "INSERT INTO organizations (id, name, slug) VALUES ($1, 'x', 'x')", ids.New()); err != nil {
			return err
		}
		return slow.Complete(t.Context(), tx, idempotency.Result{Status: 200, Body: "slow"})
	})
	if !errors.Is(err, problem.IdempotencyInProgress) {
		t.Errorf("the slow one: %v", err)
	}
	var effects int
	if err := f.owner.QueryRow(t.Context(), "SELECT count(*) FROM organizations").Scan(&effects); err != nil || effects != 0 {
		t.Errorf("%d effects of the slow request, %v", effects, err)
	}
	if err := slow.Release(t.Context()); err != nil || f.rows() != 1 {
		t.Errorf("the slow one released the claim of the other: %v", err)
	}
	if err := f.complete(quick, idempotency.Result{Status: 200, Body: "quick"}); err != nil {
		t.Errorf("the quick one: %v", err)
	}
}

// A repetition arrives when the lock is over, while the first request is about to commit.
func TestATakeOverWaitsForACommit(t *testing.T) {
	for _, commit := range []bool{true, false} {
		f := setUp(t)
		claim := f.begin()
		tx, err := f.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// The first request holds the row, and to the second one the lock looks over.
		f.move("locked_until = now() + interval '300 milliseconds'")
		var until time.Time
		if err := f.owner.QueryRow(t.Context(), "SELECT locked_until FROM idempotency_keys").Scan(&until); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `UPDATE idempotency_keys SET state = 'completed', locked_until = NULL, response_status = 200,
		                                   response_body = '"first"' WHERE locked_until = $1`, until); err != nil {
			t.Fatal(err)
		}
		time.Sleep(400 * time.Millisecond)
		type outcome struct {
			claim    *idempotency.Claim
			replayed *idempotency.Replayed
			err      error
		}
		done := make(chan outcome, 1)
		go func() {
			claim, replayed, err := f.store.Begin(t.Context(), scope, "k", body)
			done <- outcome{claim, replayed, err}
		}()
		select {
		case o := <-done:
			t.Fatalf("it did not wait: %+v", o)
		case <-time.After(300 * time.Millisecond):
		}
		if commit {
			err = tx.Commit(t.Context())
		} else {
			err = tx.Rollback(t.Context())
		}
		o := <-done
		if err != nil || o.err != nil || (o.replayed != nil) != commit || (o.claim != nil) == commit {
			t.Errorf("commit %t: %+v, %v", commit, o, err)
		}
		_ = claim.Release(t.Context())
	}
}

func TestReleaseFreesTheKeyOnlyWithoutAResult(t *testing.T) {
	f := setUp(t)
	claim := f.begin()
	if err := claim.Release(t.Context()); err != nil || f.rows() != 0 {
		t.Errorf("%d rows, %v", f.rows(), err)
	}
	claim = f.begin()
	undo := errors.New("undo")
	if err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		return errors.Join(claim.Complete(t.Context(), tx, idempotency.Result{Status: 200, Body: 1}), undo)
	}); !errors.Is(err, undo) {
		t.Fatal(err)
	}
	if err := claim.Release(t.Context()); err != nil || f.rows() != 0 {
		t.Errorf("after a rollback: %d rows, %v", f.rows(), err)
	}
	claim = f.begin()
	if err := f.complete(claim, idempotency.Result{Status: 200, Body: 1}); err != nil {
		t.Fatal(err)
	}
	if err := claim.Release(t.Context()); err != nil || f.rows() != 1 {
		t.Errorf("after the commit: %d rows, %v", f.rows(), err)
	}
	if err := f.complete(claim, idempotency.Result{Status: 200, Body: 2}); err == nil {
		t.Error("a claim was completed twice")
	}
}

func TestAResultIsAResourceOrABody(t *testing.T) {
	f := setUp(t)
	claim := f.begin()
	for name, r := range map[string]idempotency.Result{
		"both":           {Status: 201, ResourceType: "api_key", ResourceID: ids.New(), Body: "dev-only-secret"},
		"neither":        {Status: 201},
		"no id":          {Status: 201, ResourceType: "api_key"},
		"id and a body":  {Status: 201, ResourceID: ids.New(), Body: "dev-only-secret"},
		"no JSON":        {Status: 201, Body: func() {}},
		"type and body":  {Status: 201, ResourceType: "api_key", Body: "dev-only-secret"},
		"without a type": {Status: 201, ResourceID: ids.New()},
	} {
		if err := f.complete(claim, r); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	if err := (*idempotency.Claim)(nil).Complete(t.Context(), nil, idempotency.Result{}); err != nil {
		t.Errorf("a request without a key: %v", err)
	}
	if err := (*idempotency.Claim)(nil).Release(t.Context()); err != nil {
		t.Errorf("a request without a key: %v", err)
	}
}

// A body can hold a password. The row has a keyed hash, which nobody can guess offline.
func TestTheBodyIsNotStored(t *testing.T) {
	f := setUp(t)
	f.begin()
	var hash []byte
	var row string
	if err := f.owner.QueryRow(t.Context(), "SELECT request_hash, k::text FROM idempotency_keys k").Scan(&hash, &row); err != nil {
		t.Fatal(err)
	}
	plain := sha256.Sum256(body)
	if len(hash) != sha256.Size || bytes.Equal(hash, plain[:]) || strings.Contains(row, "dev-only-body-password") {
		t.Errorf("the row tells the body: %s", row)
	}
}

func TestDeleteExpired(t *testing.T) {
	f := setUp(t)
	for _, key := range []string{"a", "b", "c", "d"} {
		if _, _, err := f.store.Begin(t.Context(), scope, key, body); err != nil {
			t.Fatal(err)
		}
	}
	staff := idempotency.Scope{Principal: "staff:1", Operation: "POST /things"}
	for _, key := range []string{"e", "f"} {
		if _, _, err := f.staff.Begin(t.Context(), staff, key, body); err != nil {
			t.Fatal(err)
		}
	}
	f.move("expires_at = now() - interval '1 second' WHERE key NOT IN ('d', 'f')")
	if _, err := f.owner.Exec(t.Context(), `INSERT INTO idempotency_keys (scope, key, request_hash, state, locked_until, expires_at)
		SELECT 'user:2', n, '', 'in_progress', now(), now() - interval '1 day' FROM generate_series(1, 1000) n`); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{1000, 4, 0} { // the batch of the function
		if n, err := idempotency.DeleteExpired(t.Context(), f.jobs, 1); n != want || err != nil {
			t.Errorf("deleted %d, %v, want %d", n, err, want)
		}
	}
	if n := f.rows(); n != 2 {
		t.Errorf("%d rows are left", n)
	}
}

// The keys of customers and of staff are in one table, and neither API can see, end or make one of the
// other: a stored answer is sent again as it stands.
func TestEachAPIHasItsOwnKeys(t *testing.T) {
	f := setUp(t)
	staff := idempotency.Scope{Principal: "staff:1", Operation: "POST /things"}
	if _, _, err := f.staff.Begin(t.Context(), staff, "k", body); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.Begin(t.Context(), scope, "k", body); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"customers with a key of staff": func() error { _, _, err := f.store.Begin(t.Context(), staff, "new", body); return err }(),
		"staff with a key of customers": func() error { _, _, err := f.staff.Begin(t.Context(), scope, "new", body); return err }(),
	} {
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, sql := range []string{"DELETE FROM idempotency_keys WHERE scope LIKE 'staff:%'", "UPDATE idempotency_keys SET locked_until = now() WHERE scope LIKE 'staff:%'"} {
		if tag, err := f.pool.Exec(t.Context(), sql); err != nil || tag.RowsAffected() != 0 {
			t.Errorf("%s: %v, %v", sql, tag, err)
		}
	}
	var seen string
	if err := f.pool.QueryRow(t.Context(), "SELECT string_agg(scope, ' ') FROM idempotency_keys").Scan(&seen); err != nil || !strings.HasPrefix(seen, "user:1:") || strings.Contains(seen, "staff") {
		t.Errorf("customers see the keys of %q, %v", seen, err)
	}
	if n := f.rows(); n != 2 {
		t.Errorf("%d rows, want 2", n)
	}
}

func TestRun(t *testing.T) {
	f := setUp(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	executed := 0
	run := func(ctx context.Context, key string, result error) (*httptest.ResponseRecorder, error) {
		w := httptest.NewRecorder()
		return w, idempotency.Run(ctx, f.store, log, w, scope, key, body, func(claim *idempotency.Claim) error {
			executed++
			if (claim == nil) != (key == "") {
				t.Errorf("key %q: claim %v", key, claim)
			}
			if result != nil {
				return result
			}
			w.WriteHeader(http.StatusAccepted)
			return f.complete(claim, idempotency.Result{Status: http.StatusAccepted, Body: map[string]string{"message": "ok"}})
		})
	}
	// A refused request can be corrected, also when the caller did not wait for the refusal.
	gone, cancel := context.WithCancel(t.Context())
	w := httptest.NewRecorder()
	if err := idempotency.Run(gone, f.store, log, w, scope, "k", body, func(*idempotency.Claim) error { cancel(); return problem.Conflict }); !errors.Is(err, problem.Conflict) || f.rows() != 0 {
		t.Errorf("the caller has gone: %v, %d rows", err, f.rows())
	}
	if _, err := run(t.Context(), "k", problem.Conflict); !errors.Is(err, problem.Conflict) || f.rows() != 0 {
		t.Errorf("a refusal: %v, %d rows", err, f.rows())
	}
	func() {
		defer func() { _ = recover() }()
		_ = idempotency.Run(t.Context(), f.store, log, w, scope, "k", body, func(*idempotency.Claim) error { panic("x") })
	}()
	if f.rows() != 0 {
		t.Error("a panic keeps the key")
	}
	if _, err := run(t.Context(), "k", nil); err != nil {
		t.Fatal(err)
	}
	before := executed
	if w, err := run(t.Context(), "k", nil); err != nil || w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"ok"`) || executed != before {
		t.Errorf("a repetition: %d %s, %v, executed %d times more", w.Code, w.Body, err, executed-before)
	}
	if _, err := run(t.Context(), "", problem.Conflict); !errors.Is(err, problem.Conflict) || executed != before+1 {
		t.Errorf("without a key: %v", err)
	}
}
