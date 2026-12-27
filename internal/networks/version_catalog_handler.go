package networks

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

func (h *Handler) WithVersionCatalog(
	catalog *VersionCatalog,
) *Handler {
	h.versionCatalog = catalog
	return h
}

func (h *Handler) listVersionRoutes(c *gin.Context) {
	offset, err := strconv.Atoi(
		c.DefaultQuery("offset", "0"),
	)

	if err != nil {
		writeVersionCatalogErr(c, ErrInvalidCatalog)
		return
	}

	out, err := h.versionCatalog.ListRoutes(
		c.Request.Context(),
		c.Param("networkId"),
		c.Param("versionId"),
		c.Query("q"),
		offset,
	)

	if err != nil {
		writeVersionCatalogErr(c, err)
		return
	}

	response.OK(c, out)
}

func (h *Handler) listVersionTrips(c *gin.Context) {
	offset, err := strconv.Atoi(
		c.DefaultQuery("offset", "0"),
	)

	if err != nil {
		writeVersionCatalogErr(c, ErrInvalidCatalog)
		return
	}

	out, err := h.versionCatalog.ListTrips(
		c.Request.Context(),
		c.Param("networkId"),
		c.Param("versionId"),
		c.Query("route_id"),
		offset,
	)

	if err != nil {
		writeVersionCatalogErr(c, err)
		return
	}

	response.OK(c, out)
}

func writeVersionCatalogErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrVersionNotFound):
		response.Error(
			c,
			http.StatusNotFound,
			"version_not_found",
			"Version GTFS introuvable.",
		)

	case errors.Is(err, ErrRouteNotFound):
		response.Error(
			c,
			http.StatusNotFound,
			"route_not_found",
			"Ligne introuvable dans cette version.",
		)

	case errors.Is(err, ErrInvalidCatalog):
		response.Error(
			c,
			http.StatusBadRequest,
			"invalid_catalog_request",
			"Paramètres invalides.",
		)

	default:
		log.Printf("version catalog error: %v", err)

		response.Error(
			c,
			http.StatusInternalServerError,
			"internal",
			"Erreur interne.",
		)
	}
}
