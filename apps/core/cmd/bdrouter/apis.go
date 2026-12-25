package main

import (
	"context"
	"maps"
	"runtime"

	"github.com/rtlbd/bdrouter/apps/core/internal/admin"
	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/backoffice"
	"github.com/rtlbd/bdrouter/apps/core/internal/control"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/identity"
	"github.com/rtlbd/bdrouter/apps/core/internal/management"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/health"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricebook"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// apiGrace is how long the requests of the two APIs may take to finish after a stop signal. None of
// them waits for the gateway: they read a body, work in the database, and write an answer.
const apiGrace = httpserver.BodyReadTimeout + httpserver.WriteTimeout

// runAPI runs the Management API until ctx ends. It has no way to the gateway.
func runAPI(ctx context.Context, env environment) error {
	cfg, err := config.LoadAPI(env.getenv)
	if err != nil {
		return invalidConfiguration(err)
	}
	client, err := valkey.Open(cfg.ValkeyURL, "api")
	if err != nil {
		return invalidConfiguration(err)
	}
	defer client.Close()
	b, err := newBase(ctx, env, cfg.LogLevel, cfg.Database)
	if err != nil {
		return err
	}
	api, mail, err := b.managementAPI(cfg, client, securityevents.NewRecorder(b.pool, b.log, b.registry))
	if err != nil {
		return invalidConfiguration(err)
	}
	return b.run(ctx, parts{
		checks:       []health.Check{b.databaseCheck()},
		surfaces:     b.listeners(cfg.MaxRequestBodyBytes, surfaceAt{cfg.ManagementAddr, managementSurface(api)}),
		internalAddr: cfg.InternalAddr, grace: apiGrace,
		jobs: []job{mail},
	})
}

// runAdmin runs the Admin API until ctx ends. It has no way to the gateway.
func runAdmin(ctx context.Context, env environment) error {
	cfg, err := config.LoadAdmin(env.getenv)
	if err != nil {
		return invalidConfiguration(err)
	}
	client, err := valkey.Open(cfg.ValkeyURL, "admin")
	if err != nil {
		return invalidConfiguration(err)
	}
	defer client.Close()
	b, err := newBase(ctx, env, cfg.LogLevel, cfg.Database)
	if err != nil {
		return err
	}
	api, err := b.adminAPI(cfg, client, securityevents.NewRecorder(b.pool, b.log, b.registry))
	if err != nil {
		return invalidConfiguration(err)
	}
	return b.run(ctx, parts{
		checks:       []health.Check{b.databaseCheck()},
		surfaces:     b.listeners(cfg.MaxRequestBodyBytes, surfaceAt{cfg.AdminAddr, adminSurface(api)}),
		internalAddr: cfg.InternalAddr, grace: apiGrace,
	})
}

// newPasswords leaves a processor for other work while passwords are hashed.
func newPasswords() *crypto.Passwords { return crypto.NewPasswords(max(1, runtime.GOMAXPROCS(0)-1)) }

// managementAPI returns the API and the job that sends its email.
func (b base) managementAPI(cfg config.API, client valkey.Client, events *securityevents.Recorder) (*management.API, job, error) {
	mail := notify.NewQueue(notify.NewSMTP(cfg.Mail), b.log, b.registry)
	invalidator := apikeys.NewInvalidator(client, b.log, b.registry)
	api, err := management.New(management.Deps{
		Pool: b.pool,
		Identity: identity.New(identity.Deps{
			Pool: b.pool, Sessions: cfg.Sessions, TOTPKeys: cfg.TOTPKeys, Console: cfg.Console, Passwords: newPasswords(),
			Throttle: ratelimit.NewThrottle(client, crypto.NewHasher(cfg.Sessions.Key, crypto.ForThrottles), "customer", b.log, b.registry),
			Events:   events, Mail: mail, Log: b.log, Invalidator: invalidator,
		}),
		Keys:        apikeys.NewService(b.pool, cfg.APIKeyPeppers, invalidator, mail, cfg.MaxActiveKeysPerOrg),
		Idempotency: idempotency.New(b.pool, crypto.NewHasher(cfg.Sessions.Key, crypto.ForIdempotency)),
		Sessions:    cfg.Sessions, Console: cfg.Console, TrustedProxies: cfg.TrustedProxies, Log: b.log,
	})
	return api, job{"mail", mail.Run}, err
}

func (b base) adminAPI(cfg config.Admin, client valkey.Client, events *securityevents.Recorder) (*admin.API, error) {
	priceAlerts, settingAlerts := pricebook.NewAlerts(b.log, b.registry), control.NewAlerts(b.log, b.registry)
	requests := approvals.New(b.pool, approvalKinds(priceAlerts, settingAlerts))
	return admin.New(admin.Deps{
		Pool: b.pool,
		Staff: staff.New(staff.Deps{
			Pool: b.pool, Sessions: cfg.Sessions, TOTPKeys: cfg.TOTPKeys, Passwords: newPasswords(),
			Throttle: ratelimit.NewThrottle(client, crypto.NewHasher(cfg.Sessions.Key, crypto.ForThrottles), "staff", b.log, b.registry),
			Events:   events, Log: b.log,
		}, b.registry),
		Approvals: requests, Backoffice: backoffice.New(b.pool, requests),
		Prices: pricebook.New(b.pool, requests, priceAlerts), Control: control.New(b.pool, requests, settingAlerts),
		GatewayVersion: gatewayVersion(),
		Idempotency:    idempotency.New(b.pool, crypto.NewHasher(cfg.Sessions.Key, crypto.ForIdempotency)),
		Events:         events, Sessions: cfg.Sessions, Console: cfg.Console, TrustedProxies: cfg.TrustedProxies, Log: b.log,
	})
}

// approvalKinds returns every kind of change that needs a second person.
func approvalKinds(prices *pricebook.Alerts, settings *control.Alerts) map[string]approvals.Kind {
	kinds := backoffice.Kinds()
	maps.Copy(kinds, pricebook.Kinds(prices))
	maps.Copy(kinds, control.Kinds(settings))
	return kinds
}
