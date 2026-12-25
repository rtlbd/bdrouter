// Package database opens connections to the PostgreSQL database "bdrouter".
package database

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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
	c.AfterConnect = func(_ context.Context, conn *pgx.Conn) error { inUTC(conn); return nil }
	return pgxpool.NewWithConfig(ctx, c)
}

// Connect opens a single connection and fails when the server cannot be reached.
func Connect(ctx context.Context, url config.Secret) (*pgx.Conn, error) {
	c, err := pgx.ParseConfig(url.Reveal())
	if err != nil {
		return nil, errInvalidURL
	}
	prepare(c)
	conn, err := pgx.ConnectConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	inUTC(conn)
	return conn, nil
}

// inUTC makes every time that is read one of UTC, as the APIs show it. Without it a time has the
// zone of the machine that Core runs on.
func inUTC(conn *pgx.Conn) {
	conn.TypeMap().RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC}})
}

func prepare(c *pgx.ConnConfig) {
	c.RuntimeParams["application_name"] = "bdrouter"
	if c.ConnectTimeout == 0 {
		c.ConnectTimeout = connectTimeout
	}
}
