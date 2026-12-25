package management

import (
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/unbuilt"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

// publicCatalog is what the endpoints that need no session read.
type publicCatalog struct {
	listing *catalog.Listing
	prices  pricing.Book
}

func newPublicCatalog(d Deps) publicCatalog {
	return publicCatalog{listing: catalog.NewListing(d.Pool, d.Log), prices: pricing.Book{Pool: d.Pool}}
}

func (a *API) listCatalogModels(c call) error {
	if _, err := a.catalog.listing.Models(c.r.Context()); err != nil {
		return err
	}
	if _, err := a.catalog.prices.Public(c.r.Context()); err != nil {
		return err
	}
	return unbuilt.Err
}

func (a *API) getCatalogModel(call) error { return unbuilt.Err }

func (a *API) listCatalogProviders(call) error { return unbuilt.Err }
