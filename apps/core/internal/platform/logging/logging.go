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

// sensitiveNames are attribute names whose value is never written.
var sensitiveNames = map[string]bool{
	"authorization": true, "cookie": true, "set-cookie": true, "headers": true,
	"password": true, "secret": true, "token": true, "pepper": true, "api_key": true, "credential": true,
	"database_url": true, "dsn": true,
	"body": true, "content": true, "messages": true, "prompt": true, "completion": true, "input": true, "output": true,
}

// sensitiveSuffixes catch compound names such as "session_token".
var sensitiveSuffixes = []string{"_password", "_secret", "_token", "_pepper", "_credential", "_hash", "_body"}

func isSensitive(name string) bool {
	name = strings.ToLower(name)
	if sensitiveNames[name] {
		return true
	}
	for _, suffix := range sensitiveSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func replaceAttr(_ []string, a slog.Attr) slog.Attr {
	if isSensitive(a.Key) {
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
	{regexp.MustCompile(`://[^/\s@]*@`), "://" + redacted + "@"}, // credentials in a URL
	{regexp.MustCompile(`(?i)\b(password|secret|token)=[^\s&"']+`), "$1=" + redacted},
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
