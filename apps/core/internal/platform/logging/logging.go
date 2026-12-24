// Package logging builds the structured logger of every Core process.
//
// Logs carry identifiers, counts, durations and status codes, never request or
// response content and never a credential. The handler enforces what it can: it
// drops values stored under sensitive names, scrubs credential shapes from text,
// limits the length of strings, and refuses to print arbitrary Go values.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
)

const (
	redacted     = "[REDACTED]"
	maxStringLen = 1024
)

// New returns a logger that writes one JSON object per line.
func New(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: replaceAttr}))
}

// sensitiveNames are the names of attributes and groups whose value is never written,
// alone or as the last words of a longer name: "token" covers "session_token", "X-Session-Token",
// "sessionToken" and "session.token". Plurals are listed when no count uses them, as
// "input_tokens" does.
var sensitiveNames = []string{
	"authorization", "cookie", "cookies", "header", "headers",
	"password", "passwords", "passwd", "secret", "secrets", "token", "pepper", "credential", "credentials", "hash",
	"api_key", "apikey", "api_keys", "private_key", "secret_key", "access_key", "encryption_key", "signing_key",
	"database_url", "dsn",
	"body", "bodies", "content", "messages", "prompt", "completion", "input", "output", "input_text", "output_text",
}

var (
	wordStart = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	separator = regexp.MustCompile(`[^a-z0-9]+`)
)

func isSensitive(name string) bool {
	name = wordStart.ReplaceAllString(name, "${1}_${2}")
	name = "_" + separator.ReplaceAllString(strings.ToLower(name), "_")
	return slices.ContainsFunc(sensitiveNames, func(sensitive string) bool {
		return strings.HasSuffix(name, "_"+sensitive)
	})
}

// replaceAttr is called for the members of a group, never for the group itself, so the
// names of the open groups decide as well.
func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if isSensitive(a.Key) || slices.ContainsFunc(groups, isSensitive) {
		return slog.String(a.Key, redacted)
	}
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, scrub(a.Value.String()))
	case slog.KindAny:
		switch v := a.Value.Any().(type) {
		case nil, slog.Level:
			return a
		case error:
			return slog.String(a.Key, scrub(v.Error()))
		case fmt.Stringer: // ids
			return slog.String(a.Key, scrub(v.String()))
		default:
			// A struct, map or byte slice may hold content; only its type is safe to print.
			return slog.String(a.Key, fmt.Sprintf("[omitted %T]", v))
		}
	default:
		return a
	}
}

// Credential shapes that may hide inside free text such as an error message.
var credentialShapes = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s"',;]+`), "$1 " + redacted},
	{regexp.MustCompile(`\b(bdr_[a-z]+_[A-Za-z0-9]+)_[A-Za-z0-9]+`), "${1}_" + redacted}, // the prefix is public
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{6,}`), redacted},
	// Credentials in a URL. The error about an invalid URL quotes it, with any "/" or "@" of its password.
	{regexp.MustCompile("://[^\\s\"'`<>]*@"), "://" + redacted + "@"},
	// A setting, header or JSON member: name=value, name: value, "name": "value".
	{regexp.MustCompile(`(?i)\b([\w-]*(?:password|passwd|secret|token|api[_-]?key|authorization))[\\"']*\s*[=:]\s*(?:'[^']*'?|\\?"[^"]*"?|[^\s&"',;]+)`),
		"$1=" + redacted},
}

func scrub(s string) string {
	for _, shape := range credentialShapes {
		s = shape.pattern.ReplaceAllString(s, shape.replacement)
	}
	if len(s) > maxStringLen {
		s = strings.ToValidUTF8(s[:maxStringLen], "") + "[truncated]"
	}
	return s
}
