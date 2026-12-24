package httpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// bodyReadTimeout bounds how long a caller may take to send a request body.
const bodyReadTimeout = 60 * time.Second

// unmatched is the route label of a request that no route serves. The requested path
// is caller-supplied text, so neither the log nor the metrics carry it.
const unmatched = "unmatched"

// Route is one endpoint of a surface. Pattern is a ServeMux pattern with a method,
// for example "GET /v1/models".
type Route struct {
	Pattern string
	Handler http.Handler
}

// Surface describes one public API. All surfaces share the same request handling and
// differ in their routes and in the format of their errors.
type Surface struct {
	Name         string
	Routes       []Route
	WriteError   ErrorWriter
	MaxBodyBytes int64
	Log          *slog.Logger
	Metrics      *Metrics

	bodyReadTimeout time.Duration // set by tests
}

// Handler returns the HTTP handler of the surface.
func (s Surface) Handler() http.Handler {
	if s.bodyReadTimeout == 0 {
		s.bodyReadTimeout = bodyReadTimeout
	}
	mux := http.NewServeMux()
	for _, route := range s.Routes {
		mux.Handle(route.Pattern, route.Handler)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.WriteError(w, r, APIError{Status: http.StatusNotFound, Code: "not_found", Message: "This endpoint does not exist."})
	})
	return s.observe(s.recoverPanic(s.limitBody(mux)))
}

type requestIDKey struct{}

// RequestID returns the id that Core gave to the request.
func RequestID(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(requestIDKey{}).(uuid.UUID)
	return id
}

// observe assigns the request id, then logs and counts the finished request. The log
// line holds ids, counts and codes only: no path, query, header or body.
func (s Surface) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := ids.New() // an x-request-id sent by the caller is ignored
		w.Header().Set("X-Request-Id", id.String())
		w.Header().Set("X-Content-Type-Options", "nosniff")
		r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id))
		rec := &recorder{ResponseWriter: w}

		inFlight := s.Metrics.inFlight.WithLabelValues(s.Name)
		inFlight.Inc()
		defer func() {
			inFlight.Dec()
			route, elapsed := routeLabel(r), time.Since(start)
			s.Metrics.requests.WithLabelValues(s.Name, route, methodLabel(r.Method), strconv.Itoa(rec.status())).Inc()
			s.Metrics.duration.WithLabelValues(s.Name, route).Observe(elapsed.Seconds())
			s.Log.InfoContext(r.Context(), "request", "request_id", id, "surface", s.Name, "route", route,
				"method", methodLabel(r.Method), "status", rec.status(), "duration_ms", elapsed.Milliseconds(),
				"response_bytes", rec.bytes)
		}()
		next.ServeHTTP(rec, r)
	})
}

// recoverPanic answers 500 after a panic. The panic value may quote request content,
// so only its type and origin are logged.
func (s Surface) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
			s.Log.ErrorContext(r.Context(), "handler panicked", "request_id", RequestID(r.Context()),
				"surface", s.Name, "panic_type", fmt.Sprintf("%T", v), "origin", panicOrigin())
			if rec, ok := w.(*recorder); ok && rec.code != 0 {
				panic(http.ErrAbortHandler) // part of an answer is sent; cut the connection
			}
			w.Header().Del("Content-Length")
			s.WriteError(w, r, APIError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "An internal error occurred."})
		}()
		next.ServeHTTP(w, r)
	})
}

// panicOrigin returns the innermost functions outside the runtime on the stack of a panic.
func panicOrigin() string {
	const depth = 5
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)]) // skips Callers, panicOrigin and the deferred function
	var origin []string
	for frame, more := frames.Next(); more && len(origin) < depth; frame, more = frames.Next() {
		if !strings.HasPrefix(frame.Function, "runtime.") {
			origin = append(origin, fmt.Sprintf("%s (%s:%d)", frame.Function, filepath.Base(frame.File), frame.Line))
		}
	}
	return strings.Join(origin, " < ")
}

// limitBody refuses a body that declares too many bytes, and bounds the size and the
// reading time of the others. A handler that reads past the limit gets a
// *http.MaxBytesError and answers with BodyTooLarge.
func (s Surface) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > s.MaxBodyBytes {
			w.Header().Set("Connection", "close")
			s.WriteError(w, r, BodyTooLarge)
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			// The deadline covers the body only. http.Server.ReadTimeout would stay armed
			// after the body and cancel a request whose answer takes longer than that.
			conn := http.NewResponseController(w)
			// A writer without deadlines (in a unit test) simply has no timeout.
			_ = conn.SetReadDeadline(time.Now().Add(s.bodyReadTimeout))
			r.Body = &timedBody{ReadCloser: http.MaxBytesReader(w, r.Body, s.MaxBodyBytes), conn: conn}
		}
		next.ServeHTTP(w, r)
	})
}

// BodyTooLarge is the answer to a request body above the configured limit.
var BodyTooLarge = APIError{
	Status: http.StatusRequestEntityTooLarge, Code: "request_too_large", Message: "The request body is too large.",
}

// timedBody lifts the read deadline of the connection once the body has been read.
type timedBody struct {
	io.ReadCloser
	conn *http.ResponseController
}

func (b *timedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		_ = b.conn.SetReadDeadline(time.Time{})
	}
	return n, err
}

// recorder remembers the status and size of an answer.
type recorder struct {
	http.ResponseWriter
	code  int
	bytes int64
}

func (r *recorder) WriteHeader(code int) {
	if r.code == 0 && code >= 200 { // a 1xx answer is not the final one
		r.code = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the connection.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) status() int {
	if r.code == 0 {
		return http.StatusOK
	}
	return r.code
}

func routeLabel(r *http.Request) string {
	if r.Pattern == "" || r.Pattern == "/" {
		return unmatched
	}
	return r.Pattern
}

// methodLabel keeps an invented method from creating a new metric series.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	default:
		return "other"
	}
}

// Metrics holds the HTTP metrics shared by all surfaces. No label identifies a customer.
type Metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inFlight *prometheus.GaugeVec
}

// NewMetrics registers the HTTP metrics.
func NewMetrics(registry prometheus.Registerer) *Metrics {
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_http_requests_total", Help: "Finished HTTP requests.",
		}, []string{"surface", "route", "method", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "bdrouter_http_request_duration_seconds", Help: "Time from the request header to the end of the answer.",
			Buckets: []float64{0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300},
		}, []string{"surface", "route"}),
		inFlight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "bdrouter_http_requests_in_flight", Help: "HTTP requests being served.",
		}, []string{"surface"}),
	}
	registry.MustRegister(m.requests, m.duration, m.inFlight)
	return m
}
