package apikeys

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

// Service manages the keys of organizations. Every method is limited to the organization that it
// is given; a key of another one is problem.NotFound.
type Service struct {
	pool        *pgxpool.Pool
	peppers     config.Keys
	invalidator *Invalidator
	mail        *notify.Queue
	mostActive  int64
}

// NewService returns the service of a process that serves the Management API. An organization has at most
// mostActive keys that work.
func NewService(pool *pgxpool.Pool, peppers config.Keys, invalidator *Invalidator, mail *notify.Queue, mostActive int64) *Service {
	return &Service{pool: pool, peppers: peppers, invalidator: invalidator, mail: mail, mostActive: mostActive}
}

// View is a key as the Management API shows it.
type View struct {
	ID            uuid.UUID  `json:"id"`
	Name          string     `json:"name"`
	CreatedBy     uuid.UUID  `json:"created_by"`
	CreatedAt     time.Time  `json:"created_at"`
	KeyPrefix     string     `json:"key_prefix"`
	Last4         string     `json:"last4"`
	Status        string     `json:"status"` // expired also when the job has not marked the row yet
	Scopes        []string   `json:"scopes"`
	AllowedModels []string   `json:"allowed_models"` // nil for all
	AllowedIPs    []string   `json:"allowed_ips"`    // nil for all
	RPMLimit      *int64     `json:"rpm_limit"`
	TPMLimit      *int64     `json:"tpm_limit"`
	ExpiresAt     *time.Time `json:"expires_at"`
	LastUsedAt    *time.Time `json:"last_used_at"`
	RevokedAt     *time.Time `json:"revoked_at"`
}

// Issued is a new key with its text, which is shown once.
type Issued struct {
	View
	Key string `json:"key"`
}

// Change is the body of a creation and of an edit. A creation needs a name; its other fields may be
// left out. null is refused for the name and the scopes, and means "no restriction" elsewhere.
type Change struct {
	Name          webapi.Field[string]    `json:"name"`
	Scopes        webapi.Field[[]string]  `json:"scopes"`
	AllowedModels webapi.Field[[]string]  `json:"allowed_models"`
	AllowedIPs    webapi.Field[[]string]  `json:"allowed_ips"`
	RPMLimit      webapi.Field[int64]     `json:"rpm_limit"`
	TPMLimit      webapi.Field[int64]     `json:"tpm_limit"`
	ExpiresAt     webapi.Field[time.Time] `json:"expires_at"`
}

// By is the user who changes a key, for the audit log and the notice.
type By struct {
	UserID uuid.UUID
	Email  string // where the notice of a new key goes
	Client webapi.Client
}

// Proof shows that the user was asked for the password again. A key lives longer than the session that
// made it, so a stolen session must not be enough to get one (docs/SECURITY.md, section 5.3).
type Proof interface {
	// Hold is the first statement of the transaction. The change must not be made when it fails.
	Hold(ctx context.Context, tx pgx.Tx) error
}

// effectiveStatus is the status of the row k. Expiry does not wait for the job that marks it.
const effectiveStatus = `CASE WHEN k.status = 'active' AND k.expires_at <= now() THEN 'expired' ELSE k.status END`

const viewColumns = `k.id, k.name, k.created_by, k.created_at, k.key_prefix, k.last4, ` + effectiveStatus + `, k.scopes,
	k.allowed_models, k.allowed_ips, k.rpm_limit, k.tpm_limit, k.expires_at, k.last_used_at, k.revoked_at`

func scanView(row pgx.CollectableRow) (v View, err error) {
	var networks []netip.Prefix
	err = row.Scan(&v.ID, &v.Name, &v.CreatedBy, &v.CreatedAt, &v.KeyPrefix, &v.Last4, &v.Status, &v.Scopes,
		&v.AllowedModels, &networks, &v.RPMLimit, &v.TPMLimit, &v.ExpiresAt, &v.LastUsedAt, &v.RevokedAt)
	if networks != nil {
		v.AllowedIPs = make([]string, len(networks))
		for i, n := range networks {
			v.AllowedIPs[i] = n.String() // the spelling of apply, so that the two compare
		}
	}
	v.CreatedAt = v.CreatedAt.UTC()
	for _, at := range []*time.Time{v.ExpiresAt, v.LastUsedAt, v.RevokedAt} {
		if at != nil {
			*at = at.UTC()
		}
	}
	return v, err
}

