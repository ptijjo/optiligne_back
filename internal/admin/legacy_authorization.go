package admin

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
)

// Private request-context key: only the verified HTTP authorization boundary
// can bind the actor for the transactional recheck.
type legacyActorKey struct{}

func (r *Repository) CheckLegacySuperadmin(ctx context.Context, actor string) error {
	if r == nil {
		return networkaccess.ErrUnavailable
	}
	return networkaccess.CheckSuperadmin(ctx, r.db, actor)
}

// requireLegacySuperadmin runs on every legacy admin route, before binding
// request data, loading legacy resources or invoking OSRM.
func (h *Handler) requireLegacySuperadmin(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	actor, ok := networkaccess.Actor(c)
	if !ok {
		return
	}
	if h.svc == nil || h.svc.store == nil {
		writeAdminErr(c, networkaccess.ErrUnavailable)
		c.Abort()
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	err := h.svc.store.CheckLegacySuperadmin(ctx, actor)
	cancel()
	if err != nil {
		writeAdminErr(c, err)
		c.Abort()
		return
	}

	// Do not give the business operation the authorization query's deadline.
	// Carry the verified identity (not client-supplied scope) to the writer.
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), legacyActorKey{}, actor))
	c.Next()
}
