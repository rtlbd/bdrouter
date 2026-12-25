package apikeys

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"math/big"
	"regexp"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// The documented format, written independently of the implementation.
var documented = regexp.MustCompile(`^bdr_live_([0-9A-Za-z]{12})_([0-9A-Za-z]{43})([0-9A-Za-z]{6})$`)

var pepper = config.NewSecret("dev-only-test-pepper")

func TestGeneratedKeysHaveTheDocumentedForm(t *testing.T) {
	prefixes := map[string]bool{}
	for range 1000 {
		key := Generate()
		parts := documented.FindStringSubmatch(key.Reveal())
		if parts == nil {
			t.Fatalf("a generated key of %d characters does not match the format", len(key.Reveal()))
		}
		if key.Prefix() != parts[1] || key.Last4() != parts[3][2:] {
			t.Fatalf("prefix %q, last four %q", key.Prefix(), key.Last4())
		}
		sum, ok := new(big.Int).SetString(parts[3], 62)
		body := strings.TrimSuffix(key.Reveal(), parts[3])
		if !ok || sum.Uint64() != uint64(crc32.ChecksumIEEE([]byte(body))) {
			t.Fatal("wrong checksum")
		}
		if parsed, err := Parse(key.Reveal()); err != nil || parsed.Reveal() != key.Reveal() {
			t.Fatalf("a generated key does not parse: %v", err)
		}
		prefixes[key.Prefix()] = true
	}
	if len(prefixes) != 1000 {
		t.Errorf("%d different prefixes in 1000 keys", len(prefixes))
	}
}

func TestEncodingPadsAndNeverOverflows(t *testing.T) {
	largest := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), secretBytes*8), big.NewInt(1))
	if got := base62(largest, secretLength); len(got) != secretLength {
		t.Errorf("the largest secret needs %d characters", len(got))
	}
	if got := base62(big.NewInt(1<<32-1), checksumLength); len(got) != checksumLength {
		t.Errorf("the largest checksum needs %d characters", len(got))
	}
	if got := base62(big.NewInt(61), 3); got != "00Z" {
		t.Errorf("padding: %q", got)
	}
}

func TestParseRejectsEverySingleCharacterChange(t *testing.T) {
	valid := Generate().Reveal()
	for i := range valid {
		for _, c := range []byte{'a', 'Z', '7', '_', ' ', 0xff} {
			if valid[i] == c {
				continue
			}
			changed := valid[:i] + string([]byte{c}) + valid[i+1:]
			if _, err := Parse(changed); !errors.Is(err, ErrMalformed) {
				t.Fatalf("a change at position %d was accepted", i)
			}
		}
	}
}

func TestParseRejectsOtherShapes(t *testing.T) {
	valid := Generate().Reveal()
	// Correct checksums, so that only the format check can reject these.
	withChecksum := func(body string) string { return body + checksum(body) }
	for name, s := range map[string]string{
		"empty":             "",
		"scheme only":       scheme,
		"truncated":         valid[:len(valid)-1],
		"extended":          valid + "0",
		"trailing newline":  valid + "\n",
		"wrong scheme":      withChecksum("bdr_test_" + valid[len(scheme):secretEnd]),
		"underscore inside": withChecksum(valid[:secretEnd-1] + "_"),
		"no separator":      withChecksum(valid[:prefixEnd] + "0" + valid[secretStart:secretEnd]),
	} {
		if _, err := Parse(s); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHashIsKeyedAndCoversTheSecretOnly(t *testing.T) {
	key := Generate()
	mac := hmac.New(sha256.New, []byte(pepper.Reveal()))
	mac.Write([]byte(documented.FindStringSubmatch(key.Reveal())[2]))
	stored := mac.Sum(nil)

	if !bytes.Equal(key.Hash(pepper), stored) {
		t.Error("the hash is not HMAC-SHA-256 of the secret under the pepper")
	}
	if !key.Matches(pepper, stored) {
		t.Error("the right key does not match")
	}
	if Generate().Matches(pepper, stored) {
		t.Error("another key matches")
	}
	if key.Matches(config.NewSecret("dev-only-other-pepper"), stored) {
		t.Error("another pepper matches")
	}
	if key.Matches(pepper, nil) {
		t.Error("an empty stored hash matches")
	}
}

// fmt cannot call the methods of a value in an unexported field. It prints what it finds there.
func TestKeyInUnexportedFieldsIsNeverPrinted(t *testing.T) {
	key := Generate()
	type inner struct{ key Key }
	value := struct {
		key    Key
		ptr    *Key
		any    any
		nested inner
		list   []Key
		byName map[string]Key
	}{key, &key, key, inner{key}, []Key{key}, map[string]Key{"k": key}}

	secret := key.Reveal()[secretStart:secretEnd]
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		for _, output := range []string{fmt.Sprintf(verb, value), fmt.Sprintf(verb, &value), fmt.Errorf(verb, value).Error()} {
			lower := strings.ToLower(output)
			if strings.Contains(output, secret) || strings.Contains(lower, fmt.Sprintf("%x", secret)) {
				t.Errorf("%s printed the secret", verb)
			}
		}
	}
}

func TestPrintingShowsThePrefixOnly(t *testing.T) {
	key := Generate()
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("m", "key", key)
	encoded, err := json.Marshal(key)
	if err != nil {
		t.Fatal(err)
	}
	output := log.String() + string(encoded) + fmt.Sprintf("%v %+v %#v %s %q %x %d", key, key, key, key, key, key, key)
	if !strings.Contains(output, key.Prefix()) {
		t.Error("the public prefix is missing")
	}
	if secret := key.Reveal()[secretStart:secretEnd]; strings.Contains(output, secret) ||
		strings.Contains(output, fmt.Sprintf("%x", secret)) {
		t.Error("the secret was printed")
	}
	if got := (Key{}).redacted(); got != scheme {
		t.Errorf("zero key: %q", got)
	}
}
