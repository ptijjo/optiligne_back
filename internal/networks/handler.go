package networks

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/response"
	"gorm.io/gorm"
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
	editorWrites   bool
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

	var db *gorm.DB
	if h.versionCatalog != nil {
		db = h.versionCatalog.db
	} else if repo, ok := h.repo.(*Repository); ok && repo != nil {
		db = repo.db
	}
	g.GET("", h.scopedList(db))
	draftRoutes := g.Group("", networkaccess.Require(db))
	draftRoutes.GET("/:networkId/versions", h.versions)

	if h.versionCatalog != nil {

		editorHandler := *h
		editorHandler.editorWrites = true
		registerAssignmentRoutes(draftRoutes, &authorizedAssignmentStore{
			Repository: assignments.NewRepository(db), db: db,
		})

		// All production publication routes share the same fail-closed gate.
		publicationRoutes := g.Group("", requirePublicationPermission(db))
		readStore := publications.NewRepository(db)
		writeStore := &authorizedPublicationStore{Repository: readStore, db: db}
		registerPublicationReadRoutes(publicationRoutes, readStore)
		registerPublicationSourceRoutes(publicationRoutes, writeStore)
		registerPublicationBuildRoutes(publicationRoutes, writeStore)
		registerPublicationLifecycleRoutes(publicationRoutes, writeStore)
		registerPublicationGrantRoutes(g, db)
		registerEditorGrantRoutes(g, db)

		draftRoutes.GET(
			"/:networkId/versions/:versionId/routes",
			editorHandler.listVersionRoutes,
		)

		draftRoutes.GET(
			"/:networkId/versions/:versionId/trips",
			editorHandler.listVersionTrips,
		)

		draftRoutes.GET(
			"/:networkId/versions/:versionId/circuit",
			editorHandler.loadVersionCircuit,
		)

		draftRoutes.PATCH(
			"/:networkId/versions/:versionId/circuit/stops/position",
			editorHandler.saveCircuitStopPosition,
		)

		draftRoutes.POST(
			"/:networkId/versions/:versionId/reconciliations",
			editorHandler.createReconciliationRun,
		)

		draftRoutes.GET(
			"/:networkId/versions/:versionId/reconciliations",
			editorHandler.listReconciliationRuns,
		)

		draftRoutes.GET(
			"/:networkId/reconciliations/:runId",
			editorHandler.getReconciliationRun,
		)

		draftRoutes.POST(
			"/:networkId/reconciliations/:runId/items/:itemId/decisions",
			editorHandler.recordReconciliationDecision,
		)

		draftRoutes.POST(
			"/:networkId/reconciliations/:runId/apply",
			editorHandler.applyReconciliationRun,
		)
	}
}

// A scoped catalog is queried in SQL, before any network data is returned.
// Account validation and the list share one consistent read snapshot.
func (h *Handler) scopedList(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		actor, ok := networkaccess.Actor(c)
		if !ok {
			return
		}
		if db == nil {
			networkaccess.WriteError(c, networkaccess.ErrUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		defer cancel()
		var out []NetworkSummary
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := networkaccess.CheckAccount(ctx, tx, actor); err != nil {
				return err
			}
			var err error
			out, err = NewRepository(tx).listForActor(ctx, actor)
			return err
		}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			networkaccess.WriteError(c, err)
			return
		}
		response.OK(c, out)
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
