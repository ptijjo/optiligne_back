package networks

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

const publicationInspectionTimeout = 30 * time.Second

type publicationSourceStore interface {
	GetSource(context.Context, string, string) (*publications.SourceView, error)
	ReviewSource(context.Context, publications.SourceReviewInput) (*publications.SourceView, error)
	Preflight(context.Context, string, string) (*publications.PreflightReport, error)
}

type publicationSourceHandler struct {
	store publicationSourceStore
}

type sourceReviewRequest struct {
	ExpectedChecksum string                        `json:"expectedChecksum"`
	Status           models.FeedSourceReviewStatus `json:"status"`
	Reason           string                        `json:"reason"`
}

func (in sourceReviewRequest) valid() bool {
	return in.ExpectedChecksum != "" && strings.TrimSpace(in.ExpectedChecksum) == in.ExpectedChecksum &&
		utf8.RuneCountInString(in.ExpectedChecksum) <= 128 && !strings.ContainsRune(in.ExpectedChecksum, 0) &&
		(in.Status == models.FeedSourceApproved || in.Status == models.FeedSourceTest) &&
		strings.TrimSpace(in.Reason) != "" && utf8.RuneCountInString(strings.TrimSpace(in.Reason)) <= 500 &&
		!strings.ContainsRune(in.Reason, 0)
}

// Exclude internal correction revisions and the preparation manifest.
// The fingerprint is the only token clients need for a subsequent build.
type publicationCorrectionSummary struct {
	Total          int64 `json:"total"`
	Ready          int64 `json:"ready"`
	IgnoredMissing int64 `json:"ignoredMissing"`
	Pending        int64 `json:"pending"`
	Invalid        int64 `json:"invalid"`
	Unsupported    int64 `json:"unsupported"`
}

type publicationPreflightResponse struct {
	Source                  publications.SourceView       `json:"source"`
	Stats                   publications.PreflightStats   `json:"stats"`
	Blockers                []publications.PreflightIssue `json:"blockers"`
	OperationalChecksPassed bool                          `json:"operationalChecksPassed"`
	Corrections             publicationCorrectionSummary  `json:"corrections"`
	CorrectionChecksPassed  bool                          `json:"correctionChecksPassed"`
	Schedule                publications.ScheduleStats    `json:"schedule"`
	ScheduleChecksPassed    bool                          `json:"scheduleChecksPassed"`
	DistancePolicy          publications.DistancePolicy   `json:"distancePolicy"`
	Distance                publications.DistanceStats    `json:"distance"`
	DistanceEvaluated       bool                          `json:"distanceEvaluated"`
	DistanceChecksPassed    bool                          `json:"distanceChecksPassed"`
	Warnings                []publications.PreflightIssue `json:"warnings"`
	ReadyForPreparation     bool                          `json:"readyForPreparation"`
	PreparationFingerprint  string                        `json:"preparationFingerprint,omitempty"`
}

func toPublicationPreflightResponse(report *publications.PreflightReport) publicationPreflightResponse {
	c := report.Corrections
	out := publicationPreflightResponse{
		Source: report.Source, Stats: report.Stats,
		Blockers:                append(make([]publications.PreflightIssue, 0), report.Blockers...),
		OperationalChecksPassed: report.OperationalChecksPassed,
		Corrections: publicationCorrectionSummary{
			Total: c.Total, Ready: c.Ready, IgnoredMissing: c.IgnoredMissing,
			Pending: c.Pending, Invalid: c.Invalid, Unsupported: c.Unsupported,
		},
		CorrectionChecksPassed: report.CorrectionChecksPassed,
		Schedule:               report.Schedule, ScheduleChecksPassed: report.ScheduleChecksPassed,
		DistancePolicy: report.DistancePolicy, Distance: report.Distance,
		DistanceEvaluated: report.DistanceEvaluated, DistanceChecksPassed: report.DistanceChecksPassed,
		Warnings:            append(make([]publications.PreflightIssue, 0), report.Warnings...),
		ReadyForPreparation: report.ReadyForPreparation,
	}
	if report.ReadyForPreparation {
		out.PreparationFingerprint = report.PreparationFingerprint
	}
	return out
}

