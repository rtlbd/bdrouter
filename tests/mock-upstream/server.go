package mockupstream

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	defaultMaxRecords  = 2_000
	defaultMaxBytes    = 64 << 20
	maxRequestBodySize = 32 << 20
)

// Options configures a Server. The zero value is ready to use.
type Options struct {
	// Datasheets is served read-only under /datasheets/. Nil serves nothing.
	Datasheets fs.FS
	// MaxRecords bounds the number of kept records (default 2000).
	MaxRecords int
	// MaxRecordBytes bounds the total size of the kept bodies (default 64 MiB).
	MaxRecordBytes int
}

// Server is the mock upstream. It makes no outbound call.
type Server struct {
	control    *http.ServeMux // The endpoints under /_mock/.
	store      *store
	datasheets http.Handler
}

// New returns a ready Server.
func New(opts Options) *Server {
	if opts.MaxRecords <= 0 {
		opts.MaxRecords = defaultMaxRecords
	}
	if opts.MaxRecordBytes <= 0 {
		opts.MaxRecordBytes = defaultMaxBytes
	}
	s := &Server{
		control:    http.NewServeMux(),
		store:      newStore(opts.MaxRecords, opts.MaxRecordBytes),
		datasheets: http.NotFoundHandler(),
	}
	if opts.Datasheets != nil {
		s.datasheets = http.StripPrefix("/datasheets/", http.FileServerFS(opts.Datasheets))
	}
	s.control.HandleFunc("GET /_mock/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_ = writeJSON(w, http.StatusOK, object{"status": "ok"})
	})
	s.control.HandleFunc("GET /_mock/requests", func(w http.ResponseWriter, r *http.Request) {
		_ = writeJSON(w, http.StatusOK, s.store.list(r.URL.Query().Get("id")))
	})
	s.control.HandleFunc("DELETE /_mock/requests", func(w http.ResponseWriter, r *http.Request) {
		s.store.reset(r.URL.Query().Get("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	s.control.Handle("/_mock/", http.NotFoundHandler())
	return s
}

// ServeHTTP records everything but the control endpoints. Provider traffic does not
// go through the mux, which redirects a path such as //v1/files to its clean form
// before any handler, and thus before the record, sees it.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/_mock/") && path.Clean(r.URL.Path) == r.URL.Path {
		s.control.ServeHTTP(w, r)
		return
	}
	s.serveRecorded(w, r)
}

// errDrop asks serveRecorded to cut the connection.
var errDrop = errors.New("scripted connection drop")

// apiCall is a request to an OpenAI-compatible endpoint: it knows where its
// script is and how to answer once the script has been resolved.
type apiCall interface {
	// script returns the JSON of the directive in the request, or nil.
	script() (json.RawMessage, error)
	// answer writes the response body of the scenarios that have one. It returns
	// nil only if the script ran to its end.
	answer(w http.ResponseWriter, r *http.Request, d Directive, attempt int) error
}

// serveRecorded records the request before it answers it.
func (s *Server) serveRecorded(w http.ResponseWriter, r *http.Request) {
	rec := &Record{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
		Headers: r.Header.Clone(), ReceivedAt: time.Now().UTC(),
	}
	rec.Headers.Set("Host", r.Host)
	// The body is read in full first: net/http only notices that a client went
	// away once the request has been consumed.
	body, bodyErr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodySize))
	rec.Body = string(body)

	var call apiCall
	var callErr, scriptErr error
	var plan script
	if bodyErr == nil {
		if call, callErr = parseCall(r, body); call != nil {
			plan, scriptErr = planOf(call)
		}
	}
	rec.ID = plan.id
	if scriptErr != nil {
		rec.ScriptError = scriptErr.Error()
	}
	attempt := s.store.add(rec)

	var err error
	switch {
	case errors.As(bodyErr, new(*http.MaxBytesError)):
		err = writeError(w, http.StatusRequestEntityTooLarge, "The request body is too large.")
	case bodyErr != nil:
		err = bodyErr
	case callErr != nil:
		err = writeError(w, http.StatusBadRequest, "The request body is not a valid request for this endpoint.")
	case scriptErr != nil:
		err = writeJSON(w, http.StatusBadRequest, errorBody("mock_script_error", "", scriptErr.Error()))
	case call != nil:
		err = runScript(w, r, call, plan.forAttempt(attempt), attempt)
	default:
		err = s.serveStatic(w, r)
	}
	switch {
	case err == nil:
		s.store.finish(rec)
	case errors.Is(err, errDrop):
		s.store.finish(rec)
		panic(http.ErrAbortHandler) // The documented way to cut a connection.
	default:
		// The client went away: a write failed, or the request context ended.
		// Every wait ends with the context, so this is also the right time.
		s.store.disconnect(rec, time.Now().UTC())
	}
}

