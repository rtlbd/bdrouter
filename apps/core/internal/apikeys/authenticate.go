package apikeys

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// ErrInvalid is the one answer to every key that does not authenticate. It does not say
// why, so that nobody can use the API to find out which key prefixes exist.
var ErrInvalid = errors.New("invalid API key")

// Principal is an authenticated API key.
type Principal struct {
	KeyID uuid.UUID
	OrgID uuid.UUID
}

// Authenticator verifies API keys against the database.
type Authenticator struct {
	Pool   *pgxpool.Pool
	Pepper config.Secret
}

// The separate answers for a missing scope, a foreign address, a model restriction and a
// suspended organization arrive in Phase 3. Until then a key with a restriction that Core
// cannot apply yet is not usable, rather than working without its restriction.
const lookup = `
SELECT k.id, k.org_id, k.secret_hash,
       k.pepper_version = $2 AND k.status = 'active' AND (k.expires_at IS NULL OR k.expires_at > now())
       AND 'inference' = ANY (k.scopes) AND k.allowed_models IS NULL AND k.allowed_ips IS NULL
       AND o.status = 'active'
  FROM api_keys k
  JOIN organizations o ON o.id = k.org_id
 WHERE k.key_prefix = $1`

// Authenticate returns the principal of a presented key, or ErrInvalid. Any other error
// means that the key could not be checked.
func (a Authenticator) Authenticate(ctx context.Context, presented string) (Principal, error) {
	key, err := Parse(presented)
	if err != nil {
		return Principal{}, ErrInvalid
	}
	var (
		p      Principal
		hash   []byte
		usable bool
	)
	err = a.Pool.QueryRow(ctx, lookup, key.Prefix(), PepperVersion).Scan(&p.KeyID, &p.OrgID, &hash, &usable)
	if errors.Is(err, pgx.ErrNoRows) {
		hash = make([]byte, sha256.Size) // do the same work as for a known prefix
	} else if err != nil {
		return Principal{}, fmt.Errorf("look up the API key: %w", err)
	}
	if !key.Matches(a.Pepper, hash) || !usable {
		return Principal{}, ErrInvalid
	}
	return p, nil
}
