package networks

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

type publicationLifecycleStore interface {
	ActivatePublication(context.Context, publications.ActivationInput, publications.DistancePolicy) (*models.NetworkPublicationEvent, error)
	RollbackPublication(context.Context, publications.RollbackInput, publications.DistancePolicy) (*models.NetworkPublicationEvent, error)
	RestoreLegacyPublication(context.Context, publications.LegacyRecoveryInput, publications.DistancePolicy) (*models.NetworkPublicationEvent, error)
}

type publicationLifecycleHandler struct {
	store publicationLifecycleStore
}

type publicationLifecycleRequest struct {
	ExpectedFingerprint string `json:"expectedFingerprint"`
	ExpectedRevision    *int64 `json:"expectedRevision"`
	Reason              string `json:"reason"`
	Confirmed           bool   `json:"confirmed"`
}

type publicationActivateRequest struct {
	publicationLifecycleRequest
	ExpectedPreviousVersionID *string `json:"expectedPreviousVersionId"`
	RetireLegacyVersionID     *string `json:"retireLegacyVersionId"`
	ResumeLegacyVersionID     *string `json:"resumeLegacyVersionId"`
}

type publicationRollbackRequest struct {
	publicationLifecycleRequest
	ExpectedCurrentVersionID string `json:"expectedCurrentVersionId"`
}

type publicationRestoreLegacyRequest struct {
	publicationLifecycleRequest
	LegacyVersionID string `json:"legacyVersionId"`
}

func registerPublicationLifecycleRoutes(g *gin.RouterGroup, store publicationLifecycleStore) {
	h := &publicationLifecycleHandler{store: store}
	const path = "/:networkId/publications/builds/:effectiveVersionId"
	g.POST(path+"/activate", h.activate)
	g.POST(path+"/rollback", h.rollback)
	g.POST(path+"/restore-legacy", h.restoreLegacy)
}

func validLifecycleID(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && utf8.ValidString(value) &&
		!strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= 32
}

func (req publicationLifecycleRequest) valid() bool {
	reason := strings.TrimSpace(req.Reason)
	return req.Confirmed && req.ExpectedRevision != nil && *req.ExpectedRevision >= 0 &&
		*req.ExpectedRevision < 1<<63-1 && validPublicationFingerprint(req.ExpectedFingerprint) &&
		reason != "" && utf8.ValidString(reason) && !strings.ContainsRune(reason, 0) &&
		utf8.RuneCountInString(reason) <= 500
}

func lifecycleActor(c *gin.Context, invalid error) (string, bool) {
	c.Header("Cache-Control", "no-store")
	actor, ok := reconciliationActor(c)
	if !ok || !publicationNoQuery(c) {
		return "", false
	}
	if !validLifecycleID(actor) || !validLifecycleID(c.Param("networkId")) ||
		!validLifecycleID(c.Param("effectiveVersionId")) {
		writePublicationLifecycleError(c, invalid)
		return "", false
	}
	return actor, true
}

func validDistinctLifecycleID(value, target string) bool {
	return validLifecycleID(value) && value != target
}

