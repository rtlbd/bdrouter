//go:build integration

package management

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// visit reads the public catalog as a program without a session does.
func (e *authEnv) visit(path string, header ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, "/api/v1/catalog"+path, nil)
	for i := 0; i < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	if len(w.Result().Cookies()) != 0 || w.Header().Get("X-Csrf-Token") != "" {
		e.t.Errorf("%s: the answer has a session: %v", path, w.Header())
	}
	return w
}

// fresh forgets the snapshot, as ten seconds do.
func (e *authEnv) fresh() { e.api.catalog = newPublicCatalog(e.api.Deps) }

func slugs(t *testing.T, w *httptest.ResponseRecorder) (found []string, next string) {
	t.Helper()
	var list struct {
		Data []struct {
			Slug string `json:"slug"`
		} `json:"data"`
		NextCursor *string `json:"next_cursor"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 || list.Data == nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	for _, m := range list.Data {
		found = append(found, m.Slug)
	}
	if list.NextCursor != nil {
		next = *list.NextCursor
	}
	return found, next
}

// Exit criterion 8 of Phase 4: everybody sees the models that BDRouter serves, and nothing of how.
func TestPublicCatalog(t *testing.T) {
	e := newAuthEnv(t)
	owner := e.owner
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if w := e.visit("/models"); w.Body.String() != `{"data":[],"next_cursor":null}`+"\n" {
		t.Errorf("an empty catalog: %d %s", w.Code, w.Body)
	}
	if w := e.visit("/providers"); w.Body.String() != `{"data":[],"next_cursor":null}`+"\n" {
		t.Errorf("no providers: %d %s", w.Code, w.Body)
	}

	// Every capability, some of them in shapes that no request can use yet: the catalog shows Offered.
	everything := catalog.Capabilities{
		Streaming: true, Sampling: true, Tools: true, ForcedToolChoice: true, JSONObject: true, JSONSchema: true, Vision: true, ImageInputTokens: 54_321,
		ReasoningEfforts: []string{"low", "medium"}, PromptCaching: true,
	}
	rich := catalogtest.Servable(t, owner, "vendor/rich", everything)
	catalogtest.Priced(t, owner, rich, "7.7777", "0.15")
	exec("UPDATE models SET display_name = 'Rich', description = 'All of it.', family = 'rich ones' WHERE id = $1", rich.ID)
	exec("UPDATE providers SET display_name = 'The Vendor' WHERE id = $1", rich.ProviderID)
	plain := catalogtest.Servable(t, owner, "plain", catalog.Capabilities{})
	catalogtest.Priced(t, owner, plain, "3.3333", "4")
	// Then its price became the cost and a quarter. Nobody may find out by how much.
	approval := ids.New()
	exec(`INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status, requested_by, decided_by, decided_at, single_operator)
	      SELECT $1, 'price_change', 'model', '{}', 'test', 'approved', id, id, now(), true FROM staff_users LIMIT 1`, approval)
	exec("UPDATE model_price_versions SET effective_to = now() WHERE model_id = $1", plain.ID)
	exec(`INSERT INTO model_price_versions (id, model_id, pricing_mode, markup_bps, effective_from, approval_request_id, created_by)
	      SELECT $2, model_id, 'cost_plus', 2500, effective_to, $2, created_by FROM model_price_versions WHERE model_id = $1`, plain.ID, approval)
	unpriced := catalogtest.Servable(t, owner, "unpriced", catalog.Capabilities{Streaming: true})
	exec("UPDATE provider_models SET context_window = NULL, provider_id = $2 WHERE id = $1", unpriced.ProviderModelID, rich.ProviderID)
	exec("UPDATE system_settings SET value = '1000' WHERE key = 'platform_output_cap'")
	hidden := map[string]string{
		"draft":          "UPDATE models SET status = 'draft' WHERE id = $1",
		"deprecated":     "UPDATE models SET status = 'deprecated' WHERE id = $1",
		"disabled":       "UPDATE models SET status = 'disabled' WHERE id = $1",
		"private":        "UPDATE models SET visibility = 'private' WHERE id = $1",
		"route-disabled": "UPDATE model_routes SET status = 'disabled' WHERE model_id = $1",
		"withdrawn-cap":  "SELECT withdraw_output_cap(provider_model_id, 'output_above_cap') FROM model_routes WHERE model_id = $1",
		"provider-disabled": `UPDATE providers SET status = 'disabled' WHERE id =
			(SELECT provider_id FROM provider_models pm JOIN model_routes r ON r.provider_model_id = pm.id WHERE model_id = $1)`,
	}
	for slug, change := range hidden {
		m := catalogtest.Servable(t, owner, slug, catalog.Capabilities{})
		catalogtest.Priced(t, owner, m, "1", "2")
		exec(change, m.ID)
	}

	// A change shows after the snapshot has ended, not before.
	if found, _ := slugs(t, e.visit("/models")); len(found) != 0 {
		t.Errorf("not from memory: %v", found)
	}
	e.fresh()

	since := func(m catalogtest.Model) string {
		var from []byte
		if err := owner.QueryRow(t.Context(), "SELECT to_json(effective_from AT TIME ZONE 'UTC')::text FROM model_price_versions WHERE model_id = $1", m.ID).Scan(&from); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(string(from), `"`) + `Z"`
	}
	richly := `{"slug":"vendor/rich","display_name":"Rich","description":"All of it.","family":"rich ones","modality":"chat","status":"active",` +
		`"provider":{"slug":"provider-vendor-rich","display_name":"The Vendor"},"capabilities":` + offered(t, everything) + `,` +
		`"context_window":128000,"max_output_tokens":1000,"default_output_cap":1000,` +
		`"pricing":{"input_usd_per_mtok":"0.15","output_usd_per_mtok":"0.15","cached_read_usd_per_mtok":null,"cached_write_usd_per_mtok":null,"per_request_usd":null,"effective_from":` + since(rich) + `}}`
	poorly := `{"slug":"unpriced","display_name":"unpriced","description":null,"family":null,"modality":"chat","status":"active",` +
		`"provider":{"slug":"provider-vendor-rich","display_name":"The Vendor"},"capabilities":{"streaming":true},` +
		`"context_window":null,"max_output_tokens":1000,"default_output_cap":1000,"pricing":null}`
	w := e.visit("/models")
	if found, next := slugs(t, w); !slices.Equal(found, []string{"unpriced", "plain", "vendor/rich"}) || next != "" {
		t.Errorf("listed: %v %q", found, next)
	}
	if !strings.HasPrefix(w.Body.String(), `{"data":[`+poorly+",") || !strings.HasSuffix(w.Body.String(), ","+richly+`],"next_cursor":null}`+"\n") {
		t.Errorf("got  %s\nwant %s\nand  %s", w.Body, poorly, richly)
	}
	if w := e.visit("/models/plain"); !strings.Contains(w.Body.String(), `"input_usd_per_mtok":"4.166625","output_usd_per_mtok":"4.166625","cached_read`) {
		t.Errorf("a cost_plus price: %s", w.Body)
	}
	for _, path := range []string{"/models/vendor/rich", "/models/vendor%2Frich"} {
		if w := e.visit(path); w.Code != 200 || w.Body.String() != richly+"\n" {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := e.visit("/providers"); w.Body.String() != `{"data":[{"slug":"provider-plain","display_name":"provider-plain"},{"slug":"provider-vendor-rich","display_name":"The Vendor"}],"next_cursor":null}`+"\n" {
		t.Errorf("providers: %d %s", w.Code, w.Body)
	}
	for _, slug := range append([]string{"none", "", "vendor", "vendor/rich/", "Plain", "a%00"}, sorted(hidden)...) {
		if w := e.visit("/models/" + slug); w.Code != 404 || !strings.Contains(w.Body.String(), `"code":"not_found"`) || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Etag") != "" {
			t.Errorf("%s: %d %s %v", slug, w.Code, w.Body, w.Header())
		}
	}

	// What BDRouter pays, and what it calls things, is in no answer.
	for _, path := range []string{"/models", "/models/vendor/rich", "/providers"} {
		body := e.visit(path).Body.String()
		for _, secret := range []string{"7.7777", "3.3333", "54321", "2500", "upstream", "managed-default", "markup", "mode\"", "rate", "probe", rich.ID.String(), rich.ProviderModelID.String()} {
			if strings.Contains(body, secret) {
				t.Errorf("%s tells %s: %s", path, secret, body)
			}
		}
	}

	filtersAndPages(t, e)

	// Anybody may keep the answer, whatever cookie came with the request.
	tag := w.Header().Get("Etag")
	again := e.visit("/models", "If-None-Match", tag, "Cookie", SessionCookie+"=dev-only-not-a-session", "Origin", "https://elsewhere.example")
	if again.Code != 304 || again.Body.Len() != 0 || again.Header().Get("Etag") != tag || again.Header().Get("Cache-Control") != "public, max-age=60" || again.Header().Get("Vary") != "" {
		t.Errorf("got %d %s %v", again.Code, again.Body, again.Header())
	}
	exec("UPDATE models SET display_name = 'New' WHERE id = $1", plain.ID)
	e.fresh()
	if w := e.visit("/models", "If-None-Match", tag); w.Code != 200 || w.Header().Get("Etag") == tag {
		t.Errorf("after a change: %d %v", w.Code, w.Header())
	}

	// Without the database: from memory, then 503, which nobody may keep.
	exec("REVOKE SELECT ON models FROM bdrouter_app")
	if w := e.visit("/models"); w.Code != 200 {
		t.Errorf("from memory: %d %s", w.Code, w.Body)
	}
	e.fresh()
	if w := e.visit("/providers"); w.Code != 503 || !strings.Contains(w.Body.String(), `"code":"service_unavailable"`) || w.Header().Get("Retry-After") == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("without the database: %d %s %v", w.Code, w.Body, w.Header())
	}
}

