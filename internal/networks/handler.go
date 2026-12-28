package networks

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

type Reader interface {
	List(ctx context.Context) ([]NetworkSummary, error)

	Versions(
		ctx context.Context,
		networkID string,
	) ([]VersionSummary, error)
}

type Handler struct {
	repo           Reader
	authSvc        *auth.Service
	versionCatalog *VersionCatalog
}

func NewHandler(
	repo Reader,
	authSvc *auth.Service,
) *Handler {
	return &Handler{
		repo:    repo,
		authSvc: authSvc,
	}
}

func (h *Handler) RegisterRoutes(r *gin.Engine) {
	g := r.Group("/admin/networks")
	g.Use(auth.Bearer(h.authSvc))

	g.GET("", h.list)
	g.GET("/:networkId/versions", h.versions)

	if h.versionCatalog != nil {

		registerAssignmentRoutes(
			g,
			assignments.NewRepository(h.versionCatalog.db),
		)

		// All production publication routes share the same fail-closed gate.
		db := h.versionCatalog.db
		publicationRoutes := g.Group("", requirePublicationPermission(db))
		readStore := publications.NewRepository(db)
		writeStore := &authorizedPublicationStore{Repository: readStore, db: db}
		registerPublicationReadRoutes(publicationRoutes, readStore)
		registerPublicationSourceRoutes(publicationRoutes, writeStore)
		registerPublicationBuildRoutes(publicationRoutes, writeStore)
		registerPublicationLifecycleRoutes(publicationRoutes, writeStore)
		registerPublicationGrantRoutes(g, db)

		g.GET(
			"/:networkId/versions/:versionId/routes",
			h.listVersionRoutes,
		)

		g.GET(
			"/:networkId/versions/:versionId/trips",
			h.listVersionTrips,
		)

		g.GET(
			"/:networkId/versions/:versionId/circuit",
			h.loadVersionCircuit,
		)

		g.PATCH(
			"/:networkId/versions/:versionId/circuit/stops/position",
			h.saveCircuitStopPosition,
		)

		g.POST(
			"/:networkId/versions/:versionId/reconciliations",
			h.createReconciliationRun,
		)

		g.GET(
			"/:networkId/versions/:versionId/reconciliations",
			h.listReconciliationRuns,
		)

		g.GET(
			"/:networkId/reconciliations/:runId",
			h.getReconciliationRun,
		)

		g.POST(
			"/:networkId/reconciliations/:runId/items/:itemId/decisions",
			h.recordReconciliationDecision,
		)

		g.POST(
			"/:networkId/reconciliations/:runId/apply",
			h.applyReconciliationRun,
		)
	}
}

func (h *Handler) list(c *gin.Context) {
	out, err := h.repo.List(c.Request.Context())
	if err != nil {
		writeNetworkErr(c, err)
		return
	}

	response.OK(c, out)
}

func (h *Handler) versions(c *gin.Context) {
	out, err := h.repo.Versions(
		c.Request.Context(),
		c.Param("networkId"),
	)

	if err != nil {
		writeNetworkErr(c, err)
		return
	}

	response.OK(c, out)
}

func writeNetworkErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNetworkNotFound):
		response.Error(
			c,
			http.StatusNotFound,
			"network_not_found",
			"Réseau introuvable.",
		)
	default:
		log.Printf("networks error: %v", err)

		response.Error(
			c,
			http.StatusInternalServerError,
			"internal",
			"Erreur interne.",
		)
	}
}
