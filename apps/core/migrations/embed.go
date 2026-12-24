// Package migrations embeds the forward-only SQL migrations of the database "bdrouter".
//
// File names have the form 0001_short_name.sql, numbered without gaps. A file that
// has been released is never edited; a mistake is corrected by a new migration.
package migrations

import "embed"

// FS holds the *.sql files of this directory.
//
//go:embed *.sql
var FS embed.FS
