package networks

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

type publicationBuildStore interface {
	BuildPublication(context.Context, publications.BuildInput, publications.DistancePolicy) (*models.NetworkPublicationBuild, error)
}

type publicationBuildHandler struct {
	store publicationBuildStore
}

type publicationBuildRequest struct {
	ExpectedFingerprint string `json:"expectedFingerprint"`
}

// Only immutable receipt fields. A reused build may already have been
// published; it is not safe to infer its current active flag from this receipt.
type publicationBuildReceipt struct {
	EffectiveVersionID string    `json:"effectiveVersionId"`
	NetworkID          string    `json:"networkId"`
	SourceVersionID    string    `json:"sourceVersionId"`
	Fingerprint        string    `json:"fingerprint"`
	RequestedBy        string    `json:"requestedBy"`
	CreatedAt          time.Time `json:"createdAt"`
}

func validPublicationFingerprint(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func registerPublicationBuildRoutes(g *gin.RouterGroup, store publicationBuildStore) {
	h := &publicationBuildHandler{store: store}
	g.POST("/:networkId/publications/sources/:versionId/build", h.build)
}

func (h *publicationBuildHandler) build(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	actor, ok := reconciliationActor(c)
	if !ok || !publicationNoQuery(c) {
		return
	}
	var req publicationBuildRequest
	if !decodePublicationJSON(c, &req) {
		return
	}
	if !validPublicationFingerprint(req.ExpectedFingerprint) {
		writePublicationBuildError(c, publications.ErrInvalidBuild)
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.store.BuildPublication(ctx, publications.BuildInput{
		NetworkID:           c.Param("networkId"),
		SourceVersionID:     c.Param("versionId"),
		ExpectedFingerprint: req.ExpectedFingerprint,
		RequestedBy:         actor,
	}, publications.DefaultDistancePolicy())
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = ctx.Err()
		}
		writePublicationBuildError(c, err)
		return
	}

	// 200 both for creation and idempotent reuse. Never return the raw
	// manifest or claim that a reused build has just been created.
	response.OK(c, publicationBuildReceipt{
		EffectiveVersionID: out.EffectiveVersionID, NetworkID: out.NetworkID,
		SourceVersionID: out.SourceVersionID, Fingerprint: out.Fingerprint,
		RequestedBy: out.RequestedBy, CreatedAt: out.CreatedAt,
	})
}

func writePublicationBuildError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, publications.ErrInvalidBuild):
		response.Error(c, http.StatusBadRequest, "invalid_publication_build", "Préparation de publication invalide.")
	case errors.Is(err, publications.ErrPreparationBlocked):
		response.Error(c, http.StatusConflict, "preparation_blocked", "La préparation est bloquée. Relancez le contrôle opérationnel.")
	case errors.Is(err, publications.ErrPreparationStale):
		response.Error(c, http.StatusConflict, "preparation_stale", "Les données ont changé. Relancez le contrôle opérationnel.")
	case errors.Is(err, publications.ErrSourceNotSealed):
		response.Error(c, http.StatusConflict, "source_not_sealed", "La source n'est pas scellée.")
	case errors.Is(err, publications.ErrEffectiveValidationFailed):
		response.Error(c, http.StatusConflict, "effective_validation_failed", "La version effective n'a pas passé les contrôles.")
	default:
		writePublicationSourceError(c, err)
	}
}