func filtersAndPages(t *testing.T, e *authEnv) {
	t.Helper()
	for query, want := range map[string][]string{
		"modality=chat":                            {"unpriced", "plain", "vendor/rich"},
		"modality=embedding":                       nil,
		"provider=provider-plain":                  {"plain"},
		"provider=provider-vendor-rich":            {"unpriced", "vendor/rich"},
		"provider=upstream-plain":                  nil,
		"family=rich+ones":                         {"vendor/rich"},
		"family=rich":                              nil,
		"family=rich+ones&provider=provider-plain": nil,
	} {
		if found, next := slugs(t, e.visit("/models?"+query)); !slices.Equal(found, want) || next != "" {
			t.Errorf("%s: %v %q, want %v", query, found, next, want)
		}
	}
	first, next := slugs(t, e.visit("/models?limit=2"))
	rest, last := slugs(t, e.visit("/models?limit=2&cursor="+url.QueryEscape(next)))
	if !slices.Equal(first, []string{"unpriced", "plain"}) || !slices.Equal(rest, []string{"vendor/rich"}) || last != "" {
		t.Errorf("pages: %v, %v %q", first, rest, last)
	}
	for _, query := range []string{"limit=0", "limit=201", "cursor=x", "modality=image", "provider=" + strings.Repeat("a", 65), "family=" + strings.Repeat("a", 101)} {
		if w := e.visit("/models?" + query); w.Code != 422 || !strings.Contains(w.Body.String(), "validation_failed") {
			t.Errorf("%s: %d %s", query, w.Code, w.Body)
		}
	}
}

// offered is the text of what a request can use now, without staff's number for the hold.
func offered(t *testing.T, can catalog.Capabilities) string {
	t.Helper()
	can = can.Offered()
	can.ImageInputTokens = 0
	raw, err := json.Marshal(can)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func sorted(m map[string]string) (keys []string) {
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
