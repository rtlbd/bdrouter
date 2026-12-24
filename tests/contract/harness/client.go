package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

// ChatModel and EmbeddingModel are the models of the template, named the way
// Core names them: provider first.
const (
	ChatModel      = "mock-upstream/mock-chat-1"
	EmbeddingModel = "mock-upstream/mock-embed-1"
)

const requestTimeout = 60 * time.Second

// Request is a request to Bifrost. By default it carries exactly the headers
// that Core authors (ARCHITECTURE section 7.2) and nothing else: net/http adds
// only Host and Content-Length.
type Request struct {
	Method string // Default POST.
	Path   string // Default /v1/chat/completions.
	// Body is sent as JSON; a []byte is sent as it is.
	Body any
	// ID is x-request-id, which is Core's attempt id. Default: a new UUIDv7.
	ID string
	// Purpose marks a platform-initiated call: probe, canary or drift-check. Such
	// a call carries x-bf-lh-purpose, but no organization and no request id.
	Purpose string
	// Header adds or replaces headers. An empty value removes the header.
	Header map[string]string
	// Bare leaves out every header that Core authors.
	Bare bool
}

// Response is a complete response, with the bytes that arrived on the wire.
type Response struct {
	ID          string // The x-request-id that was sent.
	Status      int
	Header      http.Header
	HeaderLines []string // As received, without the status line: order and letter case are kept.
	Body        []byte   // After removal of the chunked transfer encoding.
	Raw         []byte   // Everything received on the connection.
	SentAt      time.Time
	Took        time.Duration // Until the last byte.
}

// Get returns the value at a dotted path of the JSON body, or nil.
func (r *Response) Get(path string) any {
	v, err := decodeJSON(r.Body)
	if err != nil {
		return nil
	}
	return Lookup(v, path)
}

// Answer is the part of a response that identifies how Bifrost answered: status,
// type and extra_fields.error_type. It holds nothing that differs between runs.
func (r *Response) Answer() map[string]any {
	answer := map[string]any{"status": r.Status}
	if v := r.Get("type"); v != nil {
		answer["type"] = v
	}
	if v := r.Get("extra_fields.error_type"); v != nil {
		answer["error_type"] = v
	}
	return answer
}

// ChatBody is the body Core sends for a non-streaming chat completion whose
// answer the directive scripts. The tests change the returned map as they need.
func ChatBody(d mockupstream.Directive) map[string]any {
	return map[string]any{
		"model":                 ChatModel,
		"messages":              []any{map[string]any{"role": "user", "content": "Hello " + d.String()}},
		"max_completion_tokens": 100,
	}
}

// StreamBody is ChatBody with stream set.
func StreamBody(d mockupstream.Directive) map[string]any {
	body := ChatBody(d)
	body["stream"] = true
	return body
}

// EmbeddingBody is the body of an embeddings request.
func EmbeddingBody(d mockupstream.Directive) map[string]any {
	return map[string]any{"model": EmbeddingModel, "input": "Hello " + d.String()}
}

// NewID returns a UUIDv7, the form of Core's identifiers.
func NewID() string { return uuid.NewV7().String() }

// Send sends the request and reads the whole answer, a stream included. A
// transport error fails the test.
func (s *Stack) Send(t testing.TB, req Request) *Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	resp, err := s.TrySend(ctx, req)
	if err != nil {
		t.Fatalf("request to Bifrost: %v", err)
	}
	return resp
}

// TrySend is Send for a request that may fail. When ctx ends, the connection is
// closed, which is what Bifrost sees when Core gives up. With an error after the
// response headers, the returned response holds what had arrived.
func (s *Stack) TrySend(ctx context.Context, req Request) (*Response, error) {
	stream, err := s.TryOpen(ctx, req)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	body, err := io.ReadAll(stream.body)
	return &Response{
		ID: stream.ID, Status: stream.Status, Header: stream.Header, HeaderLines: stream.HeaderLines(),
		Body: body, Raw: stream.Raw(), SentAt: stream.SentAt, Took: time.Since(stream.SentAt),
	}, err
}

// Event is one server-sent event, or one comment line.
type Event struct {
	At      time.Duration // When its last byte was read, counted from the sending of the request.
	Raw     string        // The exact text, line ends included.
	Comment string        // For a comment line such as ": heartbeat", the text after the colon.
	Name    string        // The event field, if any.
	Data    string        // The data field.
}

// JSON returns the value at a dotted path of the data, or nil.
func (e Event) JSON(path string) any {
	v, err := decodeJSON([]byte(e.Data))
	if err != nil {
		return nil
	}
	return Lookup(v, path)
}

// Stream is a response that is read event by event.
type Stream struct {
	ID     string
	Status int
	Header http.Header
	SentAt time.Time

	body      io.Reader
	lines     *bufio.Reader
	conn      *recordingConn
	closeBody func() error
	cancel    context.CancelFunc
}

