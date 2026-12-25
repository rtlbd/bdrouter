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
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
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
		if err := c.checkCanary(ctx, p); err != nil {
			return fmt.Errorf("canary of the gateway profile %s: %w", name, err)
		}
	}
	return nil
}

func (c *Client) live(ctx context.Context) error {
	a, err := c.roundTrip(ctx, http.MethodGet, "/health", http.Header{}, nil)
	if err != nil {
		return err
	}
	if a.status != http.StatusOK {
		return fmt.Errorf("the gateway reports itself as unhealthy (HTTP %d)", a.status)
	}
	return nil
}

// checkCanary returns the result of a recent canary of the profile, or runs a new one.
func (c *Client) checkCanary(ctx context.Context, p *profile) error {
	p.canary.mu.Lock()
	defer p.canary.mu.Unlock()
	if time.Now().Before(p.canary.until) {
		return p.canary.err
	}
	err := c.runCanary(ctx, p.key)
	if ctx.Err() != nil {
		return ctx.Err() // the caller gave up, which says nothing about the gateway
	}
	p.canary.err, p.canary.until = err, time.Now().Add(passedFor)
	if err != nil {
		p.canary.until = time.Now().Add(failedFor)
	}
	return err
}

func (c *Client) runCanary(ctx context.Context, key config.Secret) error {
	body, err := encodeChat(aigateway.ChatRequest{
		Route:           aigateway.Route{Provider: c.canaryProvider, Model: canaryModel},
		Messages:        []aigateway.Message{{Role: "user", Parts: aigateway.Text("canary")}},
		MaxOutputTokens: aigateway.MinOutputTokens,
	}, false)
	if err != nil {
		return err
	}
	id := ids.New()
	a, err := c.send(ctx, post{key: key, id: id, traceID: id, labels: map[string]string{"Purpose": "canary"}, body: body})
	if err != nil {
		return err
	}
	var f failure
	if json.Unmarshal(a.body, &f) == nil && a.status == http.StatusForbidden && f.ExtraFields.ErrorType == "policy_model_blocked" {
		return nil
	}
	if a.status < 300 {
		return errors.New("the gateway accepted a model that is not allowed")
	}
	return classify(a)
}

func (c *canary) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.until = time.Time{}
}
