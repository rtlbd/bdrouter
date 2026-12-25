package bifrost

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

var (
	windowStart = time.Date(2026, 3, 1, 10, 0, 0, 123_456_789, time.FixedZone("", 6*3600))
	windowEnd   = windowStart.Add(time.Hour)
	allPurposes = []aigateway.Purpose{aigateway.PurposeProbe, aigateway.PurposeCanary, aigateway.PurposeDriftCheck}
)

func platformID(n int) uuid.UUID {
	return uuid.MustParse(fmt.Sprintf("01900000-0000-7000-8000-%012x", n))
}

// platformRow is a row of the bulk route, n microseconds after the first possible one.
func platformRow(n int, change ...string) string {
	at := windowStart.UTC().Truncate(time.Microsecond).Add(time.Duration(n) * time.Microsecond)
	row := `{"id":"` + platformID(n).String() + `","timestamp":"` + at.Format(time.RFC3339Nano) + `","status":"success","provider":"a-provider",
		"model":"a-model","number_of_retries":1,"cost":99,"metadata":{"purpose":"probe","x":"` + marker + `"},"error_details":{"status_code":7},
		"token_usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7,"cost":{"total_cost":99}}}`
	return strings.NewReplacer(change...).Replace(row)
}

// logs answers the bulk route out of rows.
type logs struct {
	rows  []string
	total func(request int) int // nil: the number of rows
	asked []url.Values
}

func (l *logs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	l.asked = append(l.asked, query)
	limit, _ := strconv.Atoi(query.Get("limit"))
	offset, _ := strconv.Atoi(query.Get("offset"))
	offset = min(offset, len(l.rows))
	total := len(l.rows)
	if l.total != nil {
		total = l.total(len(l.asked))
	}
	page := l.rows[offset:min(offset+limit, len(l.rows))]
	_, _ = fmt.Fprintf(w, `{"logs":[%s],"pagination":{"total_count":%d},"stats":{},"has_logs":true}`, strings.Join(page, ","), total)
}

func list(t *testing.T, l *logs) ([]aigateway.PlatformCall, error) {
	t.Helper()
	e, _ := newEvidence(t, l.ServeHTTP)
	calls, err := e.ListEvidence(t.Context(), windowStart, windowEnd, allPurposes)
	if err != nil && (calls != nil || strings.Contains(err.Error(), marker)) {
		t.Errorf("a part of the calls, or text of the gateway: %+v, %v", calls, err)
	}
	return calls, err
}

func TestListEvidence(t *testing.T) {
	l := &logs{}
	for n := range 2*evidencePage + 1 {
		l.rows = append(l.rows, platformRow(n))
	}
	l.rows[1] = platformRow(1, `"success"`, `"processing"`, `"probe"`, `"canary"`)
	got, err := list(t, l)
	if err != nil || len(got) != len(l.rows) {
		t.Fatalf("%d calls, %v", len(got), err)
	}
	at := windowStart.UTC().Truncate(time.Microsecond)
	want := []aigateway.PlatformCall{
		// The cost of the gateway is not there, and the status of the row is not taken.
		{AttemptID: platformID(0), StartedAt: at, Purpose: aigateway.PurposeProbe, Evidence: aigateway.Evidence{
			State: aigateway.EvidenceTerminal, Succeeded: true, Usage: &aigateway.Usage{InputTokens: 5, OutputTokens: 2, TotalTokens: 7},
			Served: aigateway.ServedRoute{Provider: "a-provider", Model: "a-model"}, Retries: 1}},
		{AttemptID: platformID(1), StartedAt: at.Add(time.Microsecond), Purpose: aigateway.PurposeCanary,
			Evidence: aigateway.Evidence{State: aigateway.EvidenceProcessing}},
	}
	if !reflect.DeepEqual(got[:2], want) {
		t.Errorf("got  %+v\nwant %+v", got[:2], want)
	}
	for i, call := range got {
		if call.AttemptID != platformID(i) {
			t.Fatalf("call %d is %s", i, call.AttemptID)
		}
	}
	for i, asked := range l.asked {
		want := url.Values{
			"start_time": {"2026-03-01T04:00:00.123456Z"}, "end_time": {"2026-03-01T05:00:00.123456Z"},
			"metadata_purpose": {`["probe","canary","drift-check"]`}, "sort_by": {"timestamp"}, "order": {"asc"},
			"limit": {"500"}, "offset": {strconv.Itoa(i * 500)},
		}
		if !reflect.DeepEqual(asked, want) {
			t.Errorf("request %d: %v", i, asked)
		}
	}
	if len(l.asked) != 3 {
		t.Errorf("%d requests", len(l.asked))
	}

	if none, err := list(t, &logs{}); err != nil || len(none) != 0 {
		t.Errorf("an empty window: %v, %v", none, err)
	}
}

