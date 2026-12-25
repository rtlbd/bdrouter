package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// ErrSealed means that a sealed value cannot be opened: another key, another owner, or damage.
var ErrSealed = errors.New("a sealed value cannot be opened")

// Sealer encrypts small secrets for the database with AES-256-GCM. A sealed value is
//
//	key version (1 byte) | nonce (12 bytes) | ciphertext and tag
//
// It is bound to its owner, so that a value copied to the row of somebody else does not open.
type Sealer struct {
	version byte
	aeads   map[byte]cipher.AEAD // by the version of the key
}

// NewSealer derives the keys from the configured versions. An empty key is a programming error.
func NewSealer(keys config.Keys, purpose string) *Sealer {
	if keys.Current.Reveal() == "" || keys.Version < 1 || keys.Version > 255 {
		panic("a sealer needs a key with a version from 1 to 255")
	}
	s := &Sealer{version: byte(keys.Version), aeads: map[byte]cipher.AEAD{}}
	s.aeads[s.version] = newAEAD(derive(keys.Current, purpose))
	if keys.Previous.Reveal() != "" {
		s.aeads[s.version-1] = newAEAD(derive(keys.Previous, purpose))
	}
	return s
}

func newAEAD(key []byte) cipher.AEAD {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(fmt.Sprintf("cipher: %v", err)) // the key has 32 bytes
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(fmt.Sprintf("cipher: %v", err))
	}
	return aead
}

// Seal encrypts a secret of the owner, for example the id of a user, with the current key.
func (s *Sealer) Seal(secret []byte, owner string) []byte {
	return s.aeads[s.version].Seal([]byte{s.version}, nil, secret, bound(s.version, owner)) //nolint:gosec // the cipher makes a random nonce itself and takes none
}

// Open decrypts a sealed value of the owner. outdated says that the previous key was used, so
// the value should be sealed again.
func (s *Sealer) Open(sealed []byte, owner string) (secret []byte, outdated bool, err error) {
	if len(sealed) == 0 {
		return nil, false, ErrSealed
	}
	version := sealed[0]
	aead, known := s.aeads[version]
	if !known {
		return nil, false, ErrSealed
	}
	secret, err = aead.Open(nil, nil, sealed[1:], bound(version, owner))
	if err != nil {
		return nil, false, ErrSealed
	}
	return secret, version != s.version, nil
}

func bound(version byte, owner string) []byte { return append([]byte{version}, owner...) }
