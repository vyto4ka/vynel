package webapi

import (
	"net/http"

	"github.com/vyto4ka/vynel/internal/i18n"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func (s *Server) nodesVycheck(r *http.Request) (any, error) {
	return s.svc.VycheckState(r.Context())
}

func (s *Server) startNodesVycheck(r *http.Request) (any, error) {
	if err := store.CheckWrites(r.Context(), s.svc.Store().DB); err != nil {
		return nil, err
	}
	var in service.VycheckStartInput
	if r.Body != nil && r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			return nil, badRequest(err.Error())
		}
	}
	if in.Lang == "" {
		in.Lang = i18n.FromRequest(r)
	}
	return s.svc.StartVycheck(r.Context(), actor(r), in)
}

func (s *Server) cancelNodesVycheck(r *http.Request) (any, error) {
	return s.svc.CancelVycheck(r.Context(), actor(r))
}
