package networks

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/response"
	"gorm.io/gorm"
)

type editorGrantHandler struct {
	repo editorGrantRepository
}

func registerEditorGrantRoutes(g *gin.RouterGroup, db *gorm.DB) {
	h := &editorGrantHandler{repo: editorGrantRepository{db: db}}
	// Self-permissions are readable with a live account, even without any
	// grant. Grant management must not inherit the draft read/write gate.
	g.GET("/:networkId/permissions", h.permissions)
	admin := g.Group("/:networkId/editor-grants", h.requireSuperadmin)
	admin.GET("", h.list)
	admin.POST("", h.grant)
	admin.POST("/:adminUserId/revoke", h.revoke)
}

func editorGrantActor(c *gin.Context) (string, bool) {
	c.Header("Cache-Control", "no-store")
	actor, ok := networkaccess.Actor(c)
	if !ok {
		return "", false
	}
	if !validLifecycleID(actor) || !validLifecycleID(c.Param("networkId")) {
		networkaccess.WriteForbidden(c)
		return "", false
	}
	return actor, true
}

func (h *editorGrantHandler) requireSuperadmin(c *gin.Context) {
	actor, ok := editorGrantActor(c)
	if !ok {
		c.Abort()
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	p, err := h.repo.permissions(ctx, actor, c.Param("networkId"))
	cancel()
	if err != nil {
		writeEditorGrantError(c, err)
		c.Abort()
		return
	}
	if !p.CanManageEditorGrants {
		networkaccess.WriteForbidden(c)
		c.Abort()
		return
	}
	c.Next()
}

func (h *editorGrantHandler) permissions(c *gin.Context) {
	actor, ok := editorGrantActor(c)
	if !ok || !publicationNoQuery(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.repo.permissions(ctx, actor, c.Param("networkId"))
	if err != nil {
		writeEditorGrantError(c, err)
		return
	}
	response.OK(c, out)
}

func (h *editorGrantHandler) list(c *gin.Context) {
	actor, ok := editorGrantActor(c)
	if !ok {
		return
	}
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		response.Error(c, 400, "invalid_request", "Paramètres de requête invalides.")
		return
	}
	for key := range query {
		if key != "offset" {
			response.Error(c, 400, "invalid_request", "Paramètres de requête non autorisés.")
			return
		}
	}
	offset, ok := publicationReadOffset(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.repo.list(ctx, actor, c.Param("networkId"), offset)
	if err != nil {
		writeEditorGrantError(c, err)
		return
	}
	response.OK(c, out)
}

func (h *editorGrantHandler) grant(c *gin.Context) {
	actor, ok := editorGrantActor(c)
	if !ok || !publicationNoQuery(c) {
		return
	}
	// The existing strict grant DTO and decoder accept only account and reason.
	var req publicationGrantRequest
	if !decodePublicationJSON(c, &req) {
		return
	}
	h.change(c, actor, req.AdminUserID, req.Reason, true)
}

func (h *editorGrantHandler) revoke(c *gin.Context) {
	actor, ok := editorGrantActor(c)
	if !ok || !publicationNoQuery(c) {
		return
	}
	var req publicationRevokeGrantRequest
	if !decodePublicationJSON(c, &req) {
		return
	}
	h.change(c, actor, c.Param("adminUserId"), req.Reason, false)
}

func (h *editorGrantHandler) change(c *gin.Context, actor, target, reason string, grant bool) {
	if !validLifecycleID(target) || !validGrantReason(reason) {
		response.Error(c, 400, "invalid_editor_grant", "Habilitation ou motif invalide.")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
	defer cancel()
	out, err := h.repo.change(ctx, actor, c.Param("networkId"), target, strings.TrimSpace(reason), grant)
	if err != nil {
		writeEditorGrantError(c, err)
		return
	}
	status := http.StatusOK
	if grant {
		status = http.StatusCreated
	}
	response.Data(c, status, out)
}

func writeEditorGrantError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, networkaccess.ErrForbidden), errors.Is(err, errPublicationForbidden):
		networkaccess.WriteForbidden(c)
	case errors.Is(err, publications.ErrNetworkNotFound):
		response.Error(c, 404, "network_not_found", "Réseau introuvable.")
	case errors.Is(err, errEditorGrantAccountNotFound):
		response.Error(c, 404, "admin_account_not_found", "Compte administrateur introuvable.")
	case errors.Is(err, errEditorGrantConflict):
		response.Error(c, 409, "editor_grant_conflict", "L'état de cette habilitation ne permet pas cette opération.")
	case errors.Is(err, context.DeadlineExceeded):
		response.Error(c, 504, "editor_grant_timeout", "Délai dépassé. Actualisez les habilitations avant de réessayer.")
	default:
		log.Printf("editor grant management error: %v", err)
		response.Error(c, 500, "internal", "Erreur interne.")
	}
}
