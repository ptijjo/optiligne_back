package networkaccess

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/pkg/response"
	"gorm.io/gorm"
)

const permissionKey = "optiligne.networkaccess.permissions"

func Actor(c *gin.Context) (string, bool) {
	raw, ok := c.Get("auth")
	claims, valid := raw.(auth.Claims)
	if !ok || !valid || claims.Sub == "" {
		response.Error(c, http.StatusUnauthorized, "unauthorized", "Authentification requise.")
		c.Abort()
		return "", false
	}
	return claims.Sub, true
}

func WriteForbidden(c *gin.Context) {
	response.Error(c, http.StatusForbidden, "network_forbidden", "Vous n'êtes pas autorisé à effectuer cette opération sur ce réseau.")
}

func WriteError(c *gin.Context, err error) {
	if errors.Is(err, ErrForbidden) {
		WriteForbidden(c)
	} else {
		log.Printf("network authorization error: %v", err)
		response.Error(c, http.StatusInternalServerError, "internal", "Erreur interne.")
	}
}

// Require is installed only on administrative network draft/import routes.
// All methods other than GET/HEAD require editor rights. The early check
// precedes resource lookup, JSON decoding and multipart archive storage.
func Require(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		actor, ok := Actor(c)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		permissions, err := Effective(ctx, db, actor, c.Param("networkId"))
		cancel()
		if err != nil {
			WriteError(c, err)
			c.Abort()
			return
		}
		read := c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead
		if (read && !permissions.CanRead()) || (!read && !permissions.CanEdit()) {
			WriteForbidden(c)
			c.Abort()
			return
		}
		c.Set(permissionKey, permissions)
		c.Next()
	}
}

func RequestPermissions(c *gin.Context) (Permissions, bool) {
	raw, _ := c.Get(permissionKey)
	p, ok := raw.(Permissions)
	return p, ok
}
