package audit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testHead(seq int64) Head {
	h := Head{Seq: seq, ExportedAt: time.Date(2026, 1, 2, 3, 4, 5, int(seq), time.UTC)}
	h.RowHash[0], h.RowHash[31] = byte(seq), 0xff
	return h
}

func TestFileStore(t *testing.T) {
	store := FileStore{Path: filepath.Join(t.TempDir(), "heads.jsonl")}
	expect := func(what string, want ...Head) {
		t.Helper()
		if got, err := store.Heads(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %v, %v, want %v", what, got, err, want)
		}
	}
	appended := func(h Head) {
		t.Helper()
		if err := store.Append(t.Context(), h); err != nil {
			t.Fatal(err)
		}
	}
	expect("no file")
	appended(testHead(1))
	appended(testHead(2))
	expect("two heads", testHead(1), testHead(2))
	if info, err := os.Stat(store.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", info, err)
	}

	// An interrupted write costs neither the heads before it nor the next one.
	raw, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path, raw[:len(raw)-20], 0o600); err != nil {
		t.Fatal(err)
	}
	expect("a line that is cut", testHead(1))
	appended(testHead(3))
	expect("the head after it", testHead(1), testHead(3))

	// Nothing that is no head counts as one.
	hash := strings.Repeat("ab", 32)
	garbage := fmt.Sprintf(`{"seq":0,"row_hash":"%s"}
{"seq":4,"row_hash":"%s"}
{"seq":4,"row_hash":"%s"}
{"seq":"4","row_hash":"%s"}

null
text`, hash, hash[:62], "zz"+hash[2:], hash)
	if err := os.WriteFile(store.Path, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}
	expect("garbage")
	appended(testHead(5))
	expect("a head after garbage", testHead(5))
}

func TestFileStoreErrors(t *testing.T) {
	// A directory that does not exist is a wrong setting, not a new store.
	missing := FileStore{Path: filepath.Join(t.TempDir(), "missing", "heads.jsonl")}
	if err := missing.Append(t.Context(), testHead(1)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Append without the directory: %v", err)
	}
	unreadable := FileStore{Path: t.TempDir()} // a directory
	if _, err := unreadable.Heads(t.Context()); err == nil {
		t.Error("Heads of a directory gave no error")
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	store := FileStore{Path: filepath.Join(t.TempDir(), "heads.jsonl")}
	if err := store.Append(ended, testHead(1)); !errors.Is(err, context.Canceled) {
		t.Errorf("Append: %v", err)
	}
	if _, err := store.Heads(ended); !errors.Is(err, context.Canceled) {
		t.Errorf("Heads: %v", err)
	}
}