// Open sends the request and returns once the response headers have arrived.
// Bifrost may send them only with the first chunk; use TryOpen to give up before.
func (s *Stack) Open(t testing.TB, req Request) *Stream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	stream, err := s.TryOpen(ctx, req)
	if err != nil {
		cancel()
		t.Fatalf("request to Bifrost: %v", err)
	}
	stream.cancel = cancel
	t.Cleanup(stream.Close)
	return stream
}

// TryOpen is Open for a request that may fail or that ctx ends.
func (s *Stack) TryOpen(ctx context.Context, req Request) (*Stream, error) {
	httpReq, err := s.httpRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	stream := &Stream{ID: httpReq.Header.Get("X-Request-Id"), cancel: func() {}}
	// A transport per request: the recorded bytes then belong to this request,
	// and Close closes the connection.
	transport := &http.Transport{
		DisableCompression: true, // Would add Accept-Encoding.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, s.addresses["bifrost"])
			if err != nil {
				return nil, err
			}
			stream.conn = &recordingConn{Conn: conn}
			return stream.conn, nil
		},
	}
	stream.SentAt = time.Now()
	resp, err := transport.RoundTrip(httpReq) //nolint:bodyclose // Stream.Close closes it.
	if err != nil {
		return nil, err
	}
	stream.Status, stream.Header = resp.StatusCode, resp.Header
	stream.body, stream.closeBody = resp.Body, resp.Body.Close
	stream.lines = bufio.NewReader(resp.Body)
	return stream, nil
}

// Next returns the next event or comment line. At the end of the stream the
// error is io.EOF; when the connection broke it is another one.
func (s *Stream) Next() (Event, error) {
	var event Event
	var data []string
	for {
		line, err := s.lines.ReadString('\n')
		event.Raw += line
		text := strings.TrimRight(line, "\r\n")
		empty := data == nil && event.Name == ""
		field, value, _ := strings.Cut(text, ":")
		value = strings.TrimPrefix(value, " ")
		switch {
		case text == "" && empty:
			// The end, or an empty line after a comment.
			if err != nil {
				return Event{}, err
			}
			event.Raw = ""
			continue
		case field == "" && text != "" && empty:
			// A heartbeat is a bare line, without the empty line that ends an event.
			return Event{At: time.Since(s.SentAt), Raw: event.Raw, Comment: value}, nil
		case field == "data":
			data = append(data, value)
		case field == "event":
			event.Name = value
		}
		if text == "" || err != nil {
			event.At, event.Data = time.Since(s.SentAt), strings.Join(data, "\n")
			return event, nil
		}
	}
}

// ReadAll returns the remaining events. The error is nil when the response ended
// in an orderly way.
func (s *Stream) ReadAll() ([]Event, error) {
	var events []Event
	for {
		event, err := s.Next()
		if errors.Is(err, io.EOF) {
			return events, nil
		}
		if err != nil {
			return events, err
		}
		events = append(events, event)
	}
}

// Close closes the connection. Before the end of the stream, this is a client
// disconnect. It may be called more than once.
func (s *Stream) Close() {
	_ = s.conn.Close() // First, because closing the body may read the rest of it.
	_ = s.closeBody()
	s.cancel()
}

// Raw returns every byte received so far, response headers and chunk framing included.
func (s *Stream) Raw() []byte { return s.conn.received() }

// HeaderLines returns the response header lines as received.
func (s *Stream) HeaderLines() []string {
	head, _, _ := bytes.Cut(s.conn.received(), []byte("\r\n\r\n"))
	return strings.Split(string(head), "\r\n")[1:]
}

func (s *Stack) httpRequest(ctx context.Context, req Request) (*http.Request, error) {
	if req.Method == "" {
		req.Method = http.MethodPost
	}
	if req.Path == "" {
		req.Path = "/v1/chat/completions"
	}
	if req.ID == "" {
		req.ID = NewID()
	}
	var body io.Reader
	switch content := req.Body.(type) {
	case nil:
	case []byte:
		body = bytes.NewReader(content)
	default:
		data, err := json.Marshal(content)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, "http://bifrost:8080"+req.Path, body)
	if err != nil {
		return nil, err
	}
	header := httpReq.Header
	header.Set("User-Agent", "") // Keeps net/http from sending its own.
	if !req.Bare {
		header.Set("Content-Type", "application/json")
		header.Set("X-Bf-Vk", s.VirtualKey())
		header.Set("X-Request-Id", req.ID)
		header.Set("Traceparent", fmt.Sprintf("00-%s-%s-01", randomHex(16), randomHex(8)))
		if req.Purpose != "" {
			header.Set("X-Bf-Lh-Purpose", req.Purpose)
		} else {
			header.Set("X-Bf-Lh-Org", NewID())
			header.Set("X-Bf-Lh-Request", NewID())
		}
	}
	for name, value := range req.Header {
		if value == "" {
			header.Del(name)
		} else {
			header.Set(name, value)
		}
	}
	return httpReq, nil
}

// recordingConn keeps every byte it reads.
type recordingConn struct {
	net.Conn
	mu   sync.Mutex
	data []byte
}

func (c *recordingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	c.data = append(c.data, p[:n]...)
	c.mu.Unlock()
	return n, err
}

func (c *recordingConn) received() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.data)
}
