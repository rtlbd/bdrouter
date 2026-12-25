package config

import "log/slog"

const redacted = "[REDACTED]"

// Secret holds a credential. Printing, logging or marshalling it yields a
// placeholder; only Reveal returns the value.
//
// The value is held by a function, not by a field: fmt cannot call the methods of a
// Secret in an unexported field and prints the fields it finds by reflection. Of a
// function it can print the address only. For the same reason two secrets cannot be
// compared with ==.
type Secret struct{ reveal func() string }

// NewSecret wraps a credential.
func NewSecret(value string) Secret {
	return Secret{reveal: func() string { return value }}
}

// Reveal returns the credential itself. The zero Secret is empty.
func (s Secret) Reveal() string {
	if s.reveal == nil {
		return ""
	}
	return s.reveal()
}

func (Secret) String() string               { return redacted }
func (Secret) GoString() string             { return redacted }
func (Secret) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
