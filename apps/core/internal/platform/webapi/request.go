// Package webapi has what the Management API and the Admin API share: reading requests,
// pages, cookies, sessions and the protection against forged requests
// (docs/API_SPECIFICATION.md, sections 2.6, 2.7, 4.1 and 4.2).
package webapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/clientip"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// maxBody bounds a request body of the two APIs. Every one of them is a small form, so the
// limit is far below that of an inference request.
const maxBody = 64 << 10

// Body reads the JSON object of a request into T, and returns its bytes for the comparison of
// an Idempotency-Key. An unknown field and a value of the wrong type are validation errors.
// The caller checks the values.
func Body[T any](r *http.Request) (value T, raw []byte, err error) {
	raw, err = read(r)
	if err != nil {
		return value, nil, err
	}
	return decode[T](raw)
}

// OptionalBody is Body for an operation whose body may be left out. The value is then the zero T.
func OptionalBody[T any](r *http.Request) (value T, raw []byte, err error) {
	raw, err = read(r)
	if err != nil || len(raw) == 0 {
		return value, nil, err
	}
	return decode[T](raw)
}

func read(r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || len(raw) > maxBody {
		return nil, problem.TooLarge
	}
	if err != nil {
		return nil, problem.Malformed.With("The body could not be read.")
	}
	return raw, nil
}

func decode[T any](raw []byte) (value T, _ []byte, err error) {
	if !utf8.Valid(raw) || !json.Valid(raw) || !bytes.HasPrefix(bytes.TrimLeft(raw, " \t\r\n"), []byte("{")) {
		return value, nil, problem.Malformed.With("The body must be a JSON object.")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) {
			return value, nil, problem.Invalid(wrongType.Field, "Has the wrong type.")
		}
		if name, found := strings.CutPrefix(err.Error(), "json: unknown field "); found {
			name, _ = strconv.Unquote(name)
			return value, nil, problem.Invalid(shorten(name, 64), "Is not a field of this request.")
		}
		return value, nil, problem.Invalid("", "A value has the wrong form.") // for example a time
	}
	return value, raw, nil
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// Field is a field of a PATCH request. A field that is left out keeps its value; null is a
// value of its own.
type Field[T any] struct {
	Set   bool
	Value *T // nil for null
}

// UnmarshalJSON is called only when the field is there.
func (o *Field[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	return json.Unmarshal(data, &o.Value)
}

// PathID returns an id of the path. A text that is no id names nothing.
func PathID(r *http.Request, name string) (uuid.UUID, error) {
	text := r.PathValue(name)
	id, err := uuid.Parse(text)
	if err != nil || len(text) != 36 { // Parse also takes other spellings
		return uuid.Nil, problem.NotFound
	}
	return id, nil
}

// IdempotencyKey returns the key of a request, or "" when it has none.
func IdempotencyKey(r *http.Request) (string, error) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) == 0 {
		return "", nil
	}
	key := values[0]
	if len(values) > 1 || key == "" || len(key) > 255 || strings.ContainsFunc(key, func(c rune) bool { return c < '!' || c > '~' }) {
		return "", problem.Invalid("Idempotency-Key", "Must have from 1 to 255 visible ASCII characters.")
	}
	return key, nil
}

// NoContent answers 204.
func NoContent(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// Client is where a request came from. It is stored with sessions, audit rows and security
// events, and it is personal data.
type Client struct {
	IP        netip.Addr // may be invalid, which is stored as null
	UserAgent string
}

// ClientOf returns the origin of a request.
func ClientOf(r *http.Request, trusted []netip.Prefix) Client {
	const longest = 256
	agent := strings.Map(func(c rune) rune {
		if c < ' ' || c == 0x7f || c == utf8.RuneError {
			return -1
		}
		return c
	}, r.UserAgent())
	return Client{IP: clientip.Of(r, trusted), UserAgent: shorten(agent, longest)}
}

// Query reads the parameters of a list. It collects the errors for Err.
type Query struct {
	values url.Values
	check  problem.Check
}

// ReadQuery starts reading the query of a request.
func ReadQuery(r *http.Request) *Query { return &Query{values: r.URL.Query()} }

// Err returns the refusal of the parameters that are not valid.
func (q *Query) Err() error { return q.check.Err() }

// Text returns a parameter with at most longest characters, or "" when it is missing.
func (q *Query) Text(name string, longest int) string {
	v := q.values.Get(name)
	q.check.Text(name, v, 0, longest)
	return v
}

// One returns a parameter that has one of the given values, or "" when it is missing.
func (q *Query) One(name string, values ...string) string {
	v := q.values.Get(name)
	q.check.That(v == "" || slices.Contains(values, v), name, "Must be one of "+strings.Join(values, ", ")+".")
	return v
}

// ID returns an id, or nil when it is missing.
func (q *Query) ID(name string) *uuid.UUID {
	v := q.values.Get(name)
	if v == "" {
		return nil
	}
	id, err := uuid.Parse(v)
	if !q.check.That(err == nil && len(v) == 36, name, "Must be a UUID.") {
		return nil
	}
	return &id
}

// Bool returns true, false, or nil when the parameter is missing.
func (q *Query) Bool(name string) *bool {
	v := q.One(name, "true", "false")
	if v == "" {
		return nil
	}
	is := v == "true"
	return &is
}

// Time returns a time, or nil when the parameter is missing.
func (q *Query) Time(name string) *time.Time {
	v := q.values.Get(name)
	if v == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339, v)
	if !q.check.That(err == nil, name, "Must be an RFC 3339 time.") {
		return nil
	}
	return &at
}

// Page is a part of a list that is ordered from the newest to the oldest id.
type Page struct {
	Limit  int
	Before uuid.UUID // the last id of the page before; the largest possible one for the first page
}

const (
	defaultLimit = 50
	largestLimit = 200
)

// Page reads limit and cursor. A query of a page selects ids below Before, orders them
// downwards and takes Limit+1 rows; ListOf then knows whether there is a next page.
func (q *Query) Page() Page {
	p := Page{Limit: defaultLimit, Before: uuid.Max}
	if v := q.values.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if q.check.That(err == nil && n >= 1 && n <= largestLimit, "limit", "Must be a number from 1 to 200.") {
			p.Limit = n
		}
	}
	if v := q.values.Get("cursor"); v != "" {
		raw, err := base64.RawURLEncoding.DecodeString(v)
		id, idErr := uuid.FromBytes(raw)
		if q.check.That(err == nil && idErr == nil, "cursor", "Is not the cursor of a page.") {
			p.Before = id
		}
	}
	return p
}

// List is the answer to a request for a page.
type List[T any] struct {
	Data       []T     `json:"data"`
	NextCursor *string `json:"next_cursor"`
}

// ListOf makes the answer from at most Limit+1 rows.
func ListOf[T any](rows []T, p Page, id func(T) uuid.UUID) List[T] {
	list := List[T]{Data: rows}
	if list.Data == nil {
		list.Data = []T{} // null is not a list
	}
	if len(rows) > p.Limit {
		list.Data = rows[:p.Limit]
		last := id(list.Data[p.Limit-1])
		cursor := base64.RawURLEncoding.EncodeToString(last[:])
		list.NextCursor = &cursor
	}
	return list
}
