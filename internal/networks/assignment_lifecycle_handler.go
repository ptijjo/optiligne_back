package networks

import (
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/response"
)

type changeAssignmentRequest struct {
	ExpectedRevision *int64 `json:"expectedRevision"`
	Reason           string `json:"reason"`
}

type assignmentLifecycleResponse struct {
	ID        string     `json:"id"`
	Revision  int64      `json:"revision"`
	RevokedAt *time.Time `json:"revokedAt"`
	RevokedBy *string    `json:"revokedBy"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

func (h *assignmentHandler) revoke(c *gin.Context) {
	h.changeState(c, false)
}

func (h *assignmentHandler) restore(c *gin.Context) {
	h.changeState(c, true)
}

func (h *assignmentHandler) changeState(
	c *gin.Context,
	restore bool,
) {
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

	var req changeAssignmentRequest

	if !decodeAssignmentJSON(c, &req) {
		return
	}

	req.Reason = strings.TrimSpace(req.Reason)

	if req.ExpectedRevision == nil ||
		*req.ExpectedRevision < 1 ||
		req.Reason == "" ||
		utf8.RuneCountInString(req.Reason) > 500 ||
		strings.IndexByte(req.Reason, 0) >= 0 {
		writeAssignmentError(
			c,
			assignments.ErrInvalidAssignment,
		)
		return
	}

	var (
		out *models.NetworkRouteAssignment
		err error
	)

	if restore {
		out, err = h.store.Restore(
			c.Request.Context(),
			c.Param("networkId"),
			c.Param("versionId"),
			c.Param("assignmentId"),
			claims.Sub,
			req.Reason,
			*req.ExpectedRevision,
		)
	} else {
		out, err = h.store.Revoke(
			c.Request.Context(),
			c.Param("networkId"),
			c.Param("assignmentId"),
			claims.Sub,
			req.Reason,
			*req.ExpectedRevision,
		)
	}

	if err != nil {
		writeAssignmentError(c, err)
		return
	}

	response.OK(c, assignmentLifecycleResponse{
		ID:        out.ID,
		Revision:  out.Revision,
		RevokedAt: out.RevokedAt,
		RevokedBy: out.RevokedBy,
		UpdatedAt: out.UpdatedAt,
	})
}
