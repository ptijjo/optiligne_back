package networks

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"github.com/ptijjo/optiligne_back/pkg/response"
	"gorm.io/gorm"
)

type circuitStopPositionRequest struct {
	RouteID          string   `json:"routeId" binding:"required"`
	TripID           string   `json:"tripId" binding:"required"`
	StopID           string   `json:"stopId" binding:"required"`
	Lat              *float64 `json:"lat" binding:"required"`
	Lng              *float64 `json:"lng" binding:"required"`
	ExpectedRevision *int64   `json:"expectedRevision" binding:"required"`
}

func (h *Handler) loadVersionCircuit(c *gin.Context) {
	out, err := h.versionCatalog.LoadCircuit(
		c.Request.Context(),
		c.Param("networkId"),
		c.Param("versionId"),
		c.Query("route_id"),
		c.Query("trip_id"),
	)

	if err != nil {
		writeVersionCatalogErr(c, err)
		return
	}

	// Publisher-only callers may inspect, but cannot edit a draft stop.
	if p, ok := networkaccess.RequestPermissions(c); ok && !p.CanEdit() {
		for i := range out.Stops {
			out.Stops[i].CanEdit = false
		}
	}
	response.OK(c, out)
}

func (h *Handler) saveCircuitStopPosition(c *gin.Context) {
	rawClaims, ok := c.Get("auth")
	if !ok {
		response.Error(
			c, http.StatusUnauthorized,
			"unauthorized", "Authentification requise.",
		)
		return
	}

	claims, ok := rawClaims.(auth.Claims)
	if !ok || claims.Sub == "" {
		response.Error(
			c, http.StatusUnauthorized,
			"unauthorized", "Authentification requise.",
		)
		return
	}

	var req circuitStopPositionRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		writeVersionCatalogErr(c, ErrInvalidCatalog)
		return
	}

	ctx := c.Request.Context()
	out, err := editorMutation(h, ctx, claims.Sub, c.Param("networkId"), func(tx *gorm.DB) (*models.ManualOverride, error) {
		return NewVersionCatalog(tx).SaveCircuitStopPosition(
			c.Request.Context(),
			c.Param("networkId"),
			c.Param("versionId"),
			req.RouteID,
			req.TripID,
			req.StopID,
			claims.Sub,
			*req.ExpectedRevision,
			overrides.Position{
				Lat: *req.Lat,
				Lon: *req.Lng,
			},
		)
	})

	if err != nil {
		writeVersionCatalogErr(c, err)
		return
	}

	response.OK(c, gin.H{
		"revision": out.Revision,
	})
}
