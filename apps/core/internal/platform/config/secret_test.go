package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

type exportedFields struct {
	Secret Secret
	Ptr    *Secret
	Any    any
	List   []Secret
	ByName map[string]Secret
}

// fmt cannot call the methods of a value in an unexported field. It prints what it finds there.
type unexportedFields struct {
	secret Secret
	ptr    *Secret
	any    any
	list   []Secret
	byName map[string]Secret
	nested exportedFields
}

func TestSecretNeverPrints(t *testing.T) {
	const marker = "s3cr3t-marker"
	s := NewSecret(marker)
	exported := exportedFields{s, &s, s, []Secret{s}, map[string]Secret{"k": s}}
	unexported := unexportedFields{s, &s, s, []Secret{s}, map[string]Secret{"k": s}, exported}
	values := map[string]any{
		"secret":                s,
		"pointer":               &s,
		"settings":              Serve{Edge: Edge{APIKeyPeppers: Keys{Current: s}, Gateway: Gateway{ManagedDefaultKey: s}}, API: API{Sessions: Sessions{Key: s}}},
		"exported fields":       exported,
		"pointer to exported":   &exported,
		"unexported fields":     unexported,
		"pointer to unexported": &unexported,
	}
	for name, value := range values {
		t.Run(name, func(t *testing.T) {
			outputs := map[string]string{"Sprint": fmt.Sprint(value)}
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%t"} {
				outputs[verb] = fmt.Sprintf(verb, value)
				outputs["error "+verb] = errors.Join(fmt.Errorf("failed: "+verb, value)).Error()
			}
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			outputs["json"] = string(encoded)

			var logged strings.Builder
			for _, log := range []*slog.Logger{
				slog.New(slog.NewJSONHandler(&logged, nil)),
				slog.New(slog.NewTextHandler(&logged, nil)),
			} {
				log.Info("event", "value", value, "error", fmt.Errorf("failed: %+v", value), slog.Group("g", "value", value))
			}
			outputs["slog"] = logged.String()

			inHex := fmt.Sprintf("%x", marker)
			for how, output := range outputs {
				if strings.Contains(output, marker) || strings.Contains(strings.ToLower(output), inHex) {
					t.Errorf("%s printed the secret: %s", how, output)
				}
			}
		})
	}
}

func TestSecretPrintsAPlaceholder(t *testing.T) {
	s := NewSecret("s3cr3t-marker")
	encoded, err := json.Marshal(struct{ Password Secret }{s})
	if err != nil || string(encoded) != `{"Password":"[REDACTED]"}` {
		t.Errorf("json: %s, %v", encoded, err)
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if got := fmt.Sprintf(format, s); got != "[REDACTED]" {
			t.Errorf("%s: %s", format, got)
		}
	}
}

func TestRevealReturnsTheValue(t *testing.T) {
	if got := NewSecret("value").Reveal(); got != "value" {
		t.Errorf("got %q", got)
	}
	if got := (Secret{}).Reveal(); got != "" {
		t.Errorf("the zero value reveals %q", got)
	}
}
