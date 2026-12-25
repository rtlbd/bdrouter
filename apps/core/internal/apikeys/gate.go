package apikeys

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
)

// MaxCacheAge is how long a cached entry is believed, whatever lifetime Valkey reports. It is the
// longest time in which a revoked key or a suspended organization can go on.
const MaxCacheAge = 30 * time.Second

// ErrInvalid is the one answer to every key that does not authenticate. It does not say
// why, so that nobody can use the API to find out which key prefixes exist.
var ErrInvalid = errors.New("invalid API key")

// Why the gate refuses a key, besides ErrInvalid. The first one that applies, in this order.
var (
	ErrNotPermitted   = errors.New("the key may not be used for this or from this address") // 403 permission_denied
	ErrSuspended      = errors.New("the organization is suspended or closed")               // 403 account_suspended
	ErrWalletInactive = errors.New("the wallet is not active")                              // 403 wallet_inactive
	ErrNoBalance      = errors.New("the wallet has nothing available")                      // 402 insufficient_balance
)

// The scopes of a key.
const (
	ScopeInference  = "inference"
	ScopeModelsRead = "models.read"
)

// Access is what an accepted key may do.
type Access struct {
	ratelimit.Caller
	KeyPrefix     string
	WalletID      uuid.UUID // of the organization, for the hold; always set with ScopeInference
	Currency      string    // of the wallet, for the price
	AllowedModels []string  // nil for all
}

// MayUse reports whether the key may use a model.
func (a Access) MayUse(modelSlug string) bool {
	if a.AllowedModels == nil {
		return true
	}
	for _, slug := range a.AllowedModels {
		if slug == modelSlug {
			return true
		}
	}
	return false
}

// Gate authenticates the callers of the Inference API. It looks in the sealed cache first and in
// PostgreSQL when the cache has no entry that it can believe, or is away.
type Gate struct {
	pool    *pgxpool.Pool
	client  valkey.Client
	peppers config.Keys
	seal    crypto.Hasher
	log     *slog.Logger
	alerts  *prometheus.CounterVec
	lookups *prometheus.CounterVec
	pause   atomic.Int64 // Valkey is not asked before this time, in Unix nanoseconds
}

// NewGate returns the gate of an edge process.
func NewGate(pool *pgxpool.Pool, client valkey.Client, peppers config.Keys, cacheKey config.Secret, log *slog.Logger,
	registry prometheus.Registerer) *Gate {
	g := &Gate{
		pool: pool, client: client, peppers: peppers, seal: crypto.NewHasher(cacheKey, crypto.ForAuthCache), log: log,
		alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_apikeys_alerts_total",
			Help: "Events of API key authentication that staff must look at.",
		}, []string{"event"}),
		lookups: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_apikeys_cache_total",
			Help: "Lookups in the authentication cache by result.",
		}, []string{"result"}),
	}
	registry.MustRegister(g.alerts, g.lookups)
	return g
}

// Check verifies a presented key, its scope and the address, and then the organization and its wallet.
// ErrInvalid covers a malformed, an unknown, a wrong, a revoked and an expired key. The wallet matters
// only for ScopeInference: the rest costs nothing, and a customer without credit may see which models
// there are. It can only refuse here; the statement that places the hold decides. A key that was verified
// with the previous pepper gets a hash of the current one. last_used_at is written by the outbox consumer.
func (g *Gate) Check(ctx context.Context, presented, scope string, ip netip.Addr) (Access, error) {
	key, err := Parse(presented)
	if err != nil {
		return Access{}, ErrInvalid
	}
	prefix := key.Prefix()
	e, found := g.fromCache(ctx, prefix)
	if !found {
		read := time.Now() // before the read, so that a slow one does not make the entry younger
		if e, err = g.fromDatabase(ctx, prefix); err != nil {
			return Access{}, err
		}
		if !e.matches(key, g.peppers) {
			return Access{}, ErrInvalid
		}
		if e.PepperVersion != g.peppers.Version && e.live(time.Now()) {
			g.rehash(ctx, key, &e)
		}
		// Only a key that was presented in full gets here: nobody fills the cache with prefixes.
		g.toCache(ctx, prefix, e, read)
	} else if !e.matches(key, g.peppers) {
		return Access{}, ErrInvalid
	}
	if err := e.check(time.Now(), scope, ip); err != nil {
		return Access{}, err
	}
	access := Access{
		Caller: ratelimit.Caller{
			KeyID: e.KeyID, OrgID: e.OrgID,
			Key: ratelimit.Caps{Requests: e.KeyRPM, Tokens: e.KeyTPM},
			Org: ratelimit.Caps{Requests: e.OrgRPM, Tokens: e.OrgTPM, Concurrent: e.OrgConcurrent},
		},
		KeyPrefix: prefix, Currency: e.Currency, AllowedModels: e.AllowedModels,
	}
	if e.WalletID != nil {
		access.WalletID = *e.WalletID
	}
	return access, nil
}

