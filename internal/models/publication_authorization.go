package models

import (
	"strings"

	"github.com/ptijjo/optiligne_back/migrations"
	"gorm.io/gorm"
)

// MigratePublicationAuthorization installs explicit permissions without
// granting privileges to existing accounts.
func MigratePublicationAuthorization(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, statement := range strings.Split(migrations.PublicationAuthorizationSQL, "-- statement") {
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
