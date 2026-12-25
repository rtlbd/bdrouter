package bifrost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const (
	// evidenceTimeout limits each call to the management API. The callers need no limit of
	// their own. Without PostgreSQL, Bifrost can keep a call waiting for 10 s (CT-27).
	evidenceTimeout = 5 * time.Second

	// The pause after a failed login. It starts at the first value and doubles up to the
	// second one.
	firstLoginPause = time.Second
	maxLoginPause   = time.Minute

	// sessionCookie holds the token of an admin session (CT-25).
	sessionCookie = "token"
)

// Evidence reads the request log of one Bifrost instance through its management API. It
// implements aigateway.EvidenceReader, aigateway.EvidenceHealthReader, and in platform.go
// aigateway.EvidenceLister and aigateway.ConfigurationChecker. It is safe for concurrent use. It only reads: the one thing that it creates is its own session.
type Evidence struct {
	link
	username, password config.Secret
	timeout            time.Duration

	mu       sync.Mutex
	session  config.Secret // the token of the current session, empty before the first login
	failures int           // logins that did not help, since the last call that worked
	retryAt  time.Time     // no login before
	refusal  *aigateway.Error
}

var (
	_ aigateway.EvidenceReader       = (*Evidence)(nil)
	_ aigateway.EvidenceHealthReader = (*Evidence)(nil)
)

// NewEvidence returns a reader for the gateway of the configuration. It makes no call.
func NewEvidence(cfg config.GatewayEvidence) (*Evidence, error) {
	if cfg.BaseURL == nil || cfg.Username.Reveal() == "" || cfg.Password.Reveal() == "" {
		return nil, errors.New("the address and the administrative credential of the gateway are required")
	}
	return &Evidence{
		link: newLink(cfg.BaseURL), username: cfg.Username, password: cfg.Password, timeout: evidenceTimeout,
	}, nil
}

// The values of the status of a log row (framework/logstore at the tag, CT-07, CT-08).
const (
	rowProcessing = "processing"
	rowSuccess    = "success"
	rowError      = "error"
	rowCancelled  = "cancelled"
)

// logRow lists the fields of a log row that Core reads. Among the others are text of the
// provider and names of the platform's keys.
type logRow struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Usage    *usage `json:"token_usage"` // the complete record; the columns of the table are lossy (BF-45)
	Retries  int    `json:"number_of_retries"`
	Error    struct {
		StatusCode int `json:"status_code"`
	} `json:"error_details"`
}

// FetchEvidence implements aigateway.EvidenceReader.
func (e *Evidence) FetchEvidence(ctx context.Context, attemptID uuid.UUID) (aigateway.Evidence, error) {
	a, failure := e.get(ctx, "/api/logs/"+attemptID.String())
	if failure != nil {
		return aigateway.Evidence{}, failure
	}
	if a.status == http.StatusNotFound {
		// Without its log, Bifrost has no such route and answers 404 as well. That must not
		// look like a request without a row, so here, and only here, the text decides.
		var f struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(a.body, &f) == nil && f.Error.Message == "log not found" {
			return aigateway.Evidence{State: aigateway.EvidenceNotFound}, nil
		}
		return aigateway.Evidence{}, notAsked(a.status)
	}
	var row logRow
	if a.status != http.StatusOK || json.Unmarshal(a.body, &row) != nil || row.ID != attemptID.String() {
		return aigateway.Evidence{}, notAsked(a.status)
	}
	evidence, ok := row.evidence()
	if !ok {
		return aigateway.Evidence{}, notAsked(a.status)
	}
	return evidence, nil
}

// evidence translates the row. It fails for a state that nobody has read about.
func (row logRow) evidence() (aigateway.Evidence, bool) {
	switch row.Status {
	case rowProcessing:
		return aigateway.Evidence{State: aigateway.EvidenceProcessing}, true
	case rowSuccess, rowError, rowCancelled:
		return aigateway.Evidence{
			State: aigateway.EvidenceTerminal, Succeeded: row.Status == rowSuccess, Usage: row.Usage.normalized(),
			Served:  aigateway.ServedRoute{Provider: row.Provider, Model: row.Model},
			Retries: row.Retries, UpstreamStatus: row.Error.StatusCode,
		}, true
	default:
		return aigateway.Evidence{}, false
	}
}

