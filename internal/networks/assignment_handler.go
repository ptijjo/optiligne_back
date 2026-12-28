package networks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

const maxAssignmentBodyBytes = 8 * 1024

type assignmentStore interface {
	ListForVersion(
		ctx context.Context,
		networkID string,
		versionID string,
		offset int,
	) (*assignments.AssignmentPage, error)

	Create(
		ctx context.Context,
		in assignments.CreateInput,
	) (*models.NetworkRouteAssignment, error)

	Revoke(
		ctx context.Context,
		networkID, assignmentID, actor, reason string,
		expectedRevision int64,
	) (*models.NetworkRouteAssignment, error)

	Restore(
		ctx context.Context,
		networkID, versionID, assignmentID, actor, reason string,
		expectedRevision int64,
	) (*models.NetworkRouteAssignment, error)

	ListHistory(
		ctx context.Context,
		networkID string,
		assignmentID string,
		offset int,
	) (*assignments.AssignmentHistoryPage, error)

	ListOptions(
		ctx context.Context,
		networkID string,
		offset int,
	) (*assignments.AssignmentOptionsPage, error)
}

type assignmentHandler struct {
	store assignmentStore
}

type assignmentResponse struct {
	ID           string     `json:"id"`
	NetworkID    string     `json:"networkId"`
	RouteID      string     `json:"routeId"`
	OperatorID   string     `json:"operatorId"`
	DepotID      string     `json:"depotId"`
	CreatedBy    string     `json:"createdBy"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
	Revision     int64      `json:"revision"`
	RevokedAt    *time.Time `json:"revokedAt"`
	RevokedBy    *string    `json:"revokedBy"`
	RoutePresent bool       `json:"routePresent"`
}

type assignmentListItemResponse struct {
	assignmentResponse

	RouteShortName string `json:"routeShortName"`
	RouteLongName  string `json:"routeLongName"`
	OperatorCode   string `json:"operatorCode"`
	OperatorName   string `json:"operatorName"`
	DepotCode      string `json:"depotCode"`
	DepotName      string `json:"depotName"`
}

type assignmentPageResponse struct {
	Items   []assignmentListItemResponse `json:"items"`
	Offset  int                          `json:"offset"`
	HasMore bool                         `json:"hasMore"`
}

type createAssignmentRequest struct {
	RouteID    string `json:"routeId"`
	OperatorID string `json:"operatorId"`
	DepotID    string `json:"depotId"`
}

func registerAssignmentRoutes(
	g *gin.RouterGroup,
	store assignmentStore,
) {
	h := &assignmentHandler{store: store}

	g.GET(
		"/:networkId/versions/:versionId/assignments",
		h.list,
	)

	g.POST(
		"/:networkId/versions/:versionId/assignments",
		h.create,
	)

	g.POST(
		"/:networkId/assignments/:assignmentId/revoke",
		h.revoke,
	)

	g.POST(
		"/:networkId/versions/:versionId/assignments/:assignmentId/restore",
		h.restore,
	)

	g.GET(
		"/:networkId/assignments/:assignmentId/history",
		h.history,
	)

	g.GET(
		"/:networkId/assignment-options",
		h.options,
	)
}

func toAssignmentResponse(
	in models.NetworkRouteAssignment,
	routePresent bool,
) assignmentResponse {
	return assignmentResponse{
		ID:           in.ID,
		NetworkID:    in.NetworkID,
		RouteID:      in.RouteID,
		OperatorID:   in.OperatorID,
		DepotID:      in.DepotID,
		CreatedBy:    in.CreatedBy,
		CreatedAt:    in.CreatedAt,
		UpdatedAt:    in.UpdatedAt,
		Revision:     in.Revision,
		RevokedAt:    in.RevokedAt,
		RevokedBy:    in.RevokedBy,
		RoutePresent: routePresent,
	}
}

func toAssignmentListItemResponse(
	in assignments.AssignmentView,
) assignmentListItemResponse {
	return assignmentListItemResponse{
		assignmentResponse: toAssignmentResponse(
			in.NetworkRouteAssignment,
			in.RoutePresent,
		),
		RouteShortName: in.RouteShortName,
		RouteLongName:  in.RouteLongName,
		OperatorCode:   in.OperatorCode,
		OperatorName:   in.OperatorName,
		DepotCode:      in.DepotCode,
		DepotName:      in.DepotName,
	}
}

func (h *assignmentHandler) list(c *gin.Context) {
	offset, err := strconv.Atoi(
		c.DefaultQuery("offset", "0"),
	)

	if err != nil || offset < 0 || offset > 10000 {
		writeAssignmentError(
			c,
			assignments.ErrInvalidAssignment,
		)
		return
	}

	page, err := h.store.ListForVersion(
		c.Request.Context(),
		c.Param("networkId"),
		c.Param("versionId"),
		offset,
	)
	if err != nil {
		writeAssignmentError(c, err)
		return
	}

	items := make(
		[]assignmentListItemResponse,
		0,
		len(page.Items),
	)

	for _, item := range page.Items {
		items = append(
			items,
			toAssignmentListItemResponse(item),
		)
	}

	response.OK(c, assignmentPageResponse{
		Items:   items,
		Offset:  page.Offset,
		HasMore: page.HasMore,
	})
}

func (h *assignmentHandler) create(c *gin.Context) {
	rawClaims, ok := c.Get("auth")

	claims, valid := rawClaims.(auth.Claims)

	if !ok || !valid || claims.Sub == "" {
		response.Error(
			c,
			http.StatusUnauthorized,
			"unauthorized",
			"Authentification requise.",
		)
		return
	}

	var req createAssignmentRequest

	if !decodeAssignmentJSON(c, &req) {
		return
	}

	out, err := h.store.Create(
		c.Request.Context(),
		assignments.CreateInput{
			NetworkID:  c.Param("networkId"),
			VersionID:  c.Param("versionId"),
			RouteID:    req.RouteID,
			OperatorID: req.OperatorID,
			DepotID:    req.DepotID,
			CreatedBy:  claims.Sub,
		},
	)

	if err != nil {
		writeAssignmentError(c, err)
		return
	}

	c.JSON(
		http.StatusCreated,
		gin.H{
			"data": toAssignmentResponse(*out, true),
		},
	)
}

func decodeAssignmentJSON(
	c *gin.Context,
	dst any,
) bool {
	c.Request.Body = http.MaxBytesReader(
		c.Writer,
		c.Request.Body,
		maxAssignmentBodyBytes,
	)

	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()

	err := decoder.Decode(dst)

	if err == nil {
		var extra any

		err = decoder.Decode(&extra)

		if errors.Is(err, io.EOF) {
			return true
		}
	}

	var maxErr *http.MaxBytesError

	if errors.As(err, &maxErr) {
		response.Error(
			c,
			http.StatusRequestEntityTooLarge,
			"body_too_large",
			"Le contenu de la requête est trop volumineux.",
		)
		return false
	}

	writeAssignmentError(
		c,
		assignments.ErrInvalidAssignment,
	)

	return false
}

func writeAssignmentError(
	c *gin.Context,
	err error,
) {
	switch {
	case errors.Is(err, networkaccess.ErrForbidden):
		networkaccess.WriteForbidden(c)
		return

	case errors.Is(err, assignments.ErrInvalidAssignment):
		response.Error(
			c, http.StatusBadRequest,
			"invalid_assignment",
			"Affectation invalide.",
		)

	case errors.Is(err, assignments.ErrInvalidDepot):
		response.Error(
			c, http.StatusBadRequest,
			"invalid_depot",
			"Le dépôt n'appartient pas au transporteur.",
		)

	case errors.Is(err, assignments.ErrNetworkNotFound):
		response.Error(
			c, http.StatusNotFound,
			"network_not_found",
			"Réseau introuvable.",
		)

	case errors.Is(err, assignments.ErrVersionNotFound):
		response.Error(
			c, http.StatusNotFound,
			"version_not_found",
			"Version introuvable.",
		)

	case errors.Is(err, assignments.ErrRouteNotFound):
		response.Error(
			c, http.StatusNotFound,
			"route_not_found",
			"Ligne introuvable dans cette version.",
		)

	case errors.Is(err, assignments.ErrAlreadyAssigned):
		response.Error(
			c, http.StatusConflict,
			"already_assigned",
			"Cette affectation existe déjà.",
		)

	case errors.Is(err, models.ErrFeedVersionReadOnly):
		response.Error(
			c, http.StatusConflict,
			"version_read_only",
			"Cette version GTFS est en lecture seule.",
		)

	case errors.Is(err, assignments.ErrActiveVersion):
		response.Error(
			c, http.StatusConflict,
			"active_version",
			"Cette version active ne peut pas être utilisée.",
		)

	case errors.Is(err, assignments.ErrAssignmentNotFound):
		response.Error(
			c, http.StatusNotFound,
			"assignment_not_found",
			"Affectation introuvable.",
		)

	case errors.Is(err, assignments.ErrRevisionConflict):
		response.Error(
			c, http.StatusConflict,
			"revision_conflict",
			"L'affectation a été modifiée. Veuillez actualiser.",
		)

	case errors.Is(err, assignments.ErrAssignmentState):
		response.Error(
			c, http.StatusConflict,
			"assignment_state_conflict",
			"L'état actuel de l'affectation ne permet pas cette opération.",
		)

	default:
		log.Printf("assignment error: %v", err)

		response.Error(
			c, http.StatusInternalServerError,
			"internal",
			"Erreur interne.",
		)
	}
}
