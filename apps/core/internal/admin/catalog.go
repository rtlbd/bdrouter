package admin

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/backoffice"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricebook"
)

// createRow runs a POST that makes a row of the catalog, once for each Idempotency-Key.
func createRow[In, Out any](a *API, c call, run func(*idempotency.Claim, In) (Out, error)) error {
	body, raw, err := webapi.Body[In](c.r)
	if err != nil {
		return err
	}
	return a.once(c, uuid.Nil, raw, func(claim *idempotency.Claim) error {
		made, err := run(claim, body)
		if err != nil {
			return err
		}
		httpserver.WriteJSON(c.w, http.StatusCreated, made)
		return nil
	})
}

// changeRow runs a PATCH of the row that the path names.
func changeRow[In, Out any](c call, run func(uuid.UUID, In) (Out, error)) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	body, _, err := webapi.Body[In](c.r)
	if err != nil {
		return err
	}
	changed, err := run(id, body)
	return answer(c, changed, err)
}

func (a *API) listProviders(c call) error {
	q := webapi.ReadQuery(c.r)
	page, status := q.Page(), q.One("status", "active", "disabled")
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Backoffice.Providers(c.r.Context(), status, page)
	return answer(c, list, err)
}

func (a *API) createProvider(c call) error {
	return createRow(a, c, func(claim *idempotency.Claim, in backoffice.NewProvider) (backoffice.Provider, error) {
		return a.Backoffice.CreateProvider(c.r.Context(), c.client, c.session, claim, in)
	})
}

func (a *API) getProvider(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	provider, err := a.Backoffice.Provider(c.r.Context(), id)
	return answer(c, provider, err)
}

func (a *API) updateProvider(c call) error {
	return changeRow(c, func(id uuid.UUID, in backoffice.ProviderChange) (backoffice.UpdatedProvider, error) {
		return a.Backoffice.UpdateProvider(c.r.Context(), c.client, c.session, id, in)
	})
}

func (a *API) listProviderModels(c call) error {
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), backoffice.ProviderModelFilter{
		ProviderID: q.ID("provider_id"), Modality: q.One("modality", "chat", "embedding"), Status: q.One("status", "active", "deprecated", "disabled"),
	}
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Backoffice.ProviderModels(c.r.Context(), filter, page)
	return answer(c, list, err)
}

func (a *API) createProviderModel(c call) error {
	return createRow(a, c, func(claim *idempotency.Claim, in backoffice.NewProviderModel) (backoffice.ProviderModel, error) {
		return a.Backoffice.CreateProviderModel(c.r.Context(), c.client, c.session, claim, in)
	})
}

func (a *API) getProviderModel(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	model, err := a.Backoffice.ProviderModel(c.r.Context(), id)
	return answer(c, model, err)
}

func (a *API) updateProviderModel(c call) error {
	return changeRow(c, func(id uuid.UUID, in backoffice.ProviderModelChange) (backoffice.UpdatedProviderModel, error) {
		return a.Backoffice.UpdateProviderModel(c.r.Context(), c.client, c.session, id, in)
	})
}

func (a *API) listModels(c call) error {
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), backoffice.ModelFilter{
		Status: q.One("status", "draft", "active", "deprecated", "disabled"), Modality: q.One("modality", "chat", "embedding"),
		Visibility: q.One("visibility", "public", "private"),
	}
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Backoffice.Models(c.r.Context(), filter, page)
	return answer(c, list, err)
}

func (a *API) createModel(c call) error {
	return createRow(a, c, func(claim *idempotency.Claim, in backoffice.NewModel) (backoffice.Model, error) {
		return a.Backoffice.CreateModel(c.r.Context(), c.client, c.session, claim, in)
	})
}

// modelDetail is a model with the list price in force, which backoffice does not know.
type modelDetail struct {
	backoffice.ModelDetail
	Price *pricebook.ModelPrice `json:"price"`
}

func (a *API) getModel(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	model, err := a.Backoffice.Model(c.r.Context(), id)
	if err != nil {
		return err
	}
	price, err := a.Prices.InForce(c.r.Context(), id)
	return answer(c, modelDetail{model, price}, err)
}

func (a *API) updateModel(c call) error {
	return changeRow(c, func(id uuid.UUID, in backoffice.ModelChange) (backoffice.Model, error) {
		return a.Backoffice.UpdateModel(c.r.Context(), c.client, c.session, id, in)
	})
}

func (a *API) listRoutes(c call) error {
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), backoffice.RouteFilter{
		ModelID: q.ID("model_id"), ProviderModelID: q.ID("provider_model_id"), Status: q.One("status", "active", "disabled"),
	}
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Backoffice.Routes(c.r.Context(), filter, page)
	return answer(c, list, err)
}

func (a *API) createRoute(c call) error {
	return createRow(a, c, func(claim *idempotency.Claim, in backoffice.NewRoute) (backoffice.Route, error) {
		return a.Backoffice.CreateRoute(c.r.Context(), c.client, c.session, claim, in)
	})
}

func (a *API) getRoute(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	route, err := a.Backoffice.Route(c.r.Context(), id)
	return answer(c, route, err)
}

func (a *API) updateRoute(c call) error {
	return changeRow(c, func(id uuid.UUID, in backoffice.RouteChange) (backoffice.Route, error) {
		return a.Backoffice.UpdateRoute(c.r.Context(), c.client, c.session, id, in)
	})
}

func (a *API) probeRoute(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	route, err := a.Backoffice.RequestProbe(c.r.Context(), c.client, c.session, id)
	if err != nil {
		return err
	}
	httpserver.WriteJSON(c.w, http.StatusAccepted, route)
	return nil
}