func (h *publicationLifecycleHandler) activate(c *gin.Context) {
	actor, ok := lifecycleActor(c, publications.ErrInvalidActivation)
	if !ok {
		return
	}
	var req publicationActivateRequest
	if !decodePublicationJSON(c, &req) {
		return
	}
	target := c.Param("effectiveVersionId")
	if !req.valid() ||
		((*req.ExpectedRevision == 0) != (req.ExpectedPreviousVersionID == nil)) ||
		(req.ExpectedPreviousVersionID != nil && !validDistinctLifecycleID(*req.ExpectedPreviousVersionID, target)) ||
		(req.RetireLegacyVersionID != nil && (*req.ExpectedRevision != 0 || !validDistinctLifecycleID(*req.RetireLegacyVersionID, target))) ||
		(req.ResumeLegacyVersionID != nil && (*req.ExpectedRevision != 2 || req.RetireLegacyVersionID != nil ||
			!validDistinctLifecycleID(*req.ResumeLegacyVersionID, target) ||
			(req.ExpectedPreviousVersionID != nil && *req.ResumeLegacyVersionID == *req.ExpectedPreviousVersionID))) {
		writePublicationLifecycleError(c, publications.ErrInvalidActivation)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.store.ActivatePublication(ctx, publications.ActivationInput{
		NetworkID: c.Param("networkId"), EffectiveVersionID: target,
		ExpectedFingerprint: req.ExpectedFingerprint, ExpectedRevision: *req.ExpectedRevision,
		ExpectedPreviousVersionID: req.ExpectedPreviousVersionID,
		RetireLegacyVersionID:     req.RetireLegacyVersionID, ResumeLegacyVersionID: req.ResumeLegacyVersionID,
		RequestedBy: actor, Reason: strings.TrimSpace(req.Reason),
	}, publications.DefaultDistancePolicy())
	writePublicationLifecycleResult(c, ctx, out, err)
}

func (h *publicationLifecycleHandler) rollback(c *gin.Context) {
	actor, ok := lifecycleActor(c, publications.ErrInvalidRollback)
	if !ok {
		return
	}
	var req publicationRollbackRequest
	if !decodePublicationJSON(c, &req) {
		return
	}
	target := c.Param("effectiveVersionId")
	if !req.valid() || *req.ExpectedRevision == 0 || !validDistinctLifecycleID(req.ExpectedCurrentVersionID, target) {
		writePublicationLifecycleError(c, publications.ErrInvalidRollback)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.store.RollbackPublication(ctx, publications.RollbackInput{
		NetworkID: c.Param("networkId"), EffectiveVersionID: target,
		ExpectedFingerprint: req.ExpectedFingerprint, ExpectedRevision: *req.ExpectedRevision,
		ExpectedCurrentVersionID: req.ExpectedCurrentVersionID,
		RequestedBy:              actor, Reason: strings.TrimSpace(req.Reason),
	}, publications.DefaultDistancePolicy())
	writePublicationLifecycleResult(c, ctx, out, err)
}

func (h *publicationLifecycleHandler) restoreLegacy(c *gin.Context) {
	actor, ok := lifecycleActor(c, publications.ErrInvalidLegacyRecovery)
	if !ok {
		return
	}
	var req publicationRestoreLegacyRequest
	if !decodePublicationJSON(c, &req) {
		return
	}
	target := c.Param("effectiveVersionId")
	if !req.valid() || *req.ExpectedRevision != 1 || !validDistinctLifecycleID(req.LegacyVersionID, target) {
		writePublicationLifecycleError(c, publications.ErrInvalidLegacyRecovery)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.store.RestoreLegacyPublication(ctx, publications.LegacyRecoveryInput{
		NetworkID: c.Param("networkId"), EffectiveVersionID: target, LegacyVersionID: req.LegacyVersionID,
		ExpectedFingerprint: req.ExpectedFingerprint, ExpectedRevision: *req.ExpectedRevision,
		RequestedBy: actor, Reason: strings.TrimSpace(req.Reason),
	}, publications.DefaultDistancePolicy())
	writePublicationLifecycleResult(c, ctx, out, err)
}

func writePublicationLifecycleResult(c *gin.Context, ctx context.Context, out *models.NetworkPublicationEvent, err error) {
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = ctx.Err()
		}
		writePublicationLifecycleError(c, err)
		return
	}
	// The receipt is an audit event, not a projection of today's active feed.
	c.JSON(http.StatusCreated, gin.H{"data": publications.PublicationEventView(*out)})
}

func writePublicationLifecycleError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, publications.ErrInvalidActivation):
		response.Error(c, 400, "invalid_activation", "Activation invalide ou non confirmée.")
	case errors.Is(err, publications.ErrInvalidRollback):
		response.Error(c, 400, "invalid_rollback", "Retour de version invalide ou non confirmé.")
	case errors.Is(err, publications.ErrInvalidLegacyRecovery):
		response.Error(c, 400, "invalid_legacy_recovery", "Récupération historique invalide ou non confirmée.")
	case errors.Is(err, publications.ErrPublicationBuildNotFound):
		response.Error(c, 404, "publication_build_not_found", "Version effective introuvable.")
	case errors.Is(err, publications.ErrActivationConflict):
		response.Error(c, 409, "publication_revision_conflict", "La publication a changé. Actualisez son état avant toute nouvelle opération.")
	case errors.Is(err, publications.ErrActivationAlreadyPublished):
		response.Error(c, 409, "already_published", "Cette version a déjà été publiée.")
	case errors.Is(err, publications.ErrActivationRejected):
		response.Error(c, 409, "activation_rejected", "Les conditions de publication ne sont pas réunies.")
	case errors.Is(err, publications.ErrActivationIdentityConflict):
		response.Error(c, 409, "publication_identity_conflict", "La publication introduirait des identifiants opérationnels ambigus.")
	case errors.Is(err, publications.ErrActivationExpired):
		response.Error(c, 409, "publication_expired", "La version ne possède plus de service exploitable pour certaines lignes.")
	case errors.Is(err, publications.ErrLegacyRecoveryUnsafe):
		response.Error(c, 409, "legacy_recovery_unsafe", "La version historique ne peut pas être rétablie en sécurité.")
	case errors.Is(err, publications.ErrRollbackNotPreviouslyPublished):
		response.Error(c, 409, "rollback_not_previously_published", "Cette version n'a jamais été publiée.")
	case errors.Is(err, publications.ErrRollbackExpired):
		response.Error(c, 409, "rollback_expired", "La version précédente ne possède plus de service exploitable.")
	case errors.Is(err, context.DeadlineExceeded):
		response.Error(c, 504, "publication_timeout", "Délai dépassé. Actualisez l'état et l'historique avant de réessayer.")
	default:
		writePublicationBuildError(c, err)
	}
}
