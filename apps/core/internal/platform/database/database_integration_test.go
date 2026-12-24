//go:build integration

package database_test

import (
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
)

// The APIs show times in UTC, wherever Core runs (docs/API_SPECIFICATION.md, section 2).
func TestTimesAreReadInUTC(t *testing.T) {
	url := dbtest.New(t)
	pool, err := database.OpenPool(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	conn, err := database.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()

	const query = "SELECT '2026-01-02T03:04:05+06:00'::timestamptz, '2026-01-02T03:04:05+06:00'::timestamptz"
	for name, row := range map[string]interface{ Scan(...any) error }{"pool": pool.QueryRow(t.Context(), query), "connection": conn.QueryRow(t.Context(), query)} {
		var at time.Time
		var optional *time.Time
		if err := row.Scan(&at, &optional); err != nil {
			t.Fatal(err)
		}
		// Without the codec it is time.Local, also where that zone happens to be UTC.
		if at.Location() != time.UTC || optional.Location() != time.UTC || at.Format(time.RFC3339) != "2026-01-01T21:04:05Z" {
			t.Errorf("%s: %v in %p, %v in %p", name, at, at.Location(), *optional, optional.Location())
		}
	}
}
