package gatewaywatch

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
)

// recorder keeps the log lines.
type recorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *recorder) Write(line []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, string(bytes.TrimSpace(line)))
	return len(line), nil
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.lines)
}

// take returns the attributes of the lines with the message, of a JSON log, and forgets all lines.
func (r *recorder) take(message string) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []map[string]any
	for _, line := range r.lines {
		var attrs map[string]any
		if json.Unmarshal([]byte(line), &attrs) == nil && attrs["msg"] == message {
			found = append(found, attrs)
		}
	}
	r.lines = nil
	return found
}

func (r *recorder) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.lines, "\n")
}
