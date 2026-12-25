// Package database opens connections to the PostgreSQL database "bdrouter".
package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const connectTimeout = 5 * time.Second

// maxPoolConns bounds a pool, whose size follows the number of CPUs by default: each role has a limit
// of connections (deploy/compose/postgres/init.sql). A working default; pool_max_conns in the address
// replaces it.
const maxPoolConns = 8

// errInvalidURL replaces the parser's own error, which quotes the connection string.
var errInvalidURL = errors.New("the database URL is not valid")

// OpenPool returns a connection pool. It does not wait for the server: a process
// starts while PostgreSQL is down and reports itself as not ready. No connection has another
// role than that of db: with a wrong credential every use of the pool fails, readiness included.
func OpenPool(ctx context.Context, db config.Database) (*pgxpool.Pool, error) {
	c, err := pgxpool.ParseConfig(db.Reveal())
	if err != nil {
		return nil, errInvalidURL
	}
	if !strings.Contains(db.Reveal(), "pool_max_conns") {
		c.MaxConns = min(c.MaxConns, maxPoolConns)
	}
	prepare(c.ConnConfig)
	c.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		inUTC(conn)
		return checkRole(ctx, conn, db.Role)
	}
	return pgxpool.NewWithConfig(ctx, c)
}

// Connect opens a single connection and fails when the server cannot be reached, or when the
// credential has another role than that of db.
func Connect(ctx context.Context, db config.Database) (*pgx.Conn, error) {
	c, err := pgx.ParseConfig(db.Reveal())
	if err != nil {
		return nil, errInvalidURL
	}
	prepare(c)
	conn, err := pgx.ConnectConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	inUTC(conn)
	if err := checkRole(ctx, conn, db.Role); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	return conn, nil
}

// checkRole asks the server, because an address can name a role in more than one way.
func checkRole(ctx context.Context, conn *pgx.Conn, want string) error {
	// Below pgx, whose tracer counts the statements of a request and not this one.
	results, err := conn.PgConn().Exec(ctx, "SELECT current_user").ReadAll()
	if err != nil {
		return fmt.Errorf("ask for the role of the database credential: %w", err)
	}
	if got := string(results[0].Rows[0][0]); got != want {
		return fmt.Errorf("the database credential has the role %q, but this process works with the role %q only", got, want)
	}
	return nil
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
