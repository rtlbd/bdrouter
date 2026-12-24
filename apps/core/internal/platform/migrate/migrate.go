// Package migrate applies forward-only SQL migrations.
//
// Each migration runs once, in its own transaction, together with the record that it
// ran. A session advisory lock keeps two runs from overlapping. The checksum of every
// applied file is kept, so that an edited migration is refused instead of ignored.
package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// lockID identifies the advisory lock of the migration runner. The value is arbitrary but fixed.
const lockID int64 = 0x6264726f75746572

// The history lives in a schema of its own, on which no other role holds USAGE.
// Default privileges that give the application role access to new tables therefore
// do not let it rewrite the history.
const createHistory = `
CREATE SCHEMA IF NOT EXISTS migration;
CREATE TABLE IF NOT EXISTS migration.history (
	version    integer     PRIMARY KEY,
	name       text        NOT NULL,
	checksum   text        NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now()
);`

var fileName = regexp.MustCompile(`^(\d{4})_([a-z0-9]+(?:_[a-z0-9]+)*)\.sql$`)

// Migration is one SQL file.
type Migration struct {
	Version  int
	Name     string
	Checksum string
	SQL      string
}

// Load reads the *.sql files at the root of fsys. Versions must run from 1 without gaps.
func Load(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".") // sorted by name
	if err != nil {
		return nil, err
	}
	var migrations []Migration
	for _, entry := range entries {
		if entry.IsDir() || path.Ext(entry.Name()) != ".sql" {
			continue
		}
		match := fileName.FindStringSubmatch(entry.Name())
		if match == nil {
			return nil, fmt.Errorf("migration %s: the name must have the form 0001_short_name.sql", entry.Name())
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, err
		}
		if want := len(migrations) + 1; version != want {
			return nil, fmt.Errorf("migration %s: expected version %04d here", entry.Name(), want)
		}
		sql, err := fs.ReadFile(fsys, entry.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(sql)
		migrations = append(migrations, Migration{
			Version: version, Name: match[2], Checksum: hex.EncodeToString(sum[:]), SQL: string(sql),
		})
	}
	return migrations, nil
}

// Run applies the migrations that the database does not have yet and returns their
// number. The connection must belong to the role that owns the schema.
func Run(ctx context.Context, conn *pgx.Conn, migrations []Migration, log *slog.Logger) (int, error) {
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockID); err != nil {
		return 0, fmt.Errorf("take the migration lock: %w", err)
	}
	// A failed unlock means a broken connection, whose session locks the server releases itself.
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", lockID) }()

	if _, err := conn.Exec(ctx, createHistory); err != nil {
		return 0, fmt.Errorf("create the migration history: %w", err)
	}
	done, err := verifyHistory(ctx, conn, migrations)
	if err != nil {
		return 0, err
	}
	pending := migrations[done:]
	for i, m := range pending {
		if err := apply(ctx, conn, m); err != nil {
			return i, fmt.Errorf("migration %04d_%s: %w", m.Version, m.Name, err)
		}
		log.InfoContext(ctx, "migration applied", "version", m.Version, "name", m.Name)
	}
	return len(pending), nil
}

// verifyHistory checks that the applied migrations are exactly the first ones of the
// list, unchanged, and returns how many there are.
func verifyHistory(ctx context.Context, conn *pgx.Conn, migrations []Migration) (int, error) {
	rows, err := conn.Query(ctx, "SELECT version, name, checksum FROM migration.history ORDER BY version")
	if err != nil {
		return 0, fmt.Errorf("read the migration history: %w", err)
	}
	applied, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (m Migration, err error) {
		err = row.Scan(&m.Version, &m.Name, &m.Checksum)
		return m, err
	})
	if err != nil {
		return 0, fmt.Errorf("read the migration history: %w", err)
	}
	for i, a := range applied {
		if i >= len(migrations) {
			return 0, fmt.Errorf("the database has migration %04d_%s, which this binary does not know", a.Version, a.Name)
		}
		if m := migrations[i]; a.Version != m.Version || a.Checksum != m.Checksum {
			return 0, fmt.Errorf("migration %04d_%s changed after it was applied", m.Version, m.Name)
		}
	}
	return len(applied), nil
}

func apply(ctx context.Context, conn *pgx.Conn, m Migration) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// The simple protocol accepts a file with several statements.
		if _, err := tx.Exec(ctx, m.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
			return err
		}
		if conn.PgConn().TxStatus() != 'T' {
			return fmt.Errorf("the file must not end the transaction it runs in")
		}
		_, err := tx.Exec(ctx, "INSERT INTO migration.history (version, name, checksum) VALUES ($1, $2, $3)",
			m.Version, m.Name, m.Checksum)
		return err
	})
}
