package networkaccess

import (
	"context"

	"gorm.io/gorm"
)

// CheckSuperadmin checks only the explicit global permission of a live actor.
// Network-specific editor and publisher grants cannot authorize this boundary.
func CheckSuperadmin(ctx context.Context, db *gorm.DB, actor string) error {
	if !validID(actor) {
		return ErrForbidden
	}
	if db == nil {
		return ErrUnavailable
	}
	var allowed bool
	if err := db.WithContext(ctx).Raw(`
		SELECT EXISTS (
			SELECT 1 FROM admin_users a
			JOIN publication_superadmins s ON s.admin_user_id = a.id
			WHERE a.id = ?
		)`, actor).Scan(&allowed).Error; err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	return nil
}

// LockSuperadmin must run inside the business write transaction. Lock the
// account first, then the actual authorizing grant, before business locks.
// Account deletion and grant revocation must wait until the transaction ends.
func LockSuperadmin(tx *gorm.DB, actor string) error {
	if !validID(actor) {
		return ErrForbidden
	}
	if tx == nil {
		return ErrUnavailable
	}
	var id string
	result := tx.Raw("SELECT id FROM admin_users WHERE id=? FOR KEY SHARE", actor).Scan(&id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrForbidden
	}
	result = tx.Raw("SELECT admin_user_id FROM publication_superadmins WHERE admin_user_id=? FOR KEY SHARE", actor).Scan(&id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrForbidden
	}
	return nil
}
