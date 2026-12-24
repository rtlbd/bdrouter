package ids

import (
	"testing"

	"github.com/google/uuid"
)

func TestNewIsUniqueSortedVersion7(t *testing.T) {
	previous := New()
	if previous.Version() != 7 || previous.Variant() != uuid.RFC4122 {
		t.Fatalf("version %d variant %v, want a version 7 RFC 9562 UUID", previous.Version(), previous.Variant())
	}
	for range 10_000 {
		next := New()
		if next.String() <= previous.String() {
			t.Fatalf("%s does not sort after %s", next, previous)
		}
		previous = next
	}
}
