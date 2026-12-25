package crypto

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238 with SHA-1 is what authenticator apps support; HMAC does not need collision resistance
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	totpPeriod = 30 // seconds
	totpDrift  = 1  // steps that the clock of the phone may be off, in both directions
)

var base32Text = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a secret of 160 bits, as RFC 4226 recommends.
func NewTOTPSecret() []byte { return random(20) }

// TOTPText returns the secret as a person types it, and the address for a QR code.
func TOTPText(secret []byte, issuer, account string) (text, uri string) {
	text = base32Text.EncodeToString(secret)
	return text, "otpauth://totp/" + url.PathEscape(issuer+":"+account) + "?" + url.Values{"secret": {text}, "issuer": {issuer}}.Encode()
}

// MatchTOTP returns the time step to which a code of six digits belongs. A step up to lastStep,
// that of the code accepted before, never matches. The caller stores the new step with a
// statement that repeats the comparison, so that of two equal codes at once one is refused.
func MatchTOTP(secret []byte, code string, now time.Time, lastStep int64) (step int64, ok bool) {
	at := now.Unix() / totpPeriod
	for candidate := at - totpDrift; candidate <= at+totpDrift; candidate++ {
		// Compare with every candidate, so that the time does not say which one matched.
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, candidate)), []byte(code)) == 1 && candidate > lastStep {
			step, ok = candidate, true
		}
	}
	return step, ok
}

// TOTPCode returns the code of a moment. The server only compares codes; tests need them.
func TOTPCode(secret []byte, at time.Time) string { return totpCode(secret, at.Unix()/totpPeriod) }

func totpCode(secret []byte, step int64) string {
	mac := hmac.New(sha1.New, secret)
	_ = binary.Write(mac, binary.BigEndian, step) // a hash accepts everything
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[offset:])&0x7fffffff%1_000_000)
}

const recoveryCodes = 10

// NewRecoveryCodes returns ten codes of 80 bits, such as "abcd-efgh-ijkl-mnop".
func NewRecoveryCodes() []string {
	codes := make([]string, recoveryCodes)
	for i := range codes {
		text := strings.ToLower(base32Text.EncodeToString(random(10)))
		codes[i] = text[:4] + "-" + text[4:8] + "-" + text[8:12] + "-" + text[12:]
	}
	return codes
}

// NormalRecoveryCode removes what a person may add or change when typing a code. Hash the
// result, both when a code is stored and when it is presented.
func NormalRecoveryCode(typed string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToLower(typed))
}
