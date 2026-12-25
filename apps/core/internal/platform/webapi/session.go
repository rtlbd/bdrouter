package webapi

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// CSRFHeader carries the CSRF token of a session, in answers and in requests.
const CSRFHeader = "X-Csrf-Token"

// Need is the session that an operation needs: a value of x-bdrouter-session in api/openapi.
type Need string

// The values of Need.
const (
	None     Need = "none"
	Optional Need = "optional" // the handler calls Authenticate itself when it needs the session
	Pending  Need = "pending"  // a session that awaits the second factor
	Any      Need = "any"
	Full     Need = "full"
)

// Sessions connects the requests of one surface with its sessions. S is the session type of
// the surface; customers and staff have different ones, so that neither fits the other.
type Sessions[S any] struct {
	SessionOptions[S]
	csrf   crypto.Hasher
	origin *http.CrossOriginProtection
}

// SessionOptions describe the sessions of a surface.
type SessionOptions[S any] struct {
	Cookie   string // starts with __Host-, so that a browser accepts it for this origin only
	SameSite http.SameSite
	Keys     config.Sessions
	Console  *url.URL // the origin of the pages that call the API

	// Find returns the session of a token, and whether its login is complete. It returns
	// problem.Unauthenticated for a token without a valid session.
	Find func(ctx context.Context, token string) (session S, complete bool, err error)
	Log  *slog.Logger
}

// NewSessions returns the sessions of a surface.
func NewSessions[S any](o SessionOptions[S]) (*Sessions[S], error) {
	s := &Sessions[S]{SessionOptions: o, csrf: crypto.NewHasher(o.Keys.CSRFKey, crypto.ForCSRF), origin: http.NewCrossOriginProtection()}
	if err := s.origin.AddTrustedOrigin(o.Console.String()); err != nil {
		return nil, fmt.Errorf("trust the origin of the console: %w", err)
	}
	return s, nil
}

// Handler serves an operation. It refuses requests from other sites, finds the session that
// the operation needs, and writes the error that the function returns. The function gets the
// zero S with None and Optional.
func (s *Sessions[S]) Handler(need Need, serve func(http.ResponseWriter, *http.Request, S) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := s.handle(w, r, need, serve)
		if err != nil {
			problem.Write(w, r, s.Log, err)
		}
	})
}

func (s *Sessions[S]) handle(w http.ResponseWriter, r *http.Request, need Need, serve func(http.ResponseWriter, *http.Request, S) error) error {
	// Browsers say where a request comes from. The token below protects sessions as well; this
	// check also protects the login, which has no session yet.
	if s.origin.Check(r) != nil {
		return problem.CSRFFailed
	}
	var session S
	if need != None && need != Optional {
		var err error
		if session, err = s.Authenticate(r, need); err != nil {
			return err
		}
	}
	return serve(w, r, session)
}

// Authenticate returns the session of a request. A request that changes something must carry
// the CSRF token of the session.
func (s *Sessions[S]) Authenticate(r *http.Request, need Need) (S, error) {
	var none S
	token := s.Token(r)
	if token == "" {
		return none, problem.Unauthenticated
	}
	session, complete, err := s.Find(r.Context(), token)
	if err != nil {
		return none, err
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead &&
		subtle.ConstantTimeCompare([]byte(r.Header.Get(CSRFHeader)), []byte(s.csrf.Text(token))) != 1 {
		return none, problem.CSRFFailed
	}
	switch {
	case need == Full && !complete:
		return none, problem.MFARequired
	case need == Pending && complete:
		return none, problem.Conflict.With("The login is complete already.")
	}
	return session, nil
}

// Token returns the session token of a request, or "".
func (s *Sessions[S]) Token(r *http.Request) string {
	cookie, err := r.Cookie(s.Cookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

// Start gives the browser a new token: after a login, and after every change of the token. The
// header with the CSRF token goes with it.
func (s *Sessions[S]) Start(w http.ResponseWriter, token string) {
	s.setCookie(w, token, s.Keys.Lifetime)
	s.ShowCSRF(w, token)
}

// ShowCSRF sends the CSRF token that belongs to a session token.
func (s *Sessions[S]) ShowCSRF(w http.ResponseWriter, token string) {
	w.Header().Set(CSRFHeader, s.csrf.Text(token))
}

// End takes the token from the browser.
func (s *Sessions[S]) End(w http.ResponseWriter) { s.setCookie(w, "", -1) }

func (s *Sessions[S]) setCookie(w http.ResponseWriter, token string, lifetime time.Duration) {
	age := int(lifetime / time.Second)
	if lifetime < 0 {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // every attribute is set; SameSite is Lax or Strict
		Name: s.Cookie, Value: token, Path: "/", MaxAge: age, Secure: true, HttpOnly: true, SameSite: s.SameSite,
	})
}
