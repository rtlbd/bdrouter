package bifrost

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

func readEvents(r io.Reader, limit int64) ([]event, error) {
	reader := newEventReader(r, limit)
	var found []event
	for {
		e, err := reader.next()
		if err != nil {
			return found, err
		}
		found = append(found, e)
	}
}

func TestEventStream(t *testing.T) {
	data := func(all ...string) []event {
		var events []event
		for _, text := range all {
			events = append(events, event{data: []byte(text)})
		}
		return events
	}
	for name, test := range map[string]struct {
		stream string
		want   []event
	}{
		"empty":                       {"", nil},
		"LF":                          {"data: a\n\ndata: b\n\n", data("a", "b")},
		"CRLF":                        {"data: a\r\n\r\ndata: b\r\n\r\n", data("a", "b")},
		"CR":                          {"data: a\r\rdata: b\r\r", data("a", "b")},
		"mixed line ends":             {"data: a\r\n\ndata: b\r\r\ndata: c\n\r", data("a", "b", "c")},
		"CR and LF in two events":     {"data: a\r\r\n\ndata: b\n\n", data("a", "b")},
		"several data lines":          {"data: a\ndata: b\ndata:\ndata: c\n\n", data("a\nb\n\nc")},
		"empty data":                  {"data\n\ndata:\n\n", data("", "")},
		"one space is removed":        {"data:a\n\ndata:  b\n\ndata: \tc\n\n", data("a", " b", "\tc")},
		"colons in the value":         {"data: {\"a\":\"b: c\"}\n\n", data(`{"a":"b: c"}`)},
		"comments":                    {": heartbeat\n: heartbeat\n\n:\ndata: a\n: heartbeat\ndata: b\n\n: heartbeat\n", data("a\nb")},
		"comment that looks like one": {":data: x\n\ndata: a\n\n", data("a")},
		"other fields":                {"id: 1\nretry: 5\nfoo\ndata: a\n data: x\nDATA: x\ndata2: x\n\n", data("a")},
		"names":                       {"event: error\ndata: a\n\ndata: b\n\n", []event{{name: "error", data: []byte("a")}, {data: []byte("b")}}},
		"name after the data":         {"data: a\nevent:x\n\n", []event{{name: "x", data: []byte("a")}}},
		"name without data":           {"event: error\n\ndata: a\n\n", data("a")},
		"byte order mark":             {"\uFEFFdata: a\n\n\uFEFFdata: b\n\n", data("a")},
		"characters of all lengths":   {"data: é বাংলা 😀\u2028\u0085\n\n", data("é বাংলা 😀\u2028\u0085")},
		"no final blank line":         {"data: a\n\ndata: b\n", data("a")},
		"no final line end":           {"data: a\n\ndata: b", data("a")},
		"only a blank line":           {"\n", nil},
	} {
		for cut, reader := range map[string]io.Reader{
			"whole": strings.NewReader(test.stream), "byte by byte": iotest.OneByteReader(strings.NewReader(test.stream)),
			"halves": iotest.HalfReader(strings.NewReader(test.stream)), "error with the data": iotest.DataErrReader(strings.NewReader(test.stream)),
		} {
			got, err := readEvents(reader, 100)
			if !errors.Is(err, io.EOF) || !sameEvents(got, test.want) {
				t.Errorf("%s, %s: got %q, %v", name, cut, got, err)
			}
		}
	}
}

func sameEvents(a, b []event) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].name != b[i].name || string(a[i].data) != string(b[i].data) {
			return false
		}
	}
	return true
}

// An event ends with the CR of the blank line. A reader that waits for a LF would give each
// event only together with the next one.
func TestEventIsNotHeldBack(t *testing.T) {
	r, w := io.Pipe()
	defer func() { _ = w.Close() }()
	go func() { _, _ = io.WriteString(w, "data: a\r\n\r") }() // and then nothing
	e, err := newEventReader(r, 100).next()
	if err != nil || string(e.data) != "a" {
		t.Errorf("got %q, %v", e.data, err)
	}
}

func TestEventStreamThatBreaks(t *testing.T) {
	broken := errors.New("broken")
	got, err := readEvents(io.MultiReader(strings.NewReader("data: a\n\ndata: b\n"), iotest.ErrReader(broken)), 100)
	if !errors.Is(err, broken) || !sameEvents(got, []event{{data: []byte("a")}}) {
		t.Errorf("got %q, %v", got, err)
	}
}

// endless is a stream without an end. It fails the test when more is read than a limit allows.
type endless struct {
	t     *testing.T
	piece string
	left  int
}

func (e *endless) Read(p []byte) (int, error) {
	if e.left -= len(p); e.left < 0 {
		e.t.Fatal("the reader goes on beyond the limit")
	}
	n := 0
	for n+len(e.piece) <= len(p) {
		n += copy(p[n:], e.piece)
	}
	return n, nil
}

func TestEventSizeIsLimited(t *testing.T) {
	const limit = 10_000
	for name, piece := range map[string]string{"line": "x", "comment": ":", "data lines": "data: x\n", "empty data lines": "data\n"} {
		_, err := readEvents(&endless{t: t, piece: piece, left: 20 * limit}, limit)
		if !errors.Is(err, errEventTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
	exact := "data:" + strings.Repeat("x", limit-5) + "\n\n"
	if got, err := readEvents(strings.NewReader(exact+exact), limit); !errors.Is(err, io.EOF) || len(got) != 2 {
		t.Errorf("an event at the limit: %d events, %v", len(got), err)
	}
	if _, err := readEvents(strings.NewReader("data:x"+exact[5:]), limit); !errors.Is(err, errEventTooLarge) {
		t.Errorf("a line above the limit: %v", err)
	}
}

// referenceEvents is the algorithm of the standard on the whole text at once.
func referenceEvents(stream string) []event {
	stream = strings.TrimPrefix(stream, "\uFEFF")
	stream = strings.ReplaceAll(strings.ReplaceAll(stream, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(stream, "\n")
	var events []event
	var name, data string
	for _, line := range lines[:len(lines)-1] { // the last one has no end
		field, value, hasColon := strings.Cut(line, ":")
		switch {
		case line == "":
			if data != "" {
				events = append(events, event{name: name, data: []byte(strings.TrimSuffix(data, "\n"))})
			}
			name, data = "", ""
		case hasColon && field == "":
		case field == "event":
			name = strings.TrimPrefix(value, " ")
		case field == "data":
			data += strings.TrimPrefix(value, " ") + "\n"
		}
	}
	return events
}

func FuzzEventStream(f *testing.F) {
	for _, seed := range []string{
		"data: a\n\n", "data: a\r\n\r\ndata: b\r\r", ": heartbeat\ndata: a\ndata: b\n\ndata: [DONE]\n\n",
		"\uFEFFevent: error\ndata: {\"error\":{}}\n\n", "data\n\ndata:\n\n", "event: x\n\ndata: a", "data: বাংলা\n\n\r\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, stream string) {
		const limit = 1 << 20
		want := referenceEvents(stream)
		whole, err := readEvents(strings.NewReader(stream), limit)
		if !errors.Is(err, io.EOF) || !sameEvents(whole, want) {
			t.Fatalf("got %q, %v\nwant %q", whole, err, want)
		}
		cut, err := readEvents(iotest.OneByteReader(strings.NewReader(stream)), limit)
		if !errors.Is(err, io.EOF) || !reflect.DeepEqual(cut, whole) {
			t.Fatalf("byte by byte: got %q, %v\nwant %q", cut, err, whole)
		}
	})
}
