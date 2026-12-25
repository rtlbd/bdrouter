package inference

import (
	"net/http"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/unbuilt"
)

func (s *Service) listModels(w http.ResponseWriter, r *http.Request) { s.models(w, r) }

func (s *Service) getModel(w http.ResponseWriter, r *http.Request) { s.models(w, r) }

func (s *Service) models(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticate(r, apikeys.ScopeModelsRead); err != nil {
		s.refuse(w, r, err)
		return
	}
	if _, err := s.listing.Models(r.Context()); err != nil {
		writeError(w, r, httpserver.APIError{Status: unbuilt.Err.Status, Code: unbuilt.Err.Code, Message: unbuilt.Err.Title})
	}
}
