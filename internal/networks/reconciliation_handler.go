package networks

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"github.com/ptijjo/optiligne_back/pkg/response"
	"gorm.io/gorm"
)

func (h *Handler) createReconciliationRun(c *gin.Context) {
	rawClaims, ok := c.Get("auth")
	if !ok {
		response.Error(
			c,
			http.StatusUnauthorized,
			"unauthorized",
			"Authentification requise.",
		)
		return
	}

	claims, ok := rawClaims.(auth.Claims)
	if !ok || claims.Sub == "" {
		response.Error(
			c,
			http.StatusUnauthorized,
			"unauthorized",
			"Authentification requise.",
		)
		return
	}

	ctx := c.Request.Context()
	run, err := editorMutation(h, ctx, claims.Sub, c.Param("networkId"), func(tx *gorm.DB) (*models.GTFSReconciliationRun, error) {
		return overrides.NewRepository(tx).CreateReconciliationRun(
			c.Request.Context(),
			c.Param("networkId"),
			c.Param("versionId"),
			claims.Sub,
		)
	})

	if err != nil {
		writeReconciliationErr(c, err)
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"data": gin.H{
			"id":              run.ID,
			"networkId":       run.NetworkID,
			"targetVersionId": run.TargetVersionID,
			"requestedBy":     run.RequestedBy,
			"createdAt":       run.CreatedAt,
		},
	})
}

func (h *Handler) listReconciliationRuns(c *gin.Context) {
	offset, err := strconv.Atoi(
		c.DefaultQuery("offset", "0"),
	)

	if err != nil {
		writeReconciliationErr(
			c,
			overrides.ErrInvalidReconciliation,
		)
		return
	}

	repo := overrides.NewRepository(h.versionCatalog.db)

	out, err := repo.ListReconciliationRuns(
		c.Request.Context(),
		c.Param("networkId"),
		c.Param("versionId"),
		offset,
	)
	if err != nil {
		writeReconciliationErr(c, err)
		return
	}

	response.OK(c, out)
}

func (h *Handler) getReconciliationRun(c *gin.Context) {
	offset, err := strconv.Atoi(
		c.DefaultQuery("offset", "0"),
	)

	if err != nil {
		writeReconciliationErr(
			c,
			overrides.ErrInvalidReconciliation,
		)
		return
	}

	repo := overrides.NewRepository(h.versionCatalog.db)

	out, err := repo.GetReconciliationRun(
		c.Request.Context(),
		c.Param("networkId"),
		c.Param("runId"),
		offset,
	)
	if err != nil {
		writeReconciliationErr(c, err)
		return
	}

	response.OK(c, out)
}

func writeReconciliationErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, networkaccess.ErrForbidden):
		networkaccess.WriteForbidden(c)
		return

	case errors.Is(err, overrides.ErrInvalidReconciliation):
		response.Error(
			c,
			http.StatusBadRequest,
			"invalid_reconciliation",
			"Paramètres de réconciliation invalides.",
		)

	case errors.Is(
		err,
		overrides.ErrReconciliationVersionNotFound,
	):
		response.Error(
			c,
			http.StatusNotFound,
			"version_not_found",
			"Version GTFS introuvable.",
		)

	case errors.Is(
		err,
		overrides.ErrReconciliationRunNotFound,
	):
		response.Error(
			c,
			http.StatusNotFound,
			"reconciliation_run_not_found",
			"Rapport de réconciliation introuvable.",
		)

	case errors.Is(err, models.ErrFeedVersionReadOnly):
		response.Error(
			c, http.StatusConflict,
			"version_read_only",
			"Cette version GTFS est en lecture seule.",
		)

	case errors.Is(
		err,
		overrides.ErrReconciliationTargetActive,
	):
		response.Error(
			c,
			http.StatusConflict,
			"reconciliation_target_active",
			"La version GTFS est active.",
		)

	case errors.Is(
		err,
		overrides.ErrReconciliationTooLarge,
	):
		response.Error(
			c,
			http.StatusUnprocessableEntity,
			"reconciliation_too_large",
			"Le nombre de corrections dépasse la limite autorisée.",
		)

	case errors.Is(err, overrides.ErrInvalidDecision):
		response.Error(
			c,
			http.StatusBadRequest,
			"invalid_reconciliation_decision",
			"Décision de réconciliation invalide.",
		)

	case errors.Is(err, overrides.ErrReconciliationItemNotFound):
		response.Error(
			c,
			http.StatusNotFound,
			"reconciliation_item_not_found",
			"Correction introuvable dans ce rapport.",
		)

	case errors.Is(err, overrides.ErrDecisionRevisionConflict):
		response.Error(
			c,
			http.StatusConflict,
			"decision_revision_conflict",
			"La décision a changé. Actualisez le rapport.",
		)

	case errors.Is(err, overrides.ErrReconciliationStale):
		response.Error(
			c,
			http.StatusConflict,
			"reconciliation_stale",
			"Le rapport est obsolète. Générez un nouveau rapport.",
		)

	case errors.Is(err, overrides.ErrReconciliationIncomplete):
		response.Error(
			c,
			http.StatusConflict,
			"reconciliation_incomplete",
			"Certaines décisions doivent encore être confirmées.",
		)

	case errors.Is(err, overrides.ErrReconciliationAlreadyApplied):
		response.Error(
			c,
			http.StatusConflict,
			"reconciliation_already_applied",
			"Ce rapport a déjà été appliqué.",
		)

	default:
		log.Printf("reconciliation error: %v", err)

		response.Error(
			c,
			http.StatusInternalServerError,
			"internal",
			"Erreur interne.",
		)
	}
}
