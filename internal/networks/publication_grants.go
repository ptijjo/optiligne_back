package networks

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/gorm"
)

var (
	errPublicationGrantAccountNotFound = errors.New("publication grant account not found")
	errPublicationGrantConflict        = errors.New("publication grant conflict")
	errPublicationGrantUnavailable     = errors.New("publication grant storage unavailable")
)

type publicationPermissions struct {
	CanPublish      bool `json:"canPublish"`
	CanManageGrants bool `json:"canManageGrants"`
	CanManageLegacy bool `json:"canManageLegacy"`
}

type publicationGrantView struct {
	AdminUserID string `json:"adminUserId"`
	Email       string `json:"email"`
}

type publicationGrantReceipt struct {
	ID          string `json:"id"`
	NetworkID   string `json:"networkId"`
	AdminUserID string `json:"adminUserId"`
	Action      string `json:"action"`
	RequestedBy string `json:"requestedBy"`
	Reason      string `json:"reason"`
}

type publicationGrantRepository struct {
	db *gorm.DB
}

// One query, one database snapshot, no implicit rights from JWT metadata.
// The account must still exist. A global right is independent of scoped grants.
func (r publicationGrantRepository) permissions(ctx context.Context, actor, networkID string) (publicationPermissions, error) {
	var out publicationPermissions
	if r.db == nil {
		return out, errPublicationGrantUnavailable
	}
	var row struct {
		GlobalAccess bool
		ScopedAccess bool
	}
	result := r.db.WithContext(ctx).Raw(`
		SELECT EXISTS (SELECT 1 FROM publication_superadmins s WHERE s.admin_user_id=a.id) AS global_access,
			EXISTS (SELECT 1 FROM network_publication_grants g WHERE g.admin_user_id=a.id AND g.network_id=?) AS scoped_access
		FROM admin_users a WHERE a.id=?`, networkID, actor).Scan(&row)
	if result.Error != nil {
		return out, result.Error
	}
	if result.RowsAffected != 1 {
		return out, errPublicationForbidden
	}
	out.CanPublish = row.GlobalAccess || row.ScopedAccess
	out.CanManageGrants = row.GlobalAccess
	out.CanManageLegacy = row.GlobalAccess
	return out, nil
}

// Lock the actor's current global grant until commit. Never acquire a network
// row lock before touching the scoped grant: publication writes lock their
// permissions before acquiring the shared network lock.
func (r publicationGrantRepository) withAdmin(ctx context.Context, actor, networkID string, run func(*gorm.DB) error) error {
	if r.db == nil {
		return errPublicationGrantUnavailable
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockPublicationPermission(tx, actor, networkID, true); err != nil {
			return err
		}
		var exists bool
		if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM networks WHERE id=?)", networkID).Scan(&exists).Error; err != nil {
			return err
		}
		if !exists {
			return publications.ErrNetworkNotFound
		}
		return run(tx)
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func (r publicationGrantRepository) list(ctx context.Context, actor, networkID string, offset int) (*publications.PublicationPage[publicationGrantView], error) {
	out := &publications.PublicationPage[publicationGrantView]{
		Items: make([]publicationGrantView, 0), Offset: offset,
	}
	err := r.withAdmin(ctx, actor, networkID, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT g.admin_user_id, COALESCE(a.email,'') AS email
			FROM network_publication_grants g JOIN admin_users a ON a.id=g.admin_user_id
			WHERE g.network_id=? ORDER BY g.admin_user_id LIMIT ? OFFSET ?`,
			networkID, publications.PublicationPageSize+1, offset).Scan(&out.Items).Error
	})
	if err != nil {
		return nil, err
	}
	if len(out.Items) > publications.PublicationPageSize {
		out.HasMore = true
		out.Items = out.Items[:publications.PublicationPageSize]
	}
	return out, nil
}

func (r publicationGrantRepository) change(ctx context.Context, actor, networkID, target, reason string, grant bool) (*publicationGrantReceipt, error) {
	var out publicationGrantReceipt
	err := r.withAdmin(ctx, actor, networkID, func(tx *gorm.DB) error {
		var accountID string
		found := tx.Raw("SELECT id FROM admin_users WHERE id=? FOR KEY SHARE", target).Scan(&accountID)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 1 {
			return errPublicationGrantAccountNotFound
		}

		var changed *gorm.DB
		action := "revoked"
		if grant {
			// A global administrator already has access; avoid quietly
			// leaving a new scoped entitlement behind if global access is revoked.
			var global bool
			if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM publication_superadmins WHERE admin_user_id=?)", target).Scan(&global).Error; err != nil {
				return err
			}
			if global {
				return errPublicationGrantConflict
			}
			action = "granted"
			changed = tx.Exec(`INSERT INTO network_publication_grants(admin_user_id,network_id)
				VALUES (?,?) ON CONFLICT (admin_user_id,network_id) DO NOTHING`, target, networkID)
		} else {
			changed = tx.Exec("DELETE FROM network_publication_grants WHERE admin_user_id=? AND network_id=?", target, networkID)
		}
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return errPublicationGrantConflict
		}
		out = publicationGrantReceipt{
			ID: id.New(), NetworkID: networkID, AdminUserID: target,
			Action: action, RequestedBy: actor, Reason: reason,
		}
		return tx.Exec(`INSERT INTO network_publication_grant_events
			(id,network_id,admin_user_id,action,requested_by,reason)
			VALUES (?,?,?,?,?,?)`, out.ID, networkID, target, action, actor, reason).Error
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
