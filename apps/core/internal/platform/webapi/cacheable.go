package webapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Cacheable answers with a body that everybody may keep for maxAge, a shared cache included, or with 304
// when the caller has it already. So the body must be the same for every caller. The ETag is a hash of
// the bytes: equal answers of two processes have the same one. After an error nothing was written.
func Cacheable(w http.ResponseWriter, r *http.Request, maxAge time.Duration, body any) error {
	var text bytes.Buffer
	if err := json.NewEncoder(&text).Encode(body); err != nil {
		return fmt.Errorf("encode a public answer: %w", err)
	}
	hash := sha256.Sum256(text.Bytes())
	tag := `"` + base64.RawURLEncoding.EncodeToString(hash[:]) + `"`
	w.Header().Set("Etag", tag)
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", maxAge/time.Second))
	if known(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(text.Bytes()) // an error means that the caller has gone
	return nil
}

// known reports whether If-None-Match names the tag. The comparison is weak, as RFC 9110 asks here: a
// proxy that compresses an answer marks its tag as weak. The tag has no comma, so a list can be split.
func known(values []string, tag string) bool {
	for _, value := range values {
		for one := range strings.SplitSeq(value, ",") {
			if one = strings.TrimSpace(one); one == "*" || strings.TrimPrefix(one, "W/") == tag {
				return true
			}
		}
	}
	return false
}
