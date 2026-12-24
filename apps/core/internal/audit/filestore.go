package audit

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// FileStore keeps the heads in a file with one JSON object per line. It is for development: whoever
// runs Core can rewrite the file.
type FileStore struct{ Path string }

type storedHead struct {
	Seq        int64     `json:"seq"`
	RowHash    string    `json:"row_hash"`
	ExportedAt time.Time `json:"exported_at"`
}

// Append implements HeadStore. The directory must exist: a path that is wrong is an error, not a new
// and empty store.
func (f FileStore) Append(ctx context.Context, h Head) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	line, err := json.Marshal(storedHead{h.Seq, hex.EncodeToString(h.RowHash[:]), h.ExportedAt})
	if err != nil {
		return err
	}
	_, statErr := os.Stat(f.Path)
	file, err := os.OpenFile(f.Path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()

	// A crash or a full disk can leave the beginning of a line. The new head gets a line of its own.
	end, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	last := []byte{'\n'}
	if end > 0 {
		if _, err := file.ReadAt(last, end-1); err != nil {
			return err
		}
	}
	if last[0] != '\n' {
		line = append([]byte{'\n'}, line...)
	}
	// One write, so that the lines of two processes do not mix.
	if _, err := file.Write(append(line, '\n')); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		return syncDirectory(filepath.Dir(f.Path)) // or the name of the new file can get lost
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path) //nolint:gosec // the path is a setting of the operator
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

// Heads implements HeadStore. A file that does not exist has none. A line that is no head is left
// out: an interrupted Append leaves one, and that head was never exported. Whoever damages the line
// of an exported head has removed it, and Verify finds that as it finds a file that was cut.
func (f FileStore) Heads(ctx context.Context) ([]Head, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the heads: %w", err)
	}
	var heads []Head
	for line := range bytes.Lines(raw) {
		var stored storedHead
		if json.Unmarshal(line, &stored) != nil {
			continue
		}
		hash, err := hex.DecodeString(stored.RowHash)
		h := Head{Seq: stored.Seq, ExportedAt: stored.ExportedAt}
		if err != nil || len(hash) != len(h.RowHash) || h.Seq < 1 {
			continue
		}
		copy(h.RowHash[:], hash)
		heads = append(heads, h)
	}
	return heads, nil
}
