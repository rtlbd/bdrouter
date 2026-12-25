// Package securityevents records security signals that are no changes: refused logins, refused
// second factors, bursts of failed API keys (docs/SECURITY.md, section 14.2).
package securityevents

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/clientip"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// Kind is one of the kinds that the table accepts.
type Kind string

// The kinds.
const (
	LoginFailed        Kind = "login_failed"
	MFAFailed          Kind = "mfa_failed"
	KeyAuthFailedBurst Kind = "key_auth_failed_burst"
	SessionRevoked     Kind = "session_revoked"
	StaffLogin         Kind = "staff_login"
	PermissionDenied   Kind = "permission_denied"
)

// The values of ActorType.
const (
	User   = "user"
	Staff  = "staff"
	System = "system"
)

// Event is one signal. Detail is a small object without a secret and without an email address
// that somebody typed.
type Event struct {
	Kind      Kind
	ActorType string     // the surface, also when nobody knows who it was
	ActorID   *uuid.UUID // nil when nobody knows who it was
	OrgID     *uuid.UUID
	IP        netip.Addr
	Detail    map[string]any
}

// Execer is a pool, a connection or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Write stores an event with the caller's transaction, for an event that belongs to a change,
// such as a revoked session.
func Write(ctx context.Context, db Execer, e Event) error {
	detail := []byte("{}")
	if e.Detail != nil {
		var err error
		if detail, err = json.Marshal(e.Detail); err != nil {
			return fmt.Errorf("security event %s: %w", e.Kind, err)
		}
	}
	var ip any
	if e.IP.IsValid() {
		ip = e.IP
	}
	_, err := db.Exec(ctx, `INSERT INTO security_events (id, kind, actor_type, actor_id, org_id, ip, detail)
	                        VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)`,
		ids.New(), string(e.Kind), e.ActorType, e.ActorID, e.OrgID, ip, string(detail))
	if err != nil {
		return fmt.Errorf("security event %s: %w", e.Kind, err)
	}
	return nil
}

// Recorder stores the events of refused requests. A refusal rolls its transaction back or has
// none, and it must not turn into another answer because its event cannot be stored.
type Recorder struct {
	db     Execer
	log    *slog.Logger
	alerts *prometheus.CounterVec
	events *prometheus.CounterVec

	mu          sync.Mutex // for the two tables; never held during a statement
	keyFailures *windows[netip.Prefix]
	mfaFailures *windows[uuid.UUID]
}

// NewRecorder returns a recorder. A process has one, or one for each role that it works with (On).
func NewRecorder(pool *pgxpool.Pool, log *slog.Logger, registry prometheus.Registerer) *Recorder {
	r := &Recorder{db: pool, log: log, keyFailures: newWindows[netip.Prefix](burstWindow), mfaFailures: newWindows[uuid.UUID](mfaWindow), alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bdrouter_security_alerts_total",
		Help: "Security signals that staff must look at.",
	}, []string{"event"}), events: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bdrouter_security_events_total",
		Help: "Security events by kind.",
	}, []string{"kind", "actor_type"})}
	registry.MustRegister(r.alerts, r.events)
	return r
}

// On returns a recorder with the same metrics that stores its events with another pool: the
// database takes the events of staff from the role of staff only.
func (r *Recorder) On(pool *pgxpool.Pool) *Recorder {
	return &Recorder{db: pool, log: r.log, keyFailures: newWindows[netip.Prefix](burstWindow), mfaFailures: newWindows[uuid.UUID](mfaWindow),
		alerts: r.alerts, events: r.events}
}

// storeTimeout bounds the delay of an answer by a slow database.
const storeTimeout = 2 * time.Second

// Many failures of one origin in a short time are a signal of their own. Working defaults.
const (
	burstFailures = 20 // refused keys of an IPv4 address or an IPv6 /64; a /48 has clientip.WideShare times as many
	burstWindow   = time.Minute

	mfaFailures = 5 // wrong second factors of one staff user
	mfaWindow   = 10 * time.Minute
)

// Record stores an event outside every transaction. A failure is an alert. Repeated wrong second
// factors of a staff user are one too: somebody knows the password.
func (r *Recorder) Record(ctx context.Context, e Event) {
	r.events.WithLabelValues(string(e.Kind), e.ActorType).Inc()
	if e.Kind == MFAFailed && e.ActorType == Staff && e.ActorID != nil && r.manyMFAFailures(*e.ActorID) {
		r.alert("staff_mfa_failures", "staff_user_id", e.ActorID.String(), "failures", mfaFailures)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := Write(ctx, r.db, e); err != nil {
		r.alert("event_not_stored", "kind", string(e.Kind), "error", err.Error())
	}
}

func (r *Recorder) manyMFAFailures(staffUser uuid.UUID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.mfaFailures.add(staffUser)
	if w.reported || w.count < mfaFailures {
		return false
	}
	w.reported = true
	return true
}

// KeyFailed counts an API key that was refused with 401. It stores one key_auth_failed_burst for
// each address and window with many failures, and touches the database for nothing else. prefix is
// the public part of a well-formed key, or "". An event that cannot be stored is an alert, as with
// Record.
func (r *Recorder) KeyFailed(ctx context.Context, ip netip.Addr, prefix string) {
	if detail := r.keyBurst(ip, prefix); detail != nil {
		r.Record(ctx, Event{Kind: KeyAuthFailedBurst, ActorType: User, IP: ip, Detail: detail})
	}
}

// keyBurst counts a failure for the networks of an address. It returns the detail of an event when
// this failure makes a burst that no event of the present windows tells about.
func (r *Recorder) keyBurst(ip netip.Addr, prefix string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	reported := false
	var bursts []*window[netip.Prefix]
	for i, network := range clientip.Networks(ip) {
		limit := burstFailures
		if i > 0 {
			limit *= clientip.WideShare
		}
		w := r.keyFailures.add(network)
		if prefix != "" && w.count <= limit {
			if w.prefixes == nil {
				w.prefixes = map[string]struct{}{}
			}
			w.prefixes[strings.Clone(prefix)] = struct{}{} // not the header that it is a part of
		}
		reported = reported || w.reported
		if w.count >= limit && !w.reported {
			bursts = append(bursts, w)
		}
	}
	if reported || len(bursts) == 0 {
		return nil
	}
	for _, w := range bursts {
		w.reported = true
	}
	widest := bursts[len(bursts)-1]
	return map[string]any{
		"failures": widest.count, "prefixes": len(widest.prefixes), "window_seconds": int(burstWindow.Seconds()),
	}
}

func (r *Recorder) alert(event string, attrs ...any) {
	r.alerts.WithLabelValues(event).Inc()
	r.log.Error("security alert", append([]any{"event", event}, attrs...)...)
}
