package catalog

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/unbuilt"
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

// Listing keeps the list of the models for a short time.
type Listing struct {
	pool *pgxpool.Pool
	log  *slog.Logger
}

// NewListing returns a listing that has read nothing yet.
func NewListing(pool *pgxpool.Pool, log *slog.Logger) *Listing { return &Listing{pool: pool, log: log} }

// Models returns the active models that ChatRoute serves, ordered by slug.
func (l *Listing) Models(context.Context) ([]ListedModel, error) { return nil, unbuilt.Err }
