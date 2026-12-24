package crypto

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// NewToken returns 256 random bits as text for a cookie or a link. Only its hash is stored.
func NewToken() string { return base64.RawURLEncoding.EncodeToString(random(32)) }

// typeable has no two characters that look alike.
const typeable = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// NewPassword returns a random password for a person to type once: 20 characters, 116 bits.
func NewPassword() string {
	text := make([]byte, 0, 20)
	for len(text) < cap(text) {
		for _, b := range random(32) {
			// Bytes above the last full round of the alphabet would favour its first letters.
			if int(b) < 256/len(typeable)*len(typeable) && len(text) < cap(text) {
				text = append(text, typeable[int(b)%len(typeable)])
			}
		}
	}
	return string(text)
}

// Purposes of keys that are derived from a configured secret. A value that was made for one
// purpose is worthless for every other one.
const (
	ForSessions      = "session tokens"
	ForEmailTokens   = "email tokens"
	ForRecoveryCodes = "recovery codes"
	ForCSRF          = "csrf tokens"
	ForIdempotency   = "idempotency request hashes"
	ForThrottles     = "throttle subjects"
	ForDevices       = "browsers of a login"
	ForTOTPSecrets   = "totp secrets"
	ForAuthCache     = "authentication cache"
)

// derive returns a 256-bit key for one purpose.
func derive(secret config.Secret, purpose string) []byte {
	key, err := hkdf.Key(sha256.New, []byte(secret.Reveal()), nil, "bdrouter/v1/"+purpose, sha256.Size)
	if err != nil {
		panic(fmt.Sprintf("derive a key: %v", err)) // the length is a constant that HKDF allows
	}
	return key
}

// Hasher computes HMAC-SHA-256 under a key of one purpose. It is for values with enough
// entropy of their own and for lookups; passwords need Passwords.
type Hasher struct{ key []byte }

// NewHasher derives the key from a configured secret. An empty secret is a programming error.
func NewHasher(secret config.Secret, purpose string) Hasher {
	if secret.Reveal() == "" {
		panic("a hasher needs a key")
	}
	return Hasher{key: derive(secret, purpose)}
}

// Hash returns the 32 bytes to store or to look up.
func (h Hasher) Hash(value string) []byte {
	mac := hmac.New(sha256.New, h.key)
	mac.Write([]byte(value))
	return mac.Sum(nil)
}

// Text returns the hash as text for a header or a key of Valkey.
func (h Hasher) Text(value string) string { return base64.RawURLEncoding.EncodeToString(h.Hash(value)) }

// Matches compares a value with a stored hash in constant time.
func (h Hasher) Matches(value string, stored []byte) bool { return hmac.Equal(h.Hash(value), stored) }