// one runs a query that returns the columns of one key.
func one(ctx context.Context, db querier, sql string, args ...any) (View, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return View{}, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, scanView)
	if errors.Is(err, pgx.ErrNoRows) {
		return View{}, problem.NotFound
	}
	return v, err
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// List returns the keys of an organization, revoked ones included, newest first.
func (s *Service) List(ctx context.Context, orgID uuid.UUID, status string, page webapi.Page) (webapi.List[View], error) {
	rows, err := s.pool.Query(ctx, `SELECT `+viewColumns+` FROM api_keys k
		WHERE k.org_id = $1 AND k.id < $2 AND ($3 = '' OR `+effectiveStatus+` = $3) ORDER BY k.id DESC LIMIT $4`,
		orgID, page.Before, status, page.Limit+1)
	if err != nil {
		return webapi.List[View]{}, fmt.Errorf("list the API keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, scanView)
	if err != nil {
		return webapi.List[View]{}, fmt.Errorf("list the API keys: %w", err)
	}
	return webapi.ListOf(keys, page, func(v View) uuid.UUID { return v.ID }), nil
}

// Get returns one key.
func (s *Service) Get(ctx context.Context, orgID, keyID uuid.UUID) (View, error) {
	v, err := one(ctx, s.pool, `SELECT `+viewColumns+` FROM api_keys k WHERE k.org_id = $1 AND k.id = $2`, orgID, keyID)
	if err != nil {
		return View{}, fmt.Errorf("read the API key: %w", err)
	}
	return v, nil
}

// lock reads a key and keeps it as it is until the transaction ends.
func lock(ctx context.Context, tx pgx.Tx, orgID, keyID uuid.UUID) (View, error) {
	v, err := one(ctx, tx, `SELECT `+viewColumns+` FROM api_keys k WHERE k.org_id = $1 AND k.id = $2 FOR UPDATE`, orgID, keyID)
	if err != nil {
		return View{}, fmt.Errorf("lock the API key: %w", err)
	}
	return v, nil
}

// errNoProof is a programming error: only Update knows changes that need none.
var errNoProof = errors.New("a new API key needs a proof of the password")

// Create issues a key and sends a notice. It is problem.Conflict when the organization has as many active
// keys as it may have.
func (s *Service) Create(ctx context.Context, by By, proof Proof, orgID uuid.UUID, claim *idempotency.Claim, c Change) (Issued, error) {
	if proof == nil {
		return Issued{}, errNoProof
	}
	if !c.Name.Set {
		c.Name = webapi.Field[string]{Set: true} // null, which the check refuses
	}
	wanted, err := c.apply(View{Scopes: []string{ScopeInference, ScopeModelsRead}}, time.Now())
	if err != nil {
		return Issued{}, err
	}
	var issued Issued
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := proof.Hold(ctx, tx); err != nil {
			return err
		}
		if err := s.roomForOne(ctx, tx, orgID); err != nil {
			return err
		}
		if err := knownModels(ctx, tx, wanted.AllowedModels); err != nil {
			return err
		}
		if issued, err = s.issue(ctx, tx, by, orgID, wanted); err != nil {
			return err
		}
		if err := claim.Complete(ctx, tx, created(issued)); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: audit.User(by.UserID), OrgID: &orgID, Action: audit.KeyCreated, TargetType: "api_key", TargetID: issued.ID.String(),
			Client: by.Client, After: withPrefix(settings(issued.View), issued.KeyPrefix),
		})
	})
	if err != nil {
		return Issued{}, fmt.Errorf("create an API key: %w", err)
	}
	s.mail.Add(notify.Ready(notice(by.Email, issued.View, "was created")))
	return issued, nil
}