// entry is what Core knows about a key: the row and what belongs to its organization. It is the payload
// of the cache, so a changed meaning of a field needs another sealVersion.
type entry struct {
	KeyID         uuid.UUID      `json:"key_id"`
	OrgID         uuid.UUID      `json:"org_id"`
	SecretHash    []byte         `json:"secret_hash"`
	PepperVersion int            `json:"pepper_version"`
	Status        string         `json:"status"`
	ExpiresAt     *time.Time     `json:"expires_at"`
	Scopes        []string       `json:"scopes"`
	AllowedModels []string       `json:"allowed_models"` // nil for all; an empty list allows nothing
	AllowedIPs    []netip.Prefix `json:"allowed_ips"`    // the same
	KeyRPM        *int64         `json:"key_rpm"`
	KeyTPM        *int64         `json:"key_tpm"`
	OrgRPM        *int64         `json:"org_rpm"`
	OrgTPM        *int64         `json:"org_tpm"`
	OrgConcurrent *int64         `json:"org_concurrent"`
	OrgActive     bool           `json:"org_active"`
	WalletID      *uuid.UUID     `json:"wallet_id"` // nil without a wallet, which no organization is
	Currency      string         `json:"currency"`
	WalletActive  bool           `json:"wallet_active"`
	HasBalance    bool           `json:"has_balance"`
}

// matches compares the secret in constant time. An entry of an unknown prefix or of a pepper that this
// process does not have costs the same and never matches.
func (e entry) matches(key Key, peppers config.Keys) bool {
	pepper, stored := peppers.Current, e.SecretHash
	switch {
	case e.PepperVersion == peppers.Version:
	case e.PepperVersion == peppers.Version-1 && peppers.Previous.Reveal() != "":
		pepper = peppers.Previous
	default:
		stored = nil
	}
	known := len(stored) == sha256.Size
	if !known {
		stored = make([]byte, sha256.Size)
	}
	return key.Matches(pepper, stored) && known
}

// live reports whether the key itself is usable.
func (e entry) live(now time.Time) bool {
	return e.Status == "active" && (e.ExpiresAt == nil || now.Before(*e.ExpiresAt))
}

// check returns the first refusal, for a key whose secret was right.
func (e entry) check(now time.Time, scope string, ip netip.Addr) error {
	ip = ip.Unmap()
	switch {
	case !e.live(now):
		return ErrInvalid
	case !slices.Contains(e.Scopes, scope),
		e.AllowedIPs != nil && !slices.ContainsFunc(e.AllowedIPs, func(p netip.Prefix) bool { return p.Contains(ip) }):
		return ErrNotPermitted
	case !e.OrgActive:
		return ErrSuspended
	case scope == ScopeInference:
		return e.account()
	}
	return nil
}

// account returns why no key of the organization may be used now, or nil.
func (e entry) account() error {
	switch {
	case !e.OrgActive:
		return ErrSuspended
	case e.WalletID == nil || !e.WalletActive:
		return ErrWalletInactive
	case !e.HasBalance:
		return ErrNoBalance
	}
	return nil
}

