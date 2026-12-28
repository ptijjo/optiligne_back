package networks

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/response"
	"gorm.io/gorm"
)

type publicationGrantHandler struct {
	repo publicationGrantRepository
}

type publicationGrantRequest struct {
	AdminUserID string `json:"adminUserId"`
	Reason      string `json:"reason"`
}

type publicationRevokeGrantRequest struct {
	Reason string `json:"reason"`
}

func registerPublicationGrantRoutes(g *gin.RouterGroup, db *gorm.DB) {
	h := &publicationGrantHandler{repo: publicationGrantRepository{db: db}}
	const path = "/:networkId/publications"
	// Own capabilities are intentionally accessible to authenticated accounts
	// with no publication grant. They disclose no other user's permissions.
	g.GET(path+"/permissions", h.permissions)
	admin := g.Group(path+"/grants", h.requireSuperadmin)
	admin.GET("", h.list)
	admin.POST("", h.grant)
	admin.POST("/:adminUserId/revoke", h.revoke)
}

func publicationGrantActor(c *gin.Context) (string, bool) {
	c.Header("Cache-Control", "no-store")
	actor, ok := reconciliationActor(c)
	if !ok {
		return "", false
	}
	if !validLifecycleID(actor) || !validLifecycleID(c.Param("networkId")) {
		writePublicationForbidden(c)
		return "", false
	}
	return actor, true
}

func (h *publicationGrantHandler) requireSuperadmin(c *gin.Context) {
	actor, ok := publicationGrantActor(c)
	if !ok {
		c.Abort()
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	permissions, err := h.repo.permissions(ctx, actor, c.Param("networkId"))
	cancel()
	if err != nil {
		writePublicationGrantError(c, err)
		c.Abort()
		return
	}
	if !permissions.CanManageGrants {
		writePublicationForbidden(c)
		c.Abort()
		return
	}
	c.Next()
}

func (h *publicationGrantHandler) permissions(c *gin.Context) {
	actor, ok := publicationGrantActor(c)
	if !ok || !publicationNoQuery(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.repo.permissions(ctx, actor, c.Param("networkId"))
	if err != nil {
		writePublicationGrantError(c, err)
		return
	}
	response.OK(c, out)
}

func (h *publicationGrantHandler) list(c *gin.Context) {
	actor, ok := publicationGrantActor(c)
	if !ok {
		return
	}
	offset, ok := publicationReadOffset(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.repo.list(ctx, actor, c.Param("networkId"), offset)
	if err != nil {
		writePublicationGrantError(c, err)
		return
	}
	response.OK(c, out)
}

func validGrantReason(value string) bool {
	reason := strings.TrimSpace(value)
	return reason != "" && utf8.ValidString(reason) &&
		!strings.ContainsRune(reason, 0) && utf8.RuneCountInString(reason) <= 500
}

func (h *publicationGrantHandler) grant(c *gin.Context) {
	actor, ok := publicationGrantActor(c)
	if !ok || !publicationNoQuery(c) {
		return
	}
	var req publicationGrantRequest
	if !decodePublicationJSON(c, &req) {
		return
	}
	h.change(c, actor, req.AdminUserID, req.Reason, true)
}

func (h *publicationGrantHandler) revoke(c *gin.Context) {
	actor, ok := publicationGrantActor(c)
	if !ok || !publicationNoQuery(c) {
		return
	}
	var req publicationRevokeGrantRequest
	if !decodePublicationJSON(c, &req) {
		return
	}
	h.change(c, actor, c.Param("adminUserId"), req.Reason, false)
}

func (h *publicationGrantHandler) change(c *gin.Context, actor, target, reason string, grant bool) {
	if !validLifecycleID(target) || !validGrantReason(reason) {
		response.Error(c, 400, "invalid_publication_grant", "Habilitation ou motif invalide.")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.repo.change(ctx, actor, c.Param("networkId"), target, strings.TrimSpace(reason), grant)
	if err != nil {
		writePublicationGrantError(c, err)
		return
	}
	status := http.StatusOK
	if grant {
		status = http.StatusCreated
	}
	response.Data(c, status, out)
}

func writePublicationGrantError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errPublicationForbidden):
		writePublicationForbidden(c)
	case errors.Is(err, publications.ErrNetworkNotFound):
		response.Error(c, 404, "network_not_found", "Réseau introuvable.")
	case errors.Is(err, errPublicationGrantAccountNotFound):
		response.Error(c, 404, "admin_account_not_found", "Compte administrateur introuvable.")
	case errors.Is(err, errPublicationGrantConflict):
		response.Error(c, 409, "publication_grant_conflict", "L'état de cette habilitation ne permet pas cette opération.")
	case errors.Is(err, context.DeadlineExceeded):
		response.Error(c, 504, "publication_timeout", "Délai dépassé. Actualisez les habilitations avant de réessayer.")
	default:
		log.Printf("publication grant management error: %v", err)
		response.Error(c, 500, "internal", "Erreur interne.")
	}
}
