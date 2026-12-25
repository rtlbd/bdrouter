//go:build integration

package inference

import (
	"io"
	"net/http"
	"testing"
)

func TestTheModelsNeedTheirScope(t *testing.T) {
	for name, test := range map[string]struct {
		setup string
		noKey bool
		want  int
	}{
		"no key":       {noKey: true, want: http.StatusUnauthorized},
		"the scope":    {want: http.StatusNotImplemented}, // until the lists are built
		"only to chat": {setup: "UPDATE api_keys SET scopes = '{inference}'", want: http.StatusForbidden},
		"only to list": {setup: "UPDATE api_keys SET scopes = '{models.read}'", want: http.StatusNotImplemented},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvironment(t)
			if test.setup != "" {
				e.exec(test.setup) // before the key is used, because the edge remembers it
			}
			for _, path := range []string{"/v1/models", "/v1/models/mock-chat-1", "/v1/models/vendor/a-model"} {
				r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.server.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				if !test.noKey {
					r.Header.Set("Authorization", "Bearer "+e.key)
				}
				response, err := http.DefaultClient.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil || response.StatusCode != test.want {
					t.Errorf("%s: %d %s, %v; want %d", path, response.StatusCode, body, err, test.want)
				}
			}
		})
	}
}
