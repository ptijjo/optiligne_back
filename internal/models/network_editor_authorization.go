package models

import (
	"strings"

	"github.com/ptijjo/optiligne_back/migrations"
	"gorm.io/gorm"
)

// MigrateNetworkEditorAuthorization installs independent editor grants without
// granting privileges to existing accounts.
func MigrateNetworkEditorAuthorization(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, statement := range strings.Split(migrations.NetworkEditorAuthorizationSQL, "-- statement") {
			statement = strings.TrimSpace(statement)
			if statement != "" {
				if err := tx.Exec(statement).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}
