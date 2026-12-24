// Package apikeys creates, parses and verifies customer API keys.
//
// A key has the form bdr_live_<prefix>_<secret><checksum>, in letters and digits only:
//
//   - prefix: 12 random characters. Public; the lookup identifier.
//   - secret: 256 random bits, 43 characters in base 62.
//   - checksum: the CRC-32 of everything before it, 6 characters in base 62. It rejects
//     typing errors and random strings without a lookup. It is not a security measure.
//
// Only a keyed hash of the secret is stored.
package apikeys

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"math/big"
	"strings"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const (
	scheme         = "bdr_live_"
	prefixLength   = 12
	secretBytes    = 32
	secretLength   = 43 // 62^43 > 2^256
	checksumLength = 6  // 62^6 > 2^32
	prefixEnd      = len(scheme) + prefixLength
	secretStart    = prefixEnd + 1 // after the underscore
	secretEnd      = secretStart + secretLength
	keyLength      = secretEnd + checksumLength
)

// PepperVersion identifies the pepper in use. A second version arrives with pepper
// rotation in Phase 3.
const PepperVersion = 1

// ErrMalformed says that a string is not an API key. It never quotes the string.
var ErrMalformed = errors.New("malformed API key")

// Key is a well-formed API key. Printing or logging it shows the public prefix only.
type Key struct{ text config.Secret }

// Generate returns a new random key.
func Generate() Key {
	secret := make([]byte, secretBytes)
	_, _ = rand.Read(secret) // never returns an error
	text := scheme + rand.Text()[:prefixLength] + "_" + base62(new(big.Int).SetBytes(secret), secretLength)
	return newKey(text + checksum(text))
}

func newKey(text string) Key { return Key{config.NewSecret(text)} }

// Parse accepts a string in the exact form of an API key with a correct checksum.
func Parse(s string) (Key, error) {
	if len(s) != keyLength || !strings.HasPrefix(s, scheme) || s[prefixEnd] != '_' ||
		!alphanumeric(s[len(scheme):prefixEnd]) || !alphanumeric(s[secretStart:]) ||
		s[secretEnd:] != checksum(s[:secretEnd]) {
		return Key{}, ErrMalformed
	}
	return newKey(s), nil
}

// Prefix returns the public lookup identifier.
func (k Key) Prefix() string { return k.Reveal()[len(scheme):prefixEnd] }

// Last4 returns the last four characters, which the console displays.
func (k Key) Last4() string { return k.Reveal()[keyLength-4:] }

// Reveal returns the whole key. It is shown to its owner once and never stored.
func (k Key) Reveal() string { return k.text.Reveal() }

// Hash returns the HMAC-SHA-256 of the secret part under the pepper.
func (k Key) Hash(pepper config.Secret) []byte {
	mac := hmac.New(sha256.New, []byte(pepper.Reveal()))
	mac.Write([]byte(k.Reveal()[secretStart:secretEnd]))
	return mac.Sum(nil)
}

// Matches reports in constant time whether the key belongs to a stored hash.
func (k Key) Matches(pepper config.Secret, storedHash []byte) bool {
	return hmac.Equal(k.Hash(pepper), storedHash)
}

func (k Key) redacted() string {
	text := k.Reveal()
	if text == "" {
		return scheme
	}
	return text[:secretStart] + "[REDACTED]"
}

// Format covers every fmt verb.
func (k Key) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(k.redacted())) }

func (k Key) LogValue() slog.Value         { return slog.StringValue(k.redacted()) }
func (k Key) MarshalText() ([]byte, error) { return []byte(k.redacted()), nil }

func checksum(s string) string {
	return base62(big.NewInt(int64(crc32.ChecksumIEEE([]byte(s)))), checksumLength)
}

// base62 encodes n with the digits 0-9a-zA-Z, padded with zeros to a fixed length.
func base62(n *big.Int, length int) string {
	digits := n.Text(62)
	return strings.Repeat("0", length-len(digits)) + digits
}

func alphanumeric(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}