func TestListEvidenceNeedsAPurpose(t *testing.T) {
	e, admin := newEvidence(t, func(http.ResponseWriter, *http.Request) {})
	for _, purposes := range [][]aigateway.Purpose{nil, {}, {""}, {aigateway.PurposeProbe, ""}} {
		if calls, err := e.ListEvidence(t.Context(), windowStart, windowEnd, purposes); err == nil || calls != nil {
			t.Errorf("%q: %v", purposes, calls)
		}
	}
	admin.made(t)
}

// The gateway ignores a filter that it cannot read and answers with other rows (CT-25).
func TestListEvidenceRefusesRowsThatDoNotFit(t *testing.T) {
	first := windowStart.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	last := windowEnd.UTC().Truncate(time.Microsecond)
	if calls, err := list(t, &logs{rows: []string{platformRow(0, first, last.Format(time.RFC3339Nano))}}); err != nil || len(calls) != 1 {
		t.Errorf("the end belongs to the window: %v", err)
	}
	for name, row := range map[string]string{
		"before the window": platformRow(0, first, windowStart.Add(-time.Microsecond).Format(time.RFC3339Nano)),
		"after the window":  platformRow(0, first, last.Add(time.Microsecond).Format(time.RFC3339Nano)),
		"without a time":    platformRow(0, `"timestamp"`, `"x"`),
		"other purpose":     platformRow(0, `"probe"`, `"test"`),
		"no purpose":        platformRow(0, `"purpose"`, `"org"`),
		"no metadata":       platformRow(0, `"metadata"`, `"x"`),
		"strange purpose":   platformRow(0, `"probe"`, `["probe"]`),
		"strange id":        platformRow(0, platformID(0).String(), marker),
		"unknown state":     platformRow(0, `"success"`, `"`+marker+`"`),
	} {
		l := &logs{rows: []string{platformRow(1), row}}
		if _, err := list(t, l); portError(err) != asked(200) || len(l.asked) != 1 {
			t.Errorf("%s: %v after %d requests", name, err, len(l.asked))
		}
	}
	for name, answer := range map[string]http.HandlerFunc{
		"no total":    respond(200, `{"logs":[],"pagination":{}}`),
		"not JSON":    respond(200, marker),
		"other shape": respond(200, `{"logs":"x","pagination":{"total_count":0}}`),
	} {
		e, _ := newEvidence(t, answer)
		if _, err := e.ListEvidence(t.Context(), windowStart, windowEnd, allPurposes); portError(err) != asked(200) {
			t.Errorf("%s: %v", name, err)
		}
	}
	e, _ := newEvidence(t, respond(500, `{}`))
	if _, err := e.ListEvidence(t.Context(), windowStart, windowEnd, allPurposes); portError(err) != asked(500) {
		t.Errorf("failure of the store: %v", err)
	}
}