const lookupEntry = `
SELECT k.id, k.org_id, k.secret_hash, k.pepper_version, ` + effectiveStatus + `, k.expires_at, k.scopes, k.allowed_models,
       k.allowed_ips, k.rpm_limit, k.tpm_limit, l.rpm_limit, l.tpm_limit, l.max_concurrent_requests, o.status = 'active',
       w.id, coalesce(w.currency, ''), coalesce(w.status = 'active', false), coalesce(w.balance_micros > w.reserved_micros, false)
  FROM api_keys k
  JOIN organizations o ON o.id = k.org_id
  LEFT JOIN org_limits l ON l.org_id = k.org_id
  LEFT JOIN wallets w ON w.org_id = k.org_id
 WHERE k.key_prefix = $1`

// fromDatabase returns the zero entry, which matches no key, for an unknown prefix.
func (g *Gate) fromDatabase(ctx context.Context, prefix string) (e entry, err error) {
	err = g.pool.QueryRow(ctx, lookupEntry, prefix).Scan(&e.KeyID, &e.OrgID, &e.SecretHash, &e.PepperVersion, &e.Status, &e.ExpiresAt,
		&e.Scopes, &e.AllowedModels, &e.AllowedIPs, &e.KeyRPM, &e.KeyTPM, &e.OrgRPM, &e.OrgTPM, &e.OrgConcurrent, &e.OrgActive,
		&e.WalletID, &e.Currency, &e.WalletActive, &e.HasBalance)
	if errors.Is(err, pgx.ErrNoRows) {
		return entry{}, nil
	}
	if err != nil {
		return entry{}, fmt.Errorf("look up the API key: %w", err)
	}
	return e, nil
}

// rehash replaces a hash of the previous pepper, now that the secret is known. A failure does not refuse
// the request: the next one tries again. It never waits for somebody who is changing the key.
func (g *Gate) rehash(ctx context.Context, key Key, e *entry) {
	hash := key.Hash(g.peppers.Current)
	tag, err := g.pool.Exec(ctx, `
		UPDATE api_keys SET secret_hash = $4, pepper_version = $5 WHERE id = (
		    SELECT id FROM api_keys WHERE id = $1 AND secret_hash = $2 AND pepper_version = $3
		       FOR NO KEY UPDATE SKIP LOCKED)`, e.KeyID, e.SecretHash, e.PepperVersion, hash, g.peppers.Version)
	if err != nil {
		g.log.Warn("an API key keeps the hash of the previous pepper", "key_prefix", key.Prefix(), "error", err.Error())
		return
	}
	if tag.RowsAffected() == 1 {
		e.SecretHash, e.PepperVersion = hash, g.peppers.Version
	}
}

// Invalidator removes entries from the cache. The process that has it can delete and nothing else: it
// has no key to make an entry.
type Invalidator struct {
	client valkey.Client
	log    *slog.Logger
	alerts *prometheus.CounterVec
}

// NewInvalidator returns the invalidator of a process that changes keys.
func NewInvalidator(client valkey.Client, log *slog.Logger, registry prometheus.Registerer) *Invalidator {
	i := &Invalidator{client: client, log: log, alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bdrouter_apikeys_invalidation_alerts_total",
		Help: "Cache entries that could not be removed and live on until their maximum age.",
	}, []string{"event"})}
	registry.MustRegister(i.alerts)
	return i
}

// Forget removes the entry of a prefix. Call it after the commit. A failure is an alert and not an
// error for the customer: the change is made, and the entry ends by itself.
func (i *Invalidator) Forget(ctx context.Context, prefix string) {
	// The caller may have gone, and the change is made all the same.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), valkey.Timeout)
	defer cancel()
	if err := i.client.Do(ctx, i.client.B().Del().Key(cacheKey(prefix)).Build()).Error(); err != nil {
		i.alerts.WithLabelValues("not_invalidated").Inc()
		i.log.Error("apikeys alert", "event", "not_invalidated", "key_prefix", prefix, "error", err.Error())
	}
}
