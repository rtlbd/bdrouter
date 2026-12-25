package webapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCacheable(t *testing.T) {
	type value struct {
		Name string `json:"name"`
	}
	serve := func(body any, match ...string) *httptest.ResponseRecorder {
		t.Helper()
		r, w := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), httptest.NewRecorder()
		r.Header["If-None-Match"] = match
		if err := Cacheable(w, r, time.Minute, body); err != nil {
			t.Fatal(err)
		}
		return w
	}
	first := serve(value{"a"})
	tag := first.Header().Get("Etag")
	if first.Code != 200 || first.Body.String() != "{\"name\":\"a\"}\n" || first.Header().Get("Content-Type") != "application/json" ||
		first.Header().Get("Cache-Control") != "public, max-age=60" || len(tag) != 45 || tag[0] != '"' || tag[44] != '"' {
		t.Fatalf("got %d %s %v", first.Code, first.Body, first.Header())
	}
	if again := serve(value{"a"}).Header().Get("Etag"); again != tag {
		t.Errorf("the same answer has the tags %s and %s", tag, again)
	}
	other := serve(value{"b"}, tag)
	if other.Code != 200 || other.Header().Get("Etag") == tag {
		t.Errorf("another answer: %d %v", other.Code, other.Header())
	}
	for name, test := range map[string]struct {
		match []string
		known bool
	}{
		"the tag":             {[]string{tag}, true},
		"weakened by a proxy": {[]string{"W/" + tag}, true},
		"in a list":           {[]string{`"x", W/"y" , ` + tag}, true},
		"in a second line":    {[]string{`"x"`, tag}, true},
		"any":                 {[]string{"*"}, true},
		"another":             {[]string{`"x"`}, false},
		"without quotes":      {[]string{tag[1:44]}, false},
		"empty":               {[]string{""}, false},
	} {
		w := serve(value{"a"}, test.match...)
		if (w.Code == http.StatusNotModified) != test.known {
			t.Errorf("%s: %d", name, w.Code)
		}
		if test.known && (w.Body.Len() != 0 || w.Header().Get("Etag") != tag || w.Header().Get("Cache-Control") != "public, max-age=60") {
			t.Errorf("%s: %q %v", name, w.Body, w.Header())
		}
	}

	// A fault leaves the answer to whoever reports it, which must not be cached.
	w := httptest.NewRecorder()
	if err := Cacheable(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), time.Minute, func() {}); err == nil || len(w.Header()) != 0 || w.Body.Len() != 0 {
		t.Errorf("got %v, %v %s", err, w.Header(), w.Body)
	}
}
