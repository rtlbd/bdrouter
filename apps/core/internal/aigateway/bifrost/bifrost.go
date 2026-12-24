// Package bifrost is the adapter between the port aigateway and the Bifrost gateway. All
// knowledge of that product in Core is in this package (ADR-04).
//
// It relies on behaviour that the contract tests observed on the pinned image, not on what
// the product documents; the comments name the test (CT-nn, tests/contract).
package bifrost

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const (
	dialTimeout = 5 * time.Second

	// maxRequestBytes is max_request_body_size_mb of deploy/bifrost/config.json. Bifrost cuts
	// the connection of a larger request, and the outcome would then look unknown.
	maxRequestBytes = 10 << 20

	// keyPrefix is what the value of a virtual key has to start with: see New.
	keyPrefix = "sk-bf-"

	// maxResponseBytes is far above what the largest output cap can produce.
	maxResponseBytes = 8 << 20
)

// Client speaks to one Bifrost instance. It implements aigateway.Gateway.
type Client struct {
	http             *http.Client
	baseURL          *url.URL
	profiles         map[string]*profile
	canaryProvider   string
	maxResponseBytes int64
}

// profile is a gateway profile: a virtual key of Bifrost.
type profile struct {
	key    config.Secret
	canary canary
}

var _ aigateway.Gateway = (*Client)(nil)

// New returns a client for the gateway of the configuration. It refuses a profile key
// without the prefix of virtual keys. Bifrost replaces such a value by a generated one, says
// so only in its log and calls itself healthy. On an existing database the configured value
// even goes on working until vk_rotation_cooldown ends (CT-21), so the canary would pass
// after the deployment and all requests would fail later.
func New(cfg config.Gateway) (*Client, error) {
	if !strings.HasPrefix(cfg.ManagedDefaultKey.Reveal(), keyPrefix) {
		return nil, errors.New("GATEWAY_PROFILE_KEY_MANAGED_DEFAULT must start with \"" + keyPrefix +
			"\": the gateway silently replaces any other key")
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &Client{
		http: &http.Client{
			// Without a Timeout: Core bounds a call by its context, for longer than Bifrost's
			// own timeouts, so that Bifrost gives up first (docs/ARCHITECTURE.md section 8.4).
			Transport: &http.Transport{
				Proxy:               nil, // the gateway is on a private network; HTTP_PROXY must not redirect it
				DialContext:         (&net.Dialer{Timeout: dialTimeout}).DialContext,
				TLSHandshakeTimeout: dialTimeout,
				Protocols:           protocols,
				DisableCompression:  true, // would add a header that Core did not choose
				MaxIdleConns:        100,
				MaxIdleConnsPerHost: 100,
				IdleConnTimeout:     90 * time.Second,
			},
			// A redirect would carry the credential to another place.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		baseURL:          cfg.BaseURL,
		profiles:         map[string]*profile{"managed-default": {key: cfg.ManagedDefaultKey}},
		canaryProvider:   cfg.CanaryProvider,
		maxResponseBytes: maxResponseBytes,
	}, nil
}

// post is one inference request to Bifrost.
type post struct {
	key     config.Secret
	id      uuid.UUID // the key of Bifrost's log row (ADR-12)
	traceID uuid.UUID
	labels  map[string]string // stored as metadata on that row
	body    []byte
}

// send sends a request to the chat endpoint. The headers below are the complete list; none
// of them comes from the customer (ADR-13, CT-11).
func (c *Client) send(ctx context.Context, p post) (answer, error) {
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("X-Bf-Vk", p.key.Reveal())
	header.Set("X-Request-Id", p.id.String())
	header.Set("Traceparent", fmt.Sprintf("00-%s-%s-01", hex.EncodeToString(p.traceID[:]), hex.EncodeToString(p.id[8:])))
	for name, value := range p.labels {
		header.Set("X-Bf-Lh-"+name, value)
	}
	return c.roundTrip(ctx, http.MethodPost, "/v1/chat/completions", header, p.body)
}

// answer is a response that was read to its end.
type answer struct {
	status int
	body   []byte
}

// errNotSent and errLost separate the two ways in which a call can end without an answer.
// Neither repeats the cause, which can contain the address of the gateway.
var (
	errNotSent = errors.New("no connection to the gateway")
	errLost    = errors.New("the connection to the gateway broke, or its answer is too large")
)

// roundTrip makes one HTTP request. With errLost, the status is set when it had arrived.
func (c *Client) roundTrip(ctx context.Context, method, path string, header http.Header, body []byte) (answer, error) {
	// Once there is a connection, the request may have been sent. net/http repeats a POST by
	// itself only when nothing was written, and then it asks for a connection again.
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { connected.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL.String()+path, bytes.NewReader(body))
	if err != nil {
		return answer{}, errNotSent
	}
	header.Set("User-Agent", "") // keeps net/http from sending its own
	request.Header = header
	response, err := c.http.Do(request)
	if err != nil {
		if connected.Load() {
			return answer{}, errLost
		}
		return answer{}, errNotSent
	}
	defer func() { _ = response.Body.Close() }()
	a := answer{status: response.StatusCode}
	a.body, err = io.ReadAll(io.LimitReader(response.Body, c.maxResponseBytes+1))
	if err != nil || int64(len(a.body)) > c.maxResponseBytes {
		return a, errLost
	}
	return a, nil
}