func TestListEvidenceWhileCallsComeIn(t *testing.T) {
	rows := func(n int) []string {
		all := make([]string, n)
		for i := range all {
			all[i] = platformRow(i)
		}
		return all
	}
	// The second page of the first reading has another total, and all readings after it are quiet.
	l := &logs{rows: rows(evidencePage + 2), total: func(request int) int {
		if request == 1 {
			return evidencePage + 1
		}
		return evidencePage + 2
	}}
	if calls, err := list(t, l); err != nil || len(calls) != evidencePage+2 || len(l.asked) != 4 {
		t.Errorf("%d calls after %d requests, %v", len(calls), len(l.asked), err)
	}

	// It never becomes quiet: one reading and three more, each of two pages.
	l = &logs{rows: rows(evidencePage + 2), total: func(request int) int { return evidencePage + 1 + request }}
	if _, err := list(t, l); portError(err) != asked(200) || len(l.asked) != 2*evidenceReadings {
		t.Errorf("%v after %d requests", err, len(l.asked))
	}

	// The total is the same, but a row was there twice or is missing.
	twice := rows(evidencePage + 2)
	twice[evidencePage] = twice[0]
	for name, l := range map[string]*logs{
		"twice":    {rows: twice},
		"missing":  {rows: rows(3), total: func(int) int { return 4 }},
		"too many": {rows: rows(3), total: func(int) int { return 2 }},
	} {
		if _, err := list(t, l); portError(err) != asked(200) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// gatewaySettings answers the three routes that CheckConfiguration reads, as the pinned image does (CT-21).
func gatewaySettings(change ...string) http.HandlerFunc {
	answers := map[string]string{
		"/api/config": `{"auth_config":{"admin_username":{"value":"` + marker + `"}},
			"client_config":{"enforce_auth_on_inference":true,"allow_direct_keys":false,"disable_content_logging":true},
			"framework_config":{"pricing_url":"file:///app/datasheets/pricing.json","model_parameters_url":"file:///app/datasheets/model-parameters.json"}}`,
		"/api/skills":              `{"skills":[],"total":0,"limit":1,"offset":0}`,
		"/api/prompt-repo/folders": `{"folders":[]}`,
	}
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.NewReplacer(change...).Replace(answers[r.URL.Path]))
	}
}

func TestCheckConfiguration(t *testing.T) {
	e, admin := newEvidence(t, gatewaySettings())
	if got, err := e.CheckConfiguration(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("as expected: %q, %v", got, err)
	}
	admin.made(t, askHealth, askLogin, "GET /api/config", "GET /api/skills?limit=1", "GET /api/prompt-repo/folders")

	for name, test := range map[string]struct {
		change []string
		want   []string
	}{
		"prices":              {[]string{"file:///app/datasheets/pricing.json", "https://" + marker}, []string{"pricing_url"}},
		"model parameters":    {[]string{"model-parameters.json", marker}, []string{"model_parameters_url"}},
		"open inference":      {[]string{`"enforce_auth_on_inference":true`, `"enforce_auth_on_inference":false`}, []string{"enforce_auth_on_inference"}},
		"direct keys":         {[]string{`"allow_direct_keys":false`, `"allow_direct_keys":true`}, []string{"allow_direct_keys"}},
		"content":             {[]string{`"disable_content_logging":true`, `"disable_content_logging":false`}, []string{"disable_content_logging"}},
		"hidden types":        {[]string{`"allow_direct_keys"`, `"hidden_request_types":["` + marker + `"],"allow_direct_keys"`}, []string{"hidden_request_types"}},
		"a skill":             {[]string{`"total":0`, `"total":1`}, []string{"skills"}},
		"a folder":            {[]string{`"folders":[]`, `"folders":[{"id":"` + marker + `"}]`}, []string{"prompt_folders"}},
		"no section at all":   {[]string{"client_config", "x"}, []string{"enforce_auth_on_inference", "allow_direct_keys", "disable_content_logging"}},
		"settings without it": {[]string{"framework_config", "x"}, []string{"pricing_url", "model_parameters_url"}},
	} {
		e, _ := newEvidence(t, gatewaySettings(test.change...))
		got, err := e.CheckConfiguration(t.Context())
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
		if text, _ := json.Marshal(got); strings.Contains(string(text), marker) {
			t.Errorf("%s: a value came through: %s", name, text)
		}
	}

	// Without an answer nothing is known, which is not the same as nothing found.
	for name, answer := range map[string]http.HandlerFunc{
		"no number of skills": gatewaySettings(`"total"`, `"x"`),
		"no list of folders":  gatewaySettings(`"folders":[]`, `"folders":null`),
		"strange shape":       gatewaySettings(`"allow_direct_keys":false`, `"allow_direct_keys":"no"`),
	} {
		e, _ := newEvidence(t, answer)
		if got, err := e.CheckConfiguration(t.Context()); got != nil || portError(err) != asked(200) {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	e, _ = newEvidence(t, respond(500, "{}"))
	if got, err := e.CheckConfiguration(t.Context()); got != nil || portError(err) != asked(500) {
		t.Errorf("failure of the store: %q, %v", got, err)
	}
}