// EvidenceHealth implements aigateway.EvidenceHealthReader.
func (e *Evidence) EvidenceHealth(ctx context.Context) (aigateway.EvidenceHealth, error) {
	a, failure := e.get(ctx, "/api/logs/dropped")
	if failure != nil {
		return aigateway.EvidenceHealth{}, failure
	}
	var counter struct {
		Dropped *int64 `json:"dropped_requests"` // the total; the other counter is a part of it
	}
	// A missing counter is not zero losses.
	if a.status != http.StatusOK || json.Unmarshal(a.body, &counter) != nil || counter.Dropped == nil {
		return aigateway.EvidenceHealth{}, notAsked(a.status)
	}
	return aigateway.EvidenceHealth{DroppedRecords: *counter.Dropped}, nil
}

// notAsked is the error of a lookup that got no usable answer. The status is 0 when there
// was none at all.
func notAsked(status int) *aigateway.Error {
	e := &aigateway.Error{FaultDomain: aigateway.FaultGateway, Retryable: true, UpstreamStatus: status}
	if status == 0 {
		e.Reason = aigateway.ReasonUnreachable
	}
	return e
}

// get reads one resource with the current session. When Bifrost refuses the session, it logs
// in again and tries once more.
func (e *Evidence) get(ctx context.Context, path string) (answer, *aigateway.Error) {
	var refused config.Secret
	for {
		session, failure := e.login(ctx, refused)
		if failure != nil {
			return answer{}, failure
		}
		header := http.Header{}
		header.Set("Cookie", sessionCookie+"="+session.Reveal())
		a, err := e.call(ctx, http.MethodGet, path, header, nil)
		if err != nil {
			return answer{}, notAsked(0)
		}
		if a.status != http.StatusUnauthorized {
			e.worked()
			return a, nil
		}
		if refused.Reveal() != "" { // the new session is refused too
			return answer{}, e.pause(notAsked(a.status))
		}
		refused = session
	}
}

// login returns the current session. It opens one when there is none, or when the current
// one is the refused one.
//
// A refusal does not mean that the session has ended. Bifrost keeps its sessions in
// PostgreSQL and also answers 401 when it cannot read them; the session works again
// afterwards (CT-25). So the health of Bifrost is checked first, and a session is replaced
// only by a new one. The pause keeps a wrong password, or a database that is down, from
// causing a login, which is a slow password hash, for every row that settlement looks up.
func (e *Evidence) login(ctx context.Context, refused config.Secret) (config.Secret, *aigateway.Error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if current := e.session.Reveal(); current != "" && current != refused.Reveal() {
		return e.session, nil
	}
	if time.Now().Before(e.retryAt) {
		return config.Secret{}, e.refusal
	}
	session, failure := e.openSession(ctx)
	if failure != nil {
		if ctx.Err() != nil {
			return config.Secret{}, failure // the caller gave up, which says nothing about the gateway
		}
		return config.Secret{}, e.pauseLocked(failure)
	}
	e.session = session
	return session, nil
}

func (e *Evidence) openSession(ctx context.Context) (config.Secret, *aigateway.Error) {
	a, err := e.call(ctx, http.MethodGet, "/health", http.Header{}, nil)
	if err != nil || a.status != http.StatusOK {
		return config.Secret{}, notAsked(a.status)
	}
	body, err := json.Marshal(map[string]string{"username": e.username.Reveal(), "password": e.password.Reveal()})
	if err != nil {
		return config.Secret{}, notAsked(0)
	}
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	response, err := e.open(ctx, http.MethodPost, "/api/session/login", header, body)
	if err != nil {
		return config.Secret{}, notAsked(0)
	}
	defer func() { _ = response.Body.Close() }()
	if _, err := e.read(response); err != nil {
		return config.Secret{}, notAsked(0)
	}
	if response.StatusCode == http.StatusOK {
		for _, cookie := range response.Cookies() {
			if cookie.Name == sessionCookie && cookie.Value != "" {
				return config.NewSecret(cookie.Value), nil
			}
		}
	}
	return config.Secret{}, notAsked(response.StatusCode)
}

// call is roundTrip with the limit of time.
func (e *Evidence) call(ctx context.Context, method, path string, header http.Header, body []byte) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	return e.roundTrip(ctx, method, path, header, body)
}

// pause delays the next login and returns the failure.
func (e *Evidence) pause(failure *aigateway.Error) *aigateway.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pauseLocked(failure)
}

func (e *Evidence) pauseLocked(failure *aigateway.Error) *aigateway.Error {
	delay := maxLoginPause
	if e.failures < 6 { // 2^6 s is above the maximum
		delay = min(delay, firstLoginPause<<e.failures)
	}
	e.failures++
	e.retryAt, e.refusal = time.Now().Add(delay), failure
	return failure
}

// worked ends the pause.
func (e *Evidence) worked() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failures, e.retryAt = 0, time.Time{}
}
