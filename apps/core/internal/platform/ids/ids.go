// Package ids generates the identifiers Core assigns.
package ids

import "github.com/google/uuid"

// New returns a UUID version 7. Version 7 values sort by creation time.
func New() uuid.UUID {
	// NewV7 fails only when the system random source fails, and then no id can be trusted.
	return uuid.Must(uuid.NewV7())
}
