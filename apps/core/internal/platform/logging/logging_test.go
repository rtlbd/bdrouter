package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// record logs once and returns the decoded line together with its raw text.
func record(t *testing.T, msg string, args ...any) (map[string]any, string) {
	t.Helper()
	var out bytes.Buffer
	New(&out, slog.LevelInfo).Info(msg, args...)
	if n := strings.Count(out.String(), "\n"); n != 1 {
		t.Fatalf("%d lines written, want 1: %s", n, out.String())
	}
	var line map[string]any
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	return line, out.String()
}

func TestKeepsIdentifiersAndCounts(t *testing.T) {
	id := ids.New()
	line, _ := record(t, "request", "request_id", id, "status", 200, "input_tokens", 1000,
		"key_prefix", "abcdefghijkl", "duration", time.Second, "error", errors.New("refused"))
	want := map[string]any{"level": "INFO", "msg": "request", "request_id": id.String(), "status": 200.0,
		"input_tokens": 1000.0, "key_prefix": "abcdefghijkl", "error": "refused"}
	for name, value := range want {
		if line[name] != value {
			t.Errorf("%s = %v, want %v", name, line[name], value)
		}
	}
}

func TestNeverWritesSecretsOrContent(t *testing.T) {
	marker := strings.Repeat("m", 24)
	cases := map[string][]any{
		"sensitive name":      {"Authorization", marker},
		"compound name":       {"session_token", marker},
		"request body":        {"body", marker},
		"raw bytes":           {"payload", []byte(marker)},
		"header map":          {"meta", http.Header{"X": {marker}}},
		"struct":              {"config", struct{ Value string }{marker}},
		"inside a group":      {slog.Group("req", "password", marker, "value", []string{marker})},
		"named group":         {slog.Group("headers", "accept", marker)},
		"nested named group":  {slog.Group("body", slog.Group("user", "text", marker))},
		"API key header":      {"x-api-key", marker},
		"Google key header":   {"X-Goog-Api-Key", marker},
		"key of a provider":   {"upstream_api_key", marker},
		"proxy credential":    {"Proxy-Authorization", marker},
		"session cookie":      {"Set-Cookie", marker},
		"compound header":     {"X-Session-Token", marker},
		"header map name":     {slog.Group("request_headers", "accept", marker)},
		"singular group":      {slog.Group("header", "accept", marker)},
		"plural name":         {"credentials", marker},
		"plural group":        {slog.Group("request_bodies", "first", marker)},
		"camel case":          {"clientSecret", marker},
		"dotted name":         {"http.request.body", marker},
		"name with a space":   {"request body", marker},
		"private key":         {"private_key", marker},
		"compound content":    {"message_content", marker},
		"log valuer":          {"headers", groupValuer(marker)},
		"bearer in an error":  {"error", fmt.Errorf("header was %q", "Bearer "+marker)},
		"customer key":        {"error", errors.New("bad key bdr_live_abcdefghijkl_" + marker)},
		"gateway key":         {"error", errors.New("bad key sk-" + marker)},
		"URL credentials":     {"error", errors.New("cannot reach postgres://app:" + marker + "@db/bdrouter")},
		"URL that is invalid": {"error", errors.New(`parse "postgres://app:pa/` + marker + `@db/x": invalid port ":pa" after host`)},
		"URL with two @":      {"error", errors.New("cannot reach postgres://app:p@" + marker + "@db/bdrouter")},
		"connection settings": {"error", errors.New("host=db password=" + marker + " user=app")},
		"quoted setting":      {"error", errors.New("host=db password = 'two " + marker + "' user=app")},
		"compound setting":    {"error", errors.New("client_secret=" + marker)},
		"JSON text":           {"error", errors.New(`{"api_key": "two ` + marker + `"}`)},
		"escaped JSON text":   {"error", errors.New(`"{\"password\":\"` + marker + `\"}"`)},
		"header text":         {"error", errors.New("X-Api-Key: " + marker)},
		"unknown scheme":      {"error", errors.New("Authorization: " + marker)},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			if _, raw := record(t, "event", args...); strings.Contains(raw, marker) {
				t.Errorf("leaked: %s", raw)
			}
		})
	}
	t.Run("message", func(t *testing.T) {
		if _, raw := record(t, "failed with Bearer "+marker); strings.Contains(raw, marker) {
			t.Errorf("leaked: %s", raw)
		}
	})
}

// groupValuer is a value that becomes a group when it is logged.
type groupValuer string

func (v groupValuer) LogValue() slog.Value { return slog.GroupValue(slog.String("accept", string(v))) }

func TestKeepsTheRestOfAnErrorText(t *testing.T) {
	line, _ := record(t, "event", "error", errors.New("cannot reach postgres://app:pw@db/bdrouter: password authentication failed"),
		"max_output_tokens", 5, "idempotency_key", "abc", "content_length", 7)
	for name, want := range map[string]any{
		"error":             "cannot reach postgres://[REDACTED]@db/bdrouter: password authentication failed",
		"max_output_tokens": 5.0, "idempotency_key": "abc", "content_length": 7.0,
	} {
		if line[name] != want {
			t.Errorf("%s = %v, want %v", name, line[name], want)
		}
	}
}

func TestLoggerGroupsWithSensitiveNamesAreRedacted(t *testing.T) {
	const marker = "content-of-a-customer"
	var out bytes.Buffer
	log := New(&out, slog.LevelInfo)
	log.WithGroup("body").Info("open group", "text", marker)
	log.WithGroup("body").With("text", marker).Info("attribute of the logger")
	log.WithGroup("messages").WithGroup("first").Info("outer group", "text", marker)
	if strings.Contains(out.String(), marker) {
		t.Errorf("leaked: %s", out.String())
	}
	if n := strings.Count(out.String(), redacted); n != 3 {
		t.Errorf("%d redactions, want 3: %s", n, out.String())
	}

	out.Reset()
	log.WithGroup("request").Info("harmless group", "status", 200)
	if !strings.Contains(out.String(), `"status":200`) {
		t.Errorf("a harmless value was removed: %s", out.String())
	}
}

func TestCustomerTextCannotForgeOrFloodLines(t *testing.T) {
	line, _ := record(t, "event", "model", "x\n{\"level\":\"ERROR\"}"+strings.Repeat("é", 2000))
	if got := line["model"].(string); len(got) > maxStringLen+20 {
		t.Errorf("value of %d bytes was not truncated", len(got))
	}
}

func TestLevel(t *testing.T) {
	var out bytes.Buffer
	New(&out, slog.LevelWarn).Info("hidden")
	if out.Len() != 0 {
		t.Errorf("info was written at level warn: %s", out.String())
	}
}
