package networks

import (
	"context"
	"errors"

	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/gorm"
)

var (
	errEditorGrantAccountNotFound = errors.New("editor grant account not found")
	errEditorGrantConflict        = errors.New("editor grant conflict")
)

type editorPermissions struct {
	CanRead               bool `json:"canRead"`
	CanEdit               bool `json:"canEdit"`
	CanPublish            bool `json:"canPublish"`
	CanManageEditorGrants bool `json:"canManageEditorGrants"`
}

type editorGrantView struct {
	AdminUserID string `json:"adminUserId"`
	Email       string `json:"email"`
}

type editorGrantReceipt struct {
	ID          string `json:"id"`
	NetworkID   string `json:"networkId"`
	AdminUserID string `json:"adminUserId"`
	Action      string `json:"action"`
	RequestedBy string `json:"requestedBy"`
	Reason      string `json:"reason"`
}

type editorGrantRepository struct {
	db *gorm.DB
}

func (r editorGrantRepository) permissions(ctx context.Context, actor, networkID string) (editorPermissions, error) {
	p, err := networkaccess.Effective(ctx, r.db, actor, networkID)
	if err != nil {
		return editorPermissions{}, err
	}
	return editorPermissions{
		CanRead:               p.CanRead(),
		CanEdit:               p.CanEdit(),
		CanPublish:            p.GlobalAccess || p.PublisherAccess,
		CanManageEditorGrants: p.GlobalAccess,
	}, nil
}

// Share the existing superadmin transaction guard with publisher delegation.
// It rechecks and locks the live account and global grant until commit, then
// checks that the network exists. It never grants any publication privilege.
func (r editorGrantRepository) withAdmin(ctx context.Context, actor, networkID string, run func(*gorm.DB) error) error {
	return (publicationGrantRepository{db: r.db}).withAdmin(ctx, actor, networkID, run)
}

func (r editorGrantRepository) list(ctx context.Context, actor, networkID string, offset int) (*publications.PublicationPage[editorGrantView], error) {
	out := &publications.PublicationPage[editorGrantView]{
		Items: make([]editorGrantView, 0), Offset: offset,
	}
	err := r.withAdmin(ctx, actor, networkID, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT g.admin_user_id, COALESCE(a.email,'') AS email
			FROM network_editor_grants g JOIN admin_users a ON a.id=g.admin_user_id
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

func (r editorGrantRepository) change(ctx context.Context, actor, networkID, target, reason string, grant bool) (*editorGrantReceipt, error) {
	var out editorGrantReceipt
	err := r.withAdmin(ctx, actor, networkID, func(tx *gorm.DB) error {
		var accountID string
		found := tx.Raw("SELECT id FROM admin_users WHERE id=? FOR KEY SHARE", target).Scan(&accountID)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 1 {
			return errEditorGrantAccountNotFound
		}

		var changed *gorm.DB
		action := "revoked"
		if grant {
			// A superadmin already has editor rights through the global grant.
			// Do not leave a redundant scoped privilege after global revocation.
			var global bool
			if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM publication_superadmins WHERE admin_user_id=?)", target).Scan(&global).Error; err != nil {
				return err
			}
			if global {
				return errEditorGrantConflict
			}
			action = "granted"
			changed = tx.Exec(`INSERT INTO network_editor_grants(admin_user_id,network_id)
				VALUES (?,?) ON CONFLICT (admin_user_id,network_id) DO NOTHING`, target, networkID)
		} else {
			changed = tx.Exec("DELETE FROM network_editor_grants WHERE admin_user_id=? AND network_id=?", target, networkID)
		}
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return errEditorGrantConflict
		}
		out = editorGrantReceipt{
			ID: id.New(), NetworkID: networkID, AdminUserID: target,
			Action: action, RequestedBy: actor, Reason: reason,
		}
		// In the same transaction: audit failure rolls back the grant mutation.
		return tx.Exec(`INSERT INTO network_editor_grant_events
			(id,network_id,admin_user_id,action,requested_by,reason)
			VALUES (?,?,?,?,?,?)`, out.ID, networkID, target, action, actor, reason).Error
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