func registerPublicationSourceRoutes(g *gin.RouterGroup, store publicationSourceStore) {
	h := &publicationSourceHandler{store: store}
	const path = "/:networkId/publications/sources/:versionId"
	g.GET(path, h.source)
	g.POST(path+"/review", h.review)
	g.GET(path+"/preflight", h.preflight)
}

func (h *publicationSourceHandler) source(c *gin.Context) {
	if !publicationReadAuthenticated(c) || !publicationNoQuery(c) {
		return
	}
	out, err := h.store.GetSource(c.Request.Context(), c.Param("networkId"), c.Param("versionId"))
	if err != nil {
		writePublicationSourceError(c, err)
		return
	}
	response.OK(c, out)
}

func (h *publicationSourceHandler) review(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	actor, ok := reconciliationActor(c)
	if !ok || !publicationNoQuery(c) {
		return
	}
	var req sourceReviewRequest
	if !decodePublicationJSON(c, &req) {
		return
	}
	if !req.valid() {
		writePublicationSourceError(c, publications.ErrInvalidSourceReview)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.store.ReviewSource(ctx, publications.SourceReviewInput{
		NetworkID: c.Param("networkId"), VersionID: c.Param("versionId"),
		ExpectedChecksum: req.ExpectedChecksum, Status: req.Status,
		ReviewedBy: actor, Reason: strings.TrimSpace(req.Reason),
	})
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = ctx.Err()
		}
		writePublicationSourceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": out})
}

func (h *publicationSourceHandler) preflight(c *gin.Context) {
	if !publicationReadAuthenticated(c) || !publicationNoQuery(c) {
		return
	}
	if c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) != 0 {
		response.Error(c, http.StatusBadRequest, "invalid_request", "Le preflight n'accepte pas de corps.")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	// Preflight uses DefaultDistancePolicy internally. No request option
	// can change the server's warning or blocking threshold.
	out, err := h.store.Preflight(ctx, c.Param("networkId"), c.Param("versionId"))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = ctx.Err()
		}
		writePublicationSourceError(c, err)
		return
	}
	response.OK(c, toPublicationPreflightResponse(out))
}

func writePublicationSourceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errPublicationForbidden):
		writePublicationForbidden(c)
	case errors.Is(err, publications.ErrInvalidSourceReview):
		response.Error(c, http.StatusBadRequest, "invalid_source_review", "Vérification de source invalide.")
	case errors.Is(err, publications.ErrInvalidPreflight):
		response.Error(c, http.StatusBadRequest, "invalid_preflight", "Contrôle de publication invalide.")
	case errors.Is(err, publications.ErrNetworkNotFound):
		response.Error(c, http.StatusNotFound, "network_not_found", "Réseau introuvable.")
	case errors.Is(err, publications.ErrSourceNotFound):
		response.Error(c, http.StatusNotFound, "source_not_found", "Source introuvable.")
	case errors.Is(err, publications.ErrNotOfficialSource):
		response.Error(c, http.StatusConflict, "not_official_source", "Cette version n'est pas une source officielle.")
	case errors.Is(err, publications.ErrActiveSource):
		response.Error(c, http.StatusConflict, "active_source", "Cette source est active.")
	case errors.Is(err, publications.ErrChecksumConflict):
		response.Error(c, http.StatusConflict, "checksum_conflict", "La source a changé. Veuillez actualiser.")
	case errors.Is(err, publications.ErrSourceAlreadyReviewed):
		response.Error(c, http.StatusConflict, "source_already_reviewed", "La source a déjà été vérifiée.")
	case errors.Is(err, context.DeadlineExceeded):
		response.Error(c, http.StatusGatewayTimeout, "publication_timeout", "Le délai de contrôle est dépassé.")
	default:
		log.Printf("publication source error: %v", err)
		response.Error(c, http.StatusInternalServerError, "internal", "Erreur interne.")
	}
}
