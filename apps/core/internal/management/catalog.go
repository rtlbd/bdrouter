package management

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

// catalogMaxAge is how long everybody may keep an answer of the public catalog: a working default.
const catalogMaxAge = time.Minute

// publicModel is a model as everybody may see it. No field may tell what BDRouter pays, how it computes
// a price, or how it calls the model at the provider and the gateway.
type publicModel struct {
	id               uuid.UUID
	Slug             string               `json:"slug"`
	DisplayName      string               `json:"display_name"`
	Description      *string              `json:"description"`
	Family           *string              `json:"family"`
	Modality         string               `json:"modality"`
	Status           string               `json:"status"`
	Provider         publicProvider       `json:"provider"`
	Capabilities     catalog.Capabilities `json:"capabilities"`
	ContextWindow    *int64               `json:"context_window"`
	MaxOutputTokens  int64                `json:"max_output_tokens"`
	DefaultOutputCap int64                `json:"default_output_cap"`
	Pricing          *publicPricing       `json:"pricing"`
}

type publicProvider struct {
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
}

type publicPricing struct {
	Input         string    `json:"input_usd_per_mtok"`
	Output        string    `json:"output_usd_per_mtok"`
	CachedRead    *string   `json:"cached_read_usd_per_mtok"`
	CachedWrite   *string   `json:"cached_write_usd_per_mtok"`
	PerRequest    *string   `json:"per_request_usd"`
	EffectiveFrom time.Time `json:"effective_from"`
}

// publicCatalog is what the endpoints that need no session read. They answer from memory, because
// nobody has to sign in to ask them.
type publicCatalog struct {
	models *catalog.Snapshot[[]publicModel] // the newest first
}

func newPublicCatalog(d Deps) publicCatalog {
	limits, prices := settings.New(d.Pool), pricing.Book{Pool: d.Pool}
	return publicCatalog{catalog.NewSnapshot("models of the public catalog", d.Log, func(ctx context.Context) ([]publicModel, error) {
		if d.Pool == nil {
			return nil, errors.New("there is no database") // as in the tests of the router
		}
		listed, err := catalog.Listed(ctx, d.Pool, d.Log)
		if err != nil {
			return nil, err
		}
		current, err := limits.Current(ctx)
		if err != nil {
			return nil, err
		}
		price, err := prices.Public(ctx)
		if err != nil {
			return nil, err
		}
		models := make([]publicModel, 0, len(listed))
		for _, m := range listed {
			models = append(models, public(m, price, current.PlatformOutputCap))
		}
		slices.SortFunc(models, func(a, b publicModel) int { return bytes.Compare(b.id[:], a.id[:]) })
		return models, nil
	})}
}

func public(m catalog.ListedModel, prices map[uuid.UUID]pricing.PublicPrice, platformCap int64) publicModel {
	can := m.Capabilities.Offered()
	can.ImageInputTokens = 0 // staff's bound for the hold, not what an image costs
	shown := publicModel{
		id: m.ID, Slug: m.Slug, DisplayName: m.DisplayName, Description: m.Description, Family: m.Family,
		Modality: "chat", Status: "active", // Listed has no others
		Provider: publicProvider{m.ProviderSlug, m.ProviderName}, Capabilities: can, ContextWindow: m.ContextWindow,
		MaxOutputTokens: min(m.MaxOutputTokens, platformCap), DefaultOutputCap: min(m.DefaultOutputCap, m.MaxOutputTokens, platformCap),
	}
	if p, found := prices[m.ID]; found {
		shown.Pricing = &publicPricing{
			Input: p.Input.String(), Output: p.Output.String(), CachedRead: optional(p.CachedRead), CachedWrite: optional(p.CachedWrite),
			PerRequest: optional(p.PerRequest), EffectiveFrom: p.EffectiveFrom.UTC(),
		}
	}
	return shown
}

func optional(d decimal.NullDecimal) *string {
	if !d.Valid {
		return nil
	}
	text := d.Decimal.String()
	return &text
}

// catalogModels returns every model of the public catalog. The callers share the slice.
func (a *API) catalogModels(c call) ([]publicModel, error) {
	models, err := a.catalog.models.Get(c.r.Context())
	if err != nil && c.r.Context().Err() == nil {
		err = errors.Join(err, problem.Unavailable(time.Second))
	}
	return models, err
}

func (a *API) listCatalogModels(c call) error {
	q := webapi.ReadQuery(c.r)
	page, modality, provider, family := q.Page(), q.One("modality", "chat", "embedding"), q.Text("provider", 64), q.Text("family", 100)
	if err := q.Err(); err != nil {
		return err
	}
	models, err := a.catalogModels(c)
	if err != nil {
		return err
	}
	var found []publicModel
	for _, m := range models {
		if bytes.Compare(m.id[:], page.Before[:]) >= 0 || modality != "" && m.Modality != modality || provider != "" && m.Provider.Slug != provider ||
			family != "" && (m.Family == nil || *m.Family != family) {
			continue
		}
		if found = append(found, m); len(found) > page.Limit { // one more shows that there is a next page
			break
		}
	}
	return webapi.Cacheable(c.w, c.r, catalogMaxAge, webapi.ListOf(found, page, func(m publicModel) uuid.UUID { return m.id }))
}

func (a *API) getCatalogModel(c call) error {
	models, err := a.catalogModels(c)
	if err != nil {
		return err
	}
	for _, m := range models {
		if m.Slug == c.r.PathValue("slug") {
			return webapi.Cacheable(c.w, c.r, catalogMaxAge, m)
		}
	}
	return problem.NotFound
}

func (a *API) listCatalogProviders(c call) error {
	models, err := a.catalogModels(c)
	if err != nil {
		return err
	}
	providers := []publicProvider{}
	for _, m := range models {
		if !slices.Contains(providers, m.Provider) {
			providers = append(providers, m.Provider)
		}
	}
	slices.SortFunc(providers, func(a, b publicProvider) int { return strings.Compare(a.Slug, b.Slug) })
	return webapi.Cacheable(c.w, c.r, catalogMaxAge, webapi.List[publicProvider]{Data: providers})
}
