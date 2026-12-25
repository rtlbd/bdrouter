// Package crypto holds the cryptographic building blocks of both session surfaces:
// passwords, random tokens and their hashes, sealed secrets, and one-time codes
// (docs/SECURITY.md, section 11). It writes no primitive of its own.
package crypto

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// cost holds the parameters of argon2id. They are part of every stored hash.
type cost struct {
	memoryKiB, passes uint32
	lanes             uint8
}

// current is a working default: 46 MiB and one pass, one of the equivalent minimum settings of
// the OWASP password storage guidance. A raised value reaches a user with the next login.
var current = cost{memoryKiB: 46 << 10, passes: 1, lanes: 1}

const (
	saltBytes = 16
	hashBytes = 32
)

// waitersPerSlot bounds the queue: whoever is last in it waits about a second, a working default.
const waitersPerSlot = 16

// Passwords hashes and verifies passwords. Each computation takes as much memory as current
// says, so only a few run at the same time and the others wait. When too many wait already, the
// next one is refused with problem.Unavailable: a flood of logins must not hold every connection
// and all the memory of the process.
type Passwords struct{ queue, slots chan struct{} }

// NewPasswords returns a hasher that runs at most parallel computations at the same time.
func NewPasswords(parallel int) *Passwords {
	return &Passwords{queue: make(chan struct{}, parallel*(1+waitersPerSlot)), slots: make(chan struct{}, parallel)}
}

func (p *Passwords) compute(ctx context.Context, password string, salt []byte, c cost) ([]byte, error) {
	select {
	case p.queue <- struct{}{}:
		defer func() { <-p.queue }()
	default:
		return nil, fmt.Errorf("too many password checks are waiting: %w", problem.Unavailable(2*time.Second))
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
		return argon2.IDKey([]byte(password), salt, c.passes, c.memoryKiB, c.lanes, hashBytes), nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for the password hash: %w", ctx.Err())
	}
}

const format = "$argon2id$v=%d$m=%d,t=%d,p=%d$"

// Hash returns the encoded hash of a new password. It fails only when ctx ends or too many wait.
func (p *Passwords) Hash(ctx context.Context, password string) (string, error) {
	salt := random(saltBytes)
	hash, err := p.compute(ctx, password, salt, current)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(format, argon2.Version, current.memoryKiB, current.passes, current.lanes) +
		base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(hash), nil
}

// Verify reports whether the password belongs to the encoded hash, and whether the hash was
// made with older parameters and should be replaced now that the password is known. For an
// account that does not exist, pass an empty hash: the answer is false after the same work.
// The error is that of ctx, or problem.Unavailable when too many wait.
func (p *Passwords) Verify(ctx context.Context, encoded, password string) (matches, outdated bool, err error) {
	c, salt, want, known := parse(encoded)
	if !known {
		c, salt, want = current, make([]byte, saltBytes), make([]byte, hashBytes)
	}
	got, err := p.compute(ctx, password, salt, c)
	if err != nil {
		return false, false, err
	}
	matches = subtle.ConstantTimeCompare(got, want) == 1 && known
	return matches, matches && c != current, nil
}

// parse reads an encoded hash. Values that Hash never wrote are unknown.
func parse(encoded string) (c cost, salt, hash []byte, ok bool) {
	var version int
	var rest string
	if _, err := fmt.Sscanf(encoded, format+"%s", &version, &c.memoryKiB, &c.passes, &c.lanes, &rest); err != nil {
		return cost{}, nil, nil, false
	}
	const saltText, hashText = 22, 43 // the lengths of 16 and 32 bytes in base 64
	if version != argon2.Version || c.memoryKiB == 0 || c.memoryKiB > 1<<20 || c.passes == 0 || c.passes > 16 || c.lanes == 0 ||
		len(rest) != saltText+1+hashText || rest[saltText] != '$' {
		return cost{}, nil, nil, false
	}
	salt, saltErr := base64.RawStdEncoding.DecodeString(rest[:saltText])
	hash, hashErr := base64.RawStdEncoding.DecodeString(rest[saltText+1:])
	return c, salt, hash, saltErr == nil && hashErr == nil
}

func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails; the process ends if the system has no randomness
	return b
}
