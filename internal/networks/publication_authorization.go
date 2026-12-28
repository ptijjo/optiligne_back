package networks

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/response"
	"gorm.io/gorm"
)

var errPublicationForbidden = errors.New("publication permission denied")

func writePublicationForbidden(c *gin.Context) {
	response.Error(c, http.StatusForbidden, "publication_forbidden", "Vous n'êtes pas autorisé à accéder à cette publication.")
}

// The early gate protects all registered publication endpoints, even when
// the payload is malformed. Account identity comes only from the verified JWT;
// operator/depot claims never confer publication rights.
func requirePublicationPermission(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		raw, ok := c.Get("auth")
		claims, valid := raw.(auth.Claims)
		if !ok || !valid || claims.Sub == "" {
			response.Error(c, http.StatusUnauthorized, "unauthorized", "Authentification requise.")
			c.Abort()
			return
		}
		if !validLifecycleID(claims.Sub) || !validLifecycleID(c.Param("networkId")) {
			writePublicationForbidden(c)
			c.Abort()
			return
		}
		if db == nil {
			response.Error(c, http.StatusInternalServerError, "internal", "Erreur interne.")
			c.Abort()
			return
		}

		ctx, cancel := context.WithTimeout(c.Request.Context(), publicationInspectionTimeout)
		defer cancel()
		var allowed bool
		err := db.WithContext(ctx).Raw(`
			SELECT EXISTS (
				SELECT 1 FROM admin_users a
				WHERE a.id = ? AND (
					EXISTS (SELECT 1 FROM publication_superadmins s WHERE s.admin_user_id = a.id)
					OR EXISTS (SELECT 1 FROM network_publication_grants g
						WHERE g.admin_user_id = a.id AND g.network_id = ?)
				)
			)`, claims.Sub, c.Param("networkId")).Scan(&allowed).Error
		if err != nil {
			log.Printf("publication authorization error: %v", err)
			response.Error(c, http.StatusInternalServerError, "internal", "Erreur interne.")
			c.Abort()
			return
		}
		if !allowed {
			writePublicationForbidden(c)
			c.Abort()
			return
		}
		c.Next()
	}
}

// Recheck authorization inside the write transaction, locking the account and
// the grant that authorizes the command until commit. A DELETE of the grant
// cannot race between this check and the publication mutation.
func lockPublicationPermission(tx *gorm.DB, actor, networkID string, globalOnly bool) error {
	if !validLifecycleID(actor) || !validLifecycleID(networkID) {
		return errPublicationForbidden
	}
	var id string
	result := tx.Raw("SELECT id FROM admin_users WHERE id=? FOR KEY SHARE", actor).Scan(&id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errPublicationForbidden
	}

	result = tx.Raw("SELECT admin_user_id FROM publication_superadmins WHERE admin_user_id=? FOR KEY SHARE", actor).Scan(&id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		return nil
	}
	if globalOnly {
		return errPublicationForbidden
	}
	result = tx.Raw(`SELECT admin_user_id FROM network_publication_grants
		WHERE admin_user_id=? AND network_id=? FOR KEY SHARE`, actor, networkID).Scan(&id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errPublicationForbidden
	}
	return nil
}

// The production route adapter leaves business invariants in publications.
// Existing repository transactions become nested savepoints, inside the
// transaction holding the permission locks.
type authorizedPublicationStore struct {
	*publications.Repository
	db *gorm.DB
}

var _ publicationSourceStore = (*authorizedPublicationStore)(nil)
var _ publicationBuildStore = (*authorizedPublicationStore)(nil)
var _ publicationLifecycleStore = (*authorizedPublicationStore)(nil)

func authorizedPublicationWrite[T any](ctx context.Context, db *gorm.DB, actor, networkID string, globalOnly bool,
	run func(*publications.Repository) (*T, error),
) (*T, error) {
	var out *T
	if db == nil {
		return nil, errors.New("publication authorization unavailable")
	}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockPublicationPermission(tx, actor, networkID, globalOnly); err != nil {
			return err
		}
		var err error
		out, err = run(publications.NewRepository(tx))
		return err
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *authorizedPublicationStore) ReviewSource(ctx context.Context, in publications.SourceReviewInput) (*publications.SourceView, error) {
	return authorizedPublicationWrite(ctx, s.db, in.ReviewedBy, in.NetworkID, false,
		func(repo *publications.Repository) (*publications.SourceView, error) {
			return repo.ReviewSource(ctx, in)
		})
}

func (s *authorizedPublicationStore) BuildPublication(ctx context.Context, in publications.BuildInput, policy publications.DistancePolicy) (*models.NetworkPublicationBuild, error) {
	return authorizedPublicationWrite(ctx, s.db, in.RequestedBy, in.NetworkID, false,
		func(repo *publications.Repository) (*models.NetworkPublicationBuild, error) {
			return repo.BuildPublication(ctx, in, policy)
		})
}

func (s *authorizedPublicationStore) ActivatePublication(ctx context.Context, in publications.ActivationInput, policy publications.DistancePolicy) (*models.NetworkPublicationEvent, error) {
	globalOnly := in.RetireLegacyVersionID != nil || in.ResumeLegacyVersionID != nil
	return authorizedPublicationWrite(ctx, s.db, in.RequestedBy, in.NetworkID, globalOnly,
		func(repo *publications.Repository) (*models.NetworkPublicationEvent, error) {
			return repo.ActivatePublication(ctx, in, policy)
		})
}

func (s *authorizedPublicationStore) RollbackPublication(ctx context.Context, in publications.RollbackInput, policy publications.DistancePolicy) (*models.NetworkPublicationEvent, error) {
	return authorizedPublicationWrite(ctx, s.db, in.RequestedBy, in.NetworkID, false,
		func(repo *publications.Repository) (*models.NetworkPublicationEvent, error) {
			return repo.RollbackPublication(ctx, in, policy)
		})
}

func (s *authorizedPublicationStore) RestoreLegacyPublication(ctx context.Context, in publications.LegacyRecoveryInput, policy publications.DistancePolicy) (*models.NetworkPublicationEvent, error) {
	return authorizedPublicationWrite(ctx, s.db, in.RequestedBy, in.NetworkID, true,
		func(repo *publications.Repository) (*models.NetworkPublicationEvent, error) {
			return repo.RestoreLegacyPublication(ctx, in, policy)
		})
}
