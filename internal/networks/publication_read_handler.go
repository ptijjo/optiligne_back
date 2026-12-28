package networks

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

type publicationReadStore interface {
	GetPublicationState(context.Context, string) (*publications.PublicationState, error)
	ListPublicationHistory(context.Context, string, int) (*publications.PublicationPage[publications.PublicationEventView], error)
	ListPublicationBuilds(context.Context, string, int) (*publications.PublicationPage[publications.PublicationBuildView], error)
	ListPublicationSources(context.Context, string, int) (*publications.PublicationPage[publications.PublicationSourceView], error)
}

type publicationReadHandler struct {
	store publicationReadStore
}

func registerPublicationReadRoutes(g *gin.RouterGroup, store publicationReadStore) {
	h := &publicationReadHandler{store: store}
	g.GET("/:networkId/publications", h.state)
	g.GET("/:networkId/publications/history", h.history)
	g.GET("/:networkId/publications/builds", h.builds)
	g.GET("/:networkId/publications/sources", h.sources)
}

func publicationReadAuthenticated(c *gin.Context) bool {
	c.Header("Cache-Control", "no-store")
	raw, ok := c.Get("auth")
	claims, valid := raw.(auth.Claims)
	if !ok || !valid || claims.Sub == "" {
		response.Error(c, http.StatusUnauthorized, "unauthorized", "Authentification requise.")
		return false
	}
	return true
}

func publicationReadOffset(c *gin.Context) (int, bool) {
	if !publicationReadAuthenticated(c) {
		return 0, false
	}
	values, present := c.GetQueryArray("offset")
	if !present {
		return 0, true
	}
	if len(values) != 1 {
		writePublicationReadError(c, publications.ErrInvalidPublicationRead)
		return 0, false
	}
	offset, err := strconv.Atoi(values[0])
	if err != nil || offset < 0 || offset > publications.MaxPublicationOffset {
		writePublicationReadError(c, publications.ErrInvalidPublicationRead)
		return 0, false
	}
	return offset, true
}

func (h *publicationReadHandler) state(c *gin.Context) {
	if !publicationReadAuthenticated(c) {
		return
	}
	out, err := h.store.GetPublicationState(c.Request.Context(), c.Param("networkId"))
	if err != nil {
		writePublicationReadError(c, err)
		return
	}
	response.OK(c, out)
}

func (h *publicationReadHandler) history(c *gin.Context) {
	offset, ok := publicationReadOffset(c)
	if !ok {
		return
	}
	out, err := h.store.ListPublicationHistory(c.Request.Context(), c.Param("networkId"), offset)
	if err != nil {
		writePublicationReadError(c, err)
		return
	}
	response.OK(c, out)
}

func (h *publicationReadHandler) builds(c *gin.Context) {
	offset, ok := publicationReadOffset(c)
	if !ok {
		return
	}
	out, err := h.store.ListPublicationBuilds(c.Request.Context(), c.Param("networkId"), offset)
	if err != nil {
		writePublicationReadError(c, err)
		return
	}
	response.OK(c, out)
}

func (h *publicationReadHandler) sources(c *gin.Context) {
	offset, ok := publicationReadOffset(c)
	if !ok {
		return
	}
	out, err := h.store.ListPublicationSources(c.Request.Context(), c.Param("networkId"), offset)
	if err != nil {
		writePublicationReadError(c, err)
		return
	}
	response.OK(c, out)
}

func writePublicationReadError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, publications.ErrInvalidPublicationRead):
		response.Error(c, http.StatusBadRequest, "invalid_publication_read", "Consultation de publication invalide.")
	case errors.Is(err, publications.ErrNetworkNotFound):
		response.Error(c, http.StatusNotFound, "network_not_found", "Réseau introuvable.")
	default:
		log.Printf("publication read error: %v", err)
		response.Error(c, http.StatusInternalServerError, "internal", "Erreur interne.")
	}
}
