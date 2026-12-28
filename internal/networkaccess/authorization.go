// Package networkaccess implements the administrative draft/import authorization
// boundary. The publication lifecycle retains its independent authorization.
package networkaccess

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
)

var (
	ErrForbidden   = errors.New("network access forbidden")
	ErrUnavailable = errors.New("network authorization unavailable")
)

func validID(value string) bool {
	return value != "" && strings.TrimSpace(value) == value &&
		utf8.ValidString(value) && !strings.ContainsRune(value, 0) &&
		utf8.RuneCountInString(value) <= 32
}

type Permissions struct {
	GlobalAccess    bool
	EditorAccess    bool
	PublisherAccess bool
}

func (p Permissions) CanRead() bool {
	return p.GlobalAccess || p.EditorAccess || p.PublisherAccess
}

func (p Permissions) CanEdit() bool {
	return p.GlobalAccess || p.EditorAccess
}

func Effective(ctx context.Context, db *gorm.DB, actor, networkID string) (Permissions, error) {
	var out Permissions
	if !validID(actor) || !validID(networkID) {
		return out, ErrForbidden
	}
	if db == nil {
		return out, ErrUnavailable
	}
	result := db.WithContext(ctx).Raw(`
		SELECT
			EXISTS (SELECT 1 FROM publication_superadmins s WHERE s.admin_user_id=a.id) AS global_access,
			EXISTS (SELECT 1 FROM network_editor_grants e WHERE e.admin_user_id=a.id AND e.network_id=?) AS editor_access,
			EXISTS (SELECT 1 FROM network_publication_grants p WHERE p.admin_user_id=a.id AND p.network_id=?) AS publisher_access
		FROM admin_users a WHERE a.id=?`, networkID, networkID, actor).Scan(&out)
	if result.Error != nil {
		return out, result.Error
	}
	if result.RowsAffected != 1 {
		return out, ErrForbidden
	}
	return out, nil
}

func CheckAccount(ctx context.Context, db *gorm.DB, actor string) error {
	if !validID(actor) {
		return ErrForbidden
	}
	if db == nil {
		return ErrUnavailable
	}
	var exists bool
	if err := db.WithContext(ctx).Raw("SELECT EXISTS (SELECT 1 FROM admin_users WHERE id=?)", actor).Scan(&exists).Error; err != nil {
		return err
	}
	if !exists {
		return ErrForbidden
	}
	return nil
}

// Lock the actual authorizing row, and the live account, before acquiring any
// business/network locks. Revocation or deletion must wait for this transaction
// to finish; a permission revoked before this check cannot authorize a write.
func lockEditor(tx *gorm.DB, actor, networkID string) error {
	if !validID(actor) || !validID(networkID) {
		return ErrForbidden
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
	if result.RowsAffected == 1 {
		return nil
	}

	result = tx.Raw(`SELECT admin_user_id FROM network_editor_grants
		WHERE admin_user_id=? AND network_id=? FOR KEY SHARE`, actor, networkID).Scan(&id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrForbidden
	}
	return nil
}

// EditorWrite commits before the HTTP handler sends its success response.
// Repository transactions inside the callback use nested savepoints.
func EditorWrite[T any](ctx context.Context, db *gorm.DB, actor, networkID string, run func(*gorm.DB) (*T, error)) (*T, error) {
	if db == nil {
		return nil, ErrUnavailable
	}
	var out *T
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockEditor(tx, actor, networkID); err != nil {
			return err
		}
		var err error
		out, err = run(tx)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	return out, nil
}
