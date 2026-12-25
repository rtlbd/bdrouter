package inference

import (
	"errors"
	"log/slog"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// Deps are what the service works with.
type Deps struct {
	Pool               *pgxpool.Pool
	Keys               *apikeys.Gate
	PreAuth            *ratelimit.PreAuth
	Limiter            *ratelimit.Limiter
	Events             *securityevents.Recorder
	Gateway            aigateway.Completer // nil when there is none: every request is refused
	TrustedProxies     []netip.Prefix
	MessagesPerRequest int64
	Log                *slog.Logger
	Registry           prometheus.Registerer
}

// Service serves the Inference API.
type Service struct {
	keys           *apikeys.Gate
	preAuth        *ratelimit.PreAuth
	limiter        *ratelimit.Limiter
	events         *securityevents.Recorder
	trustedProxies []netip.Prefix
	maxMessages    int64

	catalog  catalog.Catalog
	listing  *catalog.Listing
	prices   pricing.Book
	billing  *billing.Billing
	settings *settings.Settings
	gateway  aigateway.Completer
	log      *slog.Logger
	alerts   *prometheus.CounterVec

	streamIdle, leaseRenewal time.Duration // set by tests
}

// NewService returns the service. Without a gateway it refuses every request before it touches a
// wallet.
func NewService(d Deps) (*Service, error) {
	if d.Pool == nil || d.Keys == nil || d.PreAuth == nil || d.Limiter == nil || d.Events == nil || d.Log == nil || d.Registry == nil {
		return nil, errors.New("the inference service lacks something that it works with")
	}
	if d.MessagesPerRequest < 1 {
		return nil, errors.New("the inference service needs a limit of messages")
	}
	s := &Service{
		keys: d.Keys, preAuth: d.PreAuth, limiter: d.Limiter, events: d.Events,
		trustedProxies: d.TrustedProxies, maxMessages: d.MessagesPerRequest,
		catalog:  catalog.Catalog{Pool: d.Pool},
		listing:  catalog.NewListing(d.Pool, d.Log),
		prices:   pricing.Book{Pool: d.Pool},
		billing:  billing.New(d.Pool),
		settings: settings.New(d.Pool),
		gateway:  d.Gateway,
		log:      d.Log,
		alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_inference_alerts_total",
			Help: "Events of the inference path that staff must look at.",
		}, []string{"event"}),
		streamIdle: streamIdle, leaseRenewal: leaseRenewal,
	}
	d.Registry.MustRegister(s.alerts)
	return s, nil
}