// roomForOne refuses a key above the limit. It locks the organization, so that two requests at once do
// not both take the last place. A rotation needs no place, and nothing makes an ended key active again.
func (s *Service) roomForOne(ctx context.Context, tx pgx.Tx, orgID uuid.UUID) error {
	if _, err := tx.Exec(ctx, "SELECT FROM organizations WHERE id = $1 FOR NO KEY UPDATE", orgID); err != nil {
		return fmt.Errorf("lock the organization: %w", err)
	}
	var active int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM api_keys
	                             WHERE org_id = $1 AND status = 'active' AND (expires_at IS NULL OR expires_at > now())`, orgID).Scan(&active); err != nil {
		return fmt.Errorf("count the active API keys: %w", err)
	}
	if active >= s.mostActive {
		return problem.Conflict.With("The organization has " + strconv.FormatInt(s.mostActive, 10) + " active keys, which is the limit. Revoke one first.")
	}
	return nil
}

// issue inserts a new key with the settings of a view.
func (s *Service) issue(ctx context.Context, tx pgx.Tx, by By, orgID uuid.UUID, v View) (Issued, error) {
	key := Generate()
	v, err := one(ctx, tx, `
		INSERT INTO api_keys AS k (id, org_id, created_by, name, key_prefix, secret_hash, pepper_version, last4,
		                           scopes, allowed_models, allowed_ips, rpm_limit, tpm_limit, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::text[]::cidr[], $12, $13, $14)
		RETURNING `+viewColumns,
		ids.New(), orgID, by.UserID, v.Name, key.Prefix(), key.Hash(s.peppers.Current), s.peppers.Version, key.Last4(),
		v.Scopes, v.AllowedModels, v.AllowedIPs, v.RPMLimit, v.TPMLimit, v.ExpiresAt)
	if err != nil {
		return Issued{}, fmt.Errorf("insert the API key: %w", err)
	}
	return Issued{View: v, Key: key.Reveal()}, nil
}

// created is what a repetition of the request learns: which key it made, and never the key itself.
func created(k Issued) idempotency.Result {
	return idempotency.Result{Status: http.StatusCreated, ResourceType: "api_key", ResourceID: k.ID}
}

// Update changes the fields that are set. A key that is not active is problem.Conflict. Without a
// proof, which may be nil here alone, a change that lets the key do more is problem.Reauthenticate:
// a scope or a model more, a network that is not within the old ones, a list, a limit or an expiry
// removed, a higher limit, a later expiry. It is compared with the row that the transaction locked.
func (s *Service) Update(ctx context.Context, by By, proof Proof, orgID, keyID uuid.UUID, c Change) (View, error) {
	// The form is checked before anything is locked.
	if _, err := c.apply(View{}, time.Now()); err != nil {
		return View{}, err
	}
	var updated View
	changed := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if proof != nil {
			if err := proof.Hold(ctx, tx); err != nil {
				return err
			}
		}
		old, err := lock(ctx, tx, orgID, keyID)
		if err != nil {
			return err
		}
		updated = old
		if old.Status != "active" {
			return problem.Conflict.With("The key is " + old.Status + ".")
		}
		wanted, err := c.apply(old, time.Now())
		if err != nil {
			return err
		}
		before, after := difference(settings(old), settings(wanted))
		if len(after) == 0 {
			return nil
		}
		if proof == nil && widens(old, wanted) {
			return problem.Reauthenticate
		}
		// A model that was allowed already may have been withdrawn since.
		if err := knownModels(ctx, tx, missing(wanted.AllowedModels, old.AllowedModels)); err != nil {
			return err
		}
		changed = true
		updated, err = one(ctx, tx, `
			UPDATE api_keys k SET name = $3, scopes = $4, allowed_models = $5, allowed_ips = $6::text[]::cidr[],
			                      rpm_limit = $7, tpm_limit = $8, expires_at = $9
			 WHERE k.org_id = $1 AND k.id = $2 RETURNING `+viewColumns,
			orgID, keyID, wanted.Name, wanted.Scopes, wanted.AllowedModels, wanted.AllowedIPs, wanted.RPMLimit, wanted.TPMLimit, wanted.ExpiresAt)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: audit.User(by.UserID), OrgID: &orgID, Action: audit.KeyUpdated, TargetType: "api_key", TargetID: keyID.String(),
			Client: by.Client, Before: before, After: after,
		})
	})
	if err != nil {
		return View{}, fmt.Errorf("update an API key: %w", err)
	}
	if changed {
		s.invalidator.Forget(ctx, updated.KeyPrefix)
	}
	return updated, nil
}

// Revoke ends a key. Revoking it again changes nothing.
func (s *Service) Revoke(ctx context.Context, by By, orgID, keyID uuid.UUID) error {
	var prefix string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := lock(ctx, tx, orgID, keyID)
		if err != nil {
			return err
		}
		prefix = old.KeyPrefix
		if old.Status == "revoked" {
			return nil
		}
		if err := revoke(ctx, tx, orgID, keyID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: audit.User(by.UserID), OrgID: &orgID, Action: audit.KeyRevoked, TargetType: "api_key", TargetID: keyID.String(),
			Client: by.Client, Before: map[string]any{"status": old.Status}, After: map[string]any{"status": "revoked"},
		})
	})
	if err != nil {
		return fmt.Errorf("revoke an API key: %w", err)
	}
	// Also for a key that was revoked before: its entry may have survived because Valkey was away.
	s.invalidator.Forget(ctx, prefix)
	return nil
}

func revoke(ctx context.Context, tx pgx.Tx, orgID, keyID uuid.UUID) error {
	_, err := tx.Exec(ctx, "UPDATE api_keys SET status = 'revoked', revoked_at = now() WHERE org_id = $1 AND id = $2", orgID, keyID)
	return err
}

// Rotate issues a successor with the same settings, as a new record with a new prefix, and revokes
// the old key in the same transaction: there is no overlap (a working default, API-Q9). It sends a
// notice.
func (s *Service) Rotate(ctx context.Context, by By, proof Proof, orgID, keyID uuid.UUID, claim *idempotency.Claim) (Issued, error) {
	if proof == nil {
		return Issued{}, errNoProof
	}
	var (
		issued Issued
		old    View
	)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		err := proof.Hold(ctx, tx)
		if err != nil {
			return err
		}
		if old, err = lock(ctx, tx, orgID, keyID); err != nil {
			return err
		}
		if old.Status != "active" {
			return problem.Conflict.With("The key is " + old.Status + ".")
		}
		if issued, err = s.issue(ctx, tx, by, orgID, old); err != nil {
			return err
		}
		if err := revoke(ctx, tx, orgID, keyID); err != nil {
			return err
		}
		if err := claim.Complete(ctx, tx, created(issued)); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: audit.User(by.UserID), OrgID: &orgID, Action: audit.KeyRotated, TargetType: "api_key", TargetID: keyID.String(),
			Client: by.Client, After: map[string]any{"successor_id": issued.ID, "key_prefix": issued.KeyPrefix},
		})
	})
	if err != nil {
		return Issued{}, fmt.Errorf("rotate an API key: %w", err)
	}
	s.invalidator.Forget(ctx, old.KeyPrefix)
	s.mail.Add(notify.Ready(notice(by.Email, issued.View, "replaced the key with the prefix "+old.KeyPrefix)))
	return issued, nil
}

// notice tells the user about a new key. It names the public part only.
func notice(to string, v View, what string) notify.Message {
	return notify.Message{
		To: to, Subject: "A new BDRouter API key",
		Text: "An API key with the prefix " + v.KeyPrefix + " " + what + " in your BDRouter account.\n" +
			"Its name is: " + v.Name + "\n\n" +
			"If this was not you, revoke the key in the console and change your password.\n",
	}
}

// ExpireDue marks active keys whose time has passed, at most batch, and returns their number. Expiry
// itself does not depend on it: a key is refused from its expires_at on.
func ExpireDue(ctx context.Context, pool *pgxpool.Pool, batch int) (int64, error) {
	tag, err := pool.Exec(ctx, `
		UPDATE api_keys SET status = 'expired' WHERE id IN (
		    SELECT id FROM api_keys WHERE status = 'active' AND expires_at <= now()
		     ORDER BY expires_at LIMIT $1 FOR UPDATE SKIP LOCKED)`, batch)
	if err != nil {
		return 0, fmt.Errorf("mark expired API keys: %w", err)
	}
	return tag.RowsAffected(), nil
}