// parseCall returns nil when the request does not address a scriptable endpoint.
func parseCall(r *http.Request, body []byte) (apiCall, error) {
	var call apiCall
	switch r.Method + " " + r.URL.Path {
	case "POST /v1/chat/completions":
		call = &chatCall{}
	case "POST /v1/embeddings":
		call = &embeddingsCall{}
	default:
		return nil, nil
	}
	if err := json.Unmarshal(body, call); err != nil {
		return nil, err
	}
	return call, nil
}

func planOf(call apiCall) (script, error) {
	raw, err := call.script()
	if err != nil {
		return script{}, err
	}
	return parseScript(raw)
}

// serveStatic answers the endpoints that cannot be scripted.
func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) error {
	isRead := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case isRead && r.URL.Path == "/v1/models":
		return writeJSON(w, http.StatusOK, modelList())
	case isRead && strings.HasPrefix(r.URL.Path, "/datasheets/"):
		s.datasheets.ServeHTTP(w, r)
		return nil
	default:
		return writeError(w, http.StatusNotFound, "Unknown endpoint.")
	}
}

// runScript handles what all endpoints share and leaves the rest to the call.
func runScript(w http.ResponseWriter, r *http.Request, call apiCall, d Directive, attempt int) error {
	if err := wait(r.Context(), d.firstByteDelay()); err != nil {
		return err
	}
	for name, value := range d.Headers {
		w.Header().Set(name, value)
	}
	if slices.Contains(d.RejectKeys, bearerKey(r)) {
		return writeError(w, orDefault(d.Status, defaultRejectStatus), "The mock was scripted to reject this API key.")
	}
	switch d.Scenario {
	case RateLimit:
		return writeError(w, http.StatusTooManyRequests, cmp.Or(d.ErrorMessage, "The mock was scripted to report a rate limit."))
	case Error:
		return writeError(w, orDefault(d.Status, defaultErrorStatus), cmp.Or(d.ErrorMessage, "The mock was scripted to fail."))
	default:
		return call.answer(w, r, d, attempt)
	}
}

// answerUnary sends a complete JSON body, or fails the way the script says.
func answerUnary(w http.ResponseWriter, r *http.Request, d Directive, body object) error {
	switch d.Scenario {
	case Hang:
		return hang(r.Context())
	case MidstreamError:
		if d.ErrorMode == ErrorEvent || d.ErrorMode == ErrorEnd {
			return writeJSON(w, http.StatusBadRequest,
				errorBody("mock_script_error", "", "error_mode "+string(d.ErrorMode)+" needs a streaming request"))
		}
		return writePartialJSON(w, body)
	default:
		return writeJSON(w, http.StatusOK, body)
	}
}

func bearerKey(r *http.Request) string {
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return key
}

func orDefault(status, fallback int) int {
	if status == 0 {
		return fallback
	}
	return status
}

// wait pauses for d. It returns early with an error when the client goes away.
func wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// hang blocks until the client goes away or the server stops.
func hang(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// object is a JSON object. Its keys are encoded in sorted order, which keeps
// responses byte-identical for a given script.
type object map[string]any

func writeJSON(w http.ResponseWriter, status int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	jsonHeader(w, status, len(b))
	_, err = w.Write(b)
	return err
}

// writePartialJSON announces the full body, sends half of it and drops the connection.
func writePartialJSON(w http.ResponseWriter, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	jsonHeader(w, http.StatusOK, len(b))
	if _, err := w.Write(b[:len(b)/2]); err != nil {
		return err
	}
	if err := http.NewResponseController(w).Flush(); err != nil {
		return err
	}
	return errDrop
}

func jsonHeader(w http.ResponseWriter, status, length int) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.Header().Set("Content-Length", strconv.Itoa(length))
	w.WriteHeader(status)
}

func writeError(w http.ResponseWriter, status int, message string) error {
	kind, code := errorClass(status)
	return writeJSON(w, status, errorBody(kind, code, message))
}

// errorBody is the OpenAI error envelope. An empty code becomes null.
func errorBody(kind, code, message string) object {
	detail := object{"message": message, "type": kind, "param": nil, "code": nil}
	if code != "" {
		detail["code"] = code
	}
	return object{"error": detail}
}

// errorClass returns a plausible type and code for a status.
func errorClass(status int) (kind, code string) {
	switch {
	case status == http.StatusUnauthorized:
		return "invalid_request_error", "invalid_api_key"
	case status == http.StatusPaymentRequired:
		return "insufficient_quota", "insufficient_quota"
	case status == http.StatusTooManyRequests:
		return "requests", "rate_limit_exceeded"
	case status >= 500:
		return "server_error", ""
	default:
		return "invalid_request_error", ""
	}
}
