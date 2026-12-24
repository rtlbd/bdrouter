package bifrost

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// event is one server-sent event. The field id and the reconnection time are not kept.
type event struct {
	name string // the event field, empty when there is none
	data []byte
}

var errEventTooLarge = errors.New("an event of the gateway is too large")

// eventReader parses a stream of server-sent events as the HTML standard describes it
// (section 9.2.6, "Interpreting an event stream"). It works on bytes, so it does not matter
// where the network cuts the stream, not even inside a character.
type eventReader struct {
	r       *bufio.Reader
	limit   int64 // of one line and of the data of one event
	started bool
	afterCR bool // the last line ended with CR; a LF that follows belongs to it
	line    []byte
}

func newEventReader(r io.Reader, limit int64) *eventReader {
	return &eventReader{r: bufio.NewReader(r), limit: limit}
}

// next returns the next event. Comments are dropped. The error is io.EOF at the end of the
// stream. An event that the stream ends in is lost, as the standard demands: it may be
// incomplete.
func (e *eventReader) next() (event, error) {
	var found event
	hasData := false
	for {
		line, err := e.readLine()
		if err != nil {
			return event{}, err
		}
		if len(line) == 0 {
			if hasData {
				return found, nil
			}
			found.name = ""
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":")) // a comment has an empty field name
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			found.name = string(value)
		case "data":
			if hasData {
				found.data = append(found.data, '\n')
			}
			hasData = true
			found.data = append(found.data, value...)
			if int64(len(found.data)) > e.limit {
				return event{}, errEventTooLarge
			}
		}
	}
}

// readLine returns the next line without its end, which is CRLF, LF or CR. The line is valid
// until the next call. It returns at a CR without waiting for a LF, which may never come.
func (e *eventReader) readLine() ([]byte, error) {
	e.line = e.line[:0]
	for {
		if _, err := e.r.Peek(1); err != nil {
			return nil, err
		}
		chunk, _ := e.r.Peek(e.r.Buffered())
		if e.afterCR {
			e.afterCR = false
			if chunk[0] == '\n' {
				_, _ = e.r.Discard(1)
				continue
			}
		}
		end := bytes.IndexAny(chunk, "\r\n")
		if end < 0 {
			e.line = append(e.line, chunk...)
			_, _ = e.r.Discard(len(chunk))
		} else {
			e.line = append(e.line, chunk[:end]...)
			e.afterCR = chunk[end] == '\r'
			_, _ = e.r.Discard(end + 1)
		}
		if int64(len(e.line)) > e.limit {
			return nil, errEventTooLarge
		}
		if end >= 0 {
			line := e.line
			if !e.started {
				e.started = true
				line = bytes.TrimPrefix(line, []byte("\uFEFF"))
			}
			return line, nil
		}
	}
}
