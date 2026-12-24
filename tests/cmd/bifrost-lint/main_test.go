package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestRunExitStatus(t *testing.T) {
	unsafe := filepath.Join(t.TempDir(), "unsafe.json")
	if err := os.WriteFile(unsafe, []byte(`{"version": 1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const template = "../../../deploy/bifrost/config.json"
	for _, test := range []struct {
		name  string
		files []string
		want  int
	}{
		{"template", []string{template}, 0},
		{"unsafe file", []string{unsafe}, 1},
		{"unsafe file among safe ones", []string{unsafe, template}, 1},
		{"missing file", []string{unsafe + ".missing"}, 2},
		{"no file", nil, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := run(test.files, &stdout, &stderr); got != test.want {
				t.Errorf("exit status %d, want %d\n%s%s", got, test.want, &stdout, &stderr)
			}
		})
	}
}
