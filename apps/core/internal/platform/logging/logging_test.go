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
		"bearer in an error":  {"error", fmt.Errorf("header was %q", "Bearer "+marker)},
		"customer key":        {"error", errors.New("bad key bdr_live_abcdefghijkl_" + marker)},
		"gateway key":         {"error", errors.New("bad key sk-" + marker)},
		"URL credentials":     {"error", errors.New("cannot reach postgres://app:" + marker + "@db/bdrouter")},
		"connection settings": {"error", errors.New("host=db password=" + marker + " user=app")},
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
