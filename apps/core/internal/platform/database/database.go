// Package database opens connections to the PostgreSQL database "bdrouter".
package database

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const connectTimeout = 5 * time.Second

// errInvalidURL replaces the parser's own error, which quotes the connection string.
var errInvalidURL = errors.New("the database URL is not valid")

// OpenPool returns a connection pool. It does not wait for the server: a process
// starts while PostgreSQL is down and reports itself as not ready.
func OpenPool(ctx context.Context, url config.Secret) (*pgxpool.Pool, error) {
	c, err := pgxpool.ParseConfig(url.Reveal())
	if err != nil {
		return nil, errInvalidURL
	}
	prepare(c.ConnConfig)
	return pgxpool.NewWithConfig(ctx, c)
}

// Connect opens a single connection and fails when the server cannot be reached.
func Connect(ctx context.Context, url config.Secret) (*pgx.Conn, error) {
	c, err := pgx.ParseConfig(url.Reveal())
	if err != nil {
		return nil, errInvalidURL
	}
	prepare(c)
	return pgx.ConnectConfig(ctx, c)
}

func prepare(c *pgx.ConnConfig) {
	c.RuntimeParams["application_name"] = "bdrouter"
	if c.ConnectTimeout == 0 {
		c.ConnectTimeout = connectTimeout
	}
}
