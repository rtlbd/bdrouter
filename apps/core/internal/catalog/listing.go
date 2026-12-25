package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ListedModel is a model that customers can use now.
type ListedModel struct {
	ID, ProviderModelID        uuid.UUID
	Slug, DisplayName          string
	Description, Family        *string
	ProviderSlug, ProviderName string
	ContextWindow              *int64
	MaxOutputTokens            int64
	DefaultOutputCap           int64
	Capabilities               Capabilities
	CreatedAt                  time.Time
}

// COLLATE "C" gives one order whatever the locale of the database is.
const listed = `
SELECT m.id, pm.id, m.slug, m.display_name, m.description, m.family, p.slug, p.display_name, pm.context_window,
       pm.max_output_tokens, pm.default_output_cap, pm.capabilities::text, m.created_at` + servable + `
   AND m.status = 'active' ORDER BY m.slug COLLATE "C"`

// Listed reads the active models that ChatRoute serves, ordered by slug. A model whose capabilities
// cannot be read is left out, because ChatRoute refuses it too, and does not take the others with it.
func Listed(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) ([]ListedModel, error) {
	rows, err := pool.Query(ctx, listed)
	if err != nil {
		return nil, fmt.Errorf("list the models: %w", err)
	}
	models := []ListedModel{}
	var m ListedModel
	var can string
	_, err = pgx.ForEachRow(rows, []any{
		&m.ID, &m.ProviderModelID, &m.Slug, &m.DisplayName, &m.Description, &m.Family, &m.ProviderSlug, &m.ProviderName,
		&m.ContextWindow, &m.MaxOutputTokens, &m.DefaultOutputCap, &can, &m.CreatedAt,
	}, func() error {
		m.Capabilities = Capabilities{} // the lists in it must not be shared with the row before
		if err := json.Unmarshal([]byte(can), &m.Capabilities); err != nil {
			log.Error("a model is not listed: its capabilities cannot be read", "model", m.Slug, "error", err.Error())
			return nil
		}
		models = append(models, m)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the models: %w", err)
	}
	return models, nil
}

// Listing keeps the list of the models for a short time.
type Listing struct{ models *Snapshot[[]ListedModel] }

// NewListing returns a listing that has read nothing yet.
func NewListing(pool *pgxpool.Pool, log *slog.Logger) *Listing {
	return &Listing{NewSnapshot("models", log, func(ctx context.Context) ([]ListedModel, error) { return Listed(ctx, pool, log) })}
}

// Models returns what Listed returned a short time ago. The callers share the slice: do not change it.
func (l *Listing) Models(ctx context.Context) ([]ListedModel, error) { return l.models.Get(ctx) }

// How a Snapshot ages: working defaults.
const (
	snapshotAge     = 10 * time.Second // how long a value is used without a new read
	snapshotGrace   = time.Minute      // how much longer when it cannot be read again
	snapshotPause   = time.Second      // after a failed read, before the next one
	snapshotTimeout = 2 * time.Second  // of a read
)

// Snapshot answers many callers from memory. One read runs at a time, and whoever needs its result waits
// for it, so a flood of requests for a public list is no flood of queries.
type Snapshot[T any] struct {
	what string // for the log
	log  *slog.Logger
	read func(context.Context) (T, error)

	mu       sync.Mutex
	value    T
	readAt   time.Time     // when the read of the value began
	failure  error         // of the last read, or nil
	failedAt time.Time     // when it ended
	running  chan struct{} // closed when the read ends; nil when none runs
}

// NewSnapshot returns a snapshot that has read nothing yet.
func NewSnapshot[T any](what string, log *slog.Logger, read func(context.Context) (T, error)) *Snapshot[T] {
	return &Snapshot[T]{what: what, log: log, read: read}
}

// Get returns the value, which the callers share. An error means that it is not known, or too old.
func (s *Snapshot[T]) Get(ctx context.Context) (T, error) {
	var none T
	s.mu.Lock()
	if s.younger(snapshotAge) {
		defer s.mu.Unlock()
		return s.value, nil
	}
	running := s.running
	if running == nil && (s.failure == nil || time.Since(s.failedAt) >= snapshotPause) {
		s.running = make(chan struct{})
		s.mu.Unlock()
		s.fill(context.WithoutCancel(ctx)) // for the other callers too
	} else {
		s.mu.Unlock()
	}
	if running != nil {
		select {
		case <-running:
		case <-ctx.Done():
			return none, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.younger(snapshotAge + snapshotGrace) {
		return s.value, nil
	}
	return none, fmt.Errorf("the %s are not known: %w", s.what, s.failure)
}

func (s *Snapshot[T]) younger(age time.Duration) bool {
	return !s.readAt.IsZero() && time.Since(s.readAt) < age
}

// errBroken is the failure of a read that did not return.
var errBroken = errors.New("the read broke off")

func (s *Snapshot[T]) fill(ctx context.Context) {
	began, value, err := time.Now(), *new(T), errBroken
	defer func() { // also after a panic, or everybody would wait for good
		s.mu.Lock()
		defer s.mu.Unlock()
		close(s.running)
		s.running, s.failure = nil, err
		if err == nil {
			s.value, s.readAt = value, began
			return
		}
		s.failedAt = time.Now()
		s.log.Error("a list cannot be read again", "list", s.what, "error", err.Error()) // nobody else says so while the old one serves
	}()
	ctx, cancel := context.WithTimeout(ctx, snapshotTimeout)
	defer cancel()
	value, err = s.read(ctx)
}
