// Package staff holds the accounts of the people who run the platform. It shares no table, session
// or key with the accounts of customers (docs/SECURITY.md, section 4.2; ADR-31).
package staff

import (
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// Deps are what the service works with.
type Deps struct {
	Pool      *pgxpool.Pool
	Sessions  config.Sessions
	TOTPKeys  config.Keys
	Passwords *crypto.Passwords
	Throttle  *ratelimit.Throttle
	Events    *securityevents.Recorder
	Log       *slog.Logger
}

// Service works on staff accounts.
type Service struct {
	Deps
	tokens, codes crypto.Hasher
	totp          *crypto.Sealer
	alerts        *prometheus.CounterVec
}

// New returns the service of a process that serves the Admin API.
func New(d Deps, registry prometheus.Registerer) *Service {
	s := &Service{
		Deps:   d,
		tokens: crypto.NewHasher(d.Sessions.Key, crypto.ForSessions),
		codes:  crypto.NewHasher(d.Sessions.Key, crypto.ForRecoveryCodes),
		totp:   crypto.NewSealer(d.TOTPKeys, crypto.ForTOTPSecrets),
		alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_staff_alerts_total",
			Help: "Events of staff accounts that a second person must look at.",
		}, []string{"event"}),
	}
	registry.MustRegister(s.alerts)
	return s
}

// Limits of the second factor. Whoever is asked for a code knew the password.
const (
	// PendingLifetime is how long a session waits for its second factor.
	PendingLifetime = 10 * time.Minute

	// CodeStaysFresh is how long after the second factor a password alone proves who is asking.
	CodeStaysFresh = 10 * time.Minute

	// After FailedCodesForAlert wrong codes in a row the sessions that wait end, with an alert. From
	// MaxFailedCodes on no code is accepted until "bdrouter staff reset-password" was run.
	FailedCodesForAlert = 10
	MaxFailedCodes      = 50
)

// Session is the login of a request. Its role is read from the database with every request.
type Session struct {
	ID            uuid.UUID
	User          User
	MFAVerifiedAt *time.Time

	tokenHash []byte // the token of the request. A statement that replaces it compares it.
}

// User is a staff user as the Admin API shows it.
type User struct {
	ID            uuid.UUID  `json:"id"`
	Email         string     `json:"email"`
	Role          Role       `json:"role"`
	Status        string     `json:"status"`
	TOTPConfirmed bool       `json:"totp_confirmed"`
	LastLoginAt   *time.Time `json:"last_login_at"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// Me is the answer of GET /me.
type Me struct {
	ID          uuid.UUID    `json:"id"`
	Email       string       `json:"email"`
	Role        Role         `json:"role"`
	Status      string       `json:"status"`
	LastLoginAt *time.Time   `json:"last_login_at"`
	Permissions []Permission `json:"permissions"`
}

// Me returns the profile of the caller.
func (s Session) Me() Me {
	return Me{
		ID: s.User.ID, Email: s.User.Email, Role: s.User.Role, Status: s.User.Status,
		LastLoginAt: s.User.LastLoginAt, Permissions: s.User.Role.Permissions(),
	}
}

// SessionView is a session as its user sees it.
type SessionView struct {
	ID         uuid.UUID `json:"id"`
	IP         *string   `json:"ip"`
	UserAgent  *string   `json:"user_agent"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Current    bool      `json:"current"`
}

// Credentials are the body of POST /auth/login.
type Credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// LoginResult is the answer to a password. Without a confirmed factor the next step is to enrol one.
type LoginResult struct {
	MFARequired   bool `json:"mfa_required"` // always true
	TOTPConfirmed bool `json:"totp_confirmed"`
}

// SecondFactor is a code of the authenticator or a recovery code. Exactly one is set.
type SecondFactor struct {
	Code         string `json:"code"`
	RecoveryCode string `json:"recovery_code"`
}

// Enrollment is a TOTP secret, which is shown once.
type Enrollment struct {
	Secret     string `json:"secret"`
	OtpauthURI string `json:"otpauth_uri"`
}

// Reauthentication proves again who is asking.
type Reauthentication struct {
	CurrentPassword string `json:"current_password"`
	Code            string `json:"code"`
	RecoveryCode    string `json:"recovery_code"`
}

// Filter selects staff users. An empty field selects all.
type Filter struct{ Role, Status string }

// NewUser is the body of POST /staff.
type NewUser struct {
	Email string `json:"email"`
	Role  Role   `json:"role"`
}

// Created is a new staff user with a generated password, which is shown once.
type Created struct {
	User
	InitialPassword string `json:"initial_password"`
}

// Change is the body of PATCH /staff/{id}. Neither field accepts null.
type Change struct {
	Role   webapi.Field[Role]   `json:"role"`
	Status webapi.Field[string] `json:"status"`
}
