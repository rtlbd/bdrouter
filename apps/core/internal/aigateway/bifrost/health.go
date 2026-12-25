package bifrost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

const (
	// Readiness is polled by several parties every few seconds. A canary that passed is good
	// for passedFor; one that failed is repeated sooner, so that a recovery shows quickly.
	passedFor = 15 * time.Second
	failedFor = 2 * time.Second

	// canaryModel must never exist: see Health.
	canaryModel = "bdrouter-canary"
)

// canary remembers the last canary of a profile.
type canary struct {
	mu    sync.Mutex
	err   error
	until time.Time // the zero time: no result
}

// Health implements aigateway.Gateway.
//
// Bifrost starts and reports itself as healthy when it has silently replaced or skipped the
// virtual key (CT-21), so liveness is not enough. The canary of a profile is a chat request
// for a model that the key does not allow. The only good answer is the refusal of that
// model: Bifrost gives it after it has accepted the key and found the provider on it, and
// a wrong, missing or inactive key gets another one (CT-03, CT-06). The request never
// reaches a provider. So it costs nothing, needs no provider account, and the failure of
// one provider does not take all models out of service.
func (c *Client) Health(ctx context.Context) error {
	if err := c.live(ctx); err != nil {
		for _, p := range c.profiles {
			p.canary.forget() // the gateway may come back with another configuration
		}
		return err
	}
	for name, p := range c.profiles {
		if err := c.checkCanary(ctx, name, p); err != nil {
			return fmt.Errorf("canary of the gateway profile %s: %w", name, err)
		}
	}
	return nil
}

var errNotAlive = errors.New("the gateway reports itself as unhealthy")

func (c *Client) live(ctx context.Context) error {
	a, err := c.roundTrip(ctx, http.MethodGet, "/health", http.Header{}, nil)
	if err != nil {
		return err
	}
	if a.status != http.StatusOK {
		return fmt.Errorf("%w (HTTP %d)", errNotAlive, a.status)
	}
	return nil
}

// checkCanary returns the result of a recent canary of the profile, or runs a new one.
func (c *Client) checkCanary(ctx context.Context, name string, p *profile) error {
	p.canary.mu.Lock()
	defer p.canary.mu.Unlock()
	if time.Now().Before(p.canary.until) {
		return p.canary.err
	}
	_, err := c.runCanary(ctx, name)
	if ctx.Err() != nil {
		return ctx.Err() // the caller gave up, which says nothing about the gateway
	}
	p.canary.err, p.canary.until = err, time.Now().Add(passedFor)
	if err != nil {
		p.canary.until = time.Now().Add(failedFor)
	}
	return err
}

// The words of a canary that did not pass.
const (
	keyRefused       = "key_refused"
	notRefused       = "not_refused"
	unexpectedAnswer = "unexpected_answer"
)

// runCanary returns the error of a canary, and the word for it.
func (c *Client) runCanary(ctx context.Context, profile string) (string, error) {
	p, refused := c.prepare(aigateway.ChatRequest{
		Purpose: aigateway.PurposeCanary, AttemptID: ids.New(),
		Route:           aigateway.Route{Profile: profile, Provider: c.canaryProvider, Model: canaryModel},
		Messages:        []aigateway.Message{{Role: "user", Parts: aigateway.Text("canary")}},
		MaxOutputTokens: aigateway.MinOutputTokens,
	}, false)
	if refused != nil {
		return unexpectedAnswer, refused
	}
	a, err := c.send(ctx, p)
	if err != nil {
		return unexpectedAnswer, err
	}
	var f failure
	if json.Unmarshal(a.body, &f) == nil && a.status == http.StatusForbidden && f.ExtraFields.ErrorType == "policy_model_blocked" {
		return "", nil
	}
	switch {
	case a.status < 300:
		return notRefused, errors.New("the gateway accepted a model that is not allowed")
	case a.status == http.StatusUnauthorized:
		return keyRefused, classify(a, aigateway.PurposeCanary)
	}
	return unexpectedAnswer, classify(a, aigateway.PurposeCanary)
}

// Inspect implements aigateway.HealthInspector. It runs every canary anew.
func (c *Client) Inspect(ctx context.Context) aigateway.HealthReport {
	switch err := c.live(ctx); {
	case errors.Is(err, errNotAlive):
		return aigateway.HealthReport{Liveness: "unhealthy"}
	case err != nil:
		return aigateway.HealthReport{Liveness: "unreachable"}
	}
	report := aigateway.HealthReport{Canaries: map[string]string{}}
	for name := range c.profiles {
		report.Canaries[name], _ = c.runCanary(ctx, name)
	}
	return report
}

func (c *canary) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.until = time.Time{}
}
