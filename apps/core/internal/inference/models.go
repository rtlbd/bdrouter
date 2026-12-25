package inference

import (
	"net/http"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

// model is a model as the API shows it. Prices and capabilities are in the public catalog.
type model struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

func (s *Service) listModels(w http.ResponseWriter, r *http.Request) {
	models, err := s.models(w, r)
	if err != nil {
		s.refuse(w, r, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{"list", models})
}

// getModel gives one answer for every model that the list does not show to this key.
func (s *Service) getModel(w http.ResponseWriter, r *http.Request) {
	models, err := s.models(w, r)
	if err != nil {
		s.refuse(w, r, err)
		return
	}
	for _, m := range models {
		if m.ID == r.PathValue("model") {
			httpserver.WriteJSON(w, http.StatusOK, m)
			return
		}
	}
	s.refuse(w, r, refused(errModelNotFound))
}

// models returns what the key of the request may use, ordered by slug. It counts as one request of the
// minute, takes no slot, and works without credit and in drain mode, because it costs nothing.
func (s *Service) models(w http.ResponseWriter, r *http.Request) ([]model, error) {
	access, err := s.authenticate(r, apikeys.ScopeModelsRead)
	if err != nil {
		return nil, err
	}
	if err := limited(w.Header(), s.limiter.Request(r.Context(), access.Caller)); err != nil {
		return nil, err
	}
	listed, err := s.listing.Models(r.Context())
	if err != nil {
		if r.Context().Err() == nil {
			s.log.Error("the models are not listed", "request_id", httpserver.RequestID(r.Context()).String(), "error", err.Error())
		}
		return nil, refused(errUnavailable)
	}
	return usable(listed, access), nil
}

func usable(listed []catalog.ListedModel, access apikeys.Access) []model {
	models := []model{} // null is not a list
	for _, m := range listed {
		if access.MayUse(m.Slug) {
			models = append(models, model{ID: m.Slug, Object: "model", Created: m.CreatedAt.Unix(), OwnedBy: m.ProviderSlug})
		}
	}
	return models
}
