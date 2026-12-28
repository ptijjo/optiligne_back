package models

import (
	"strings"

	"github.com/ptijjo/optiligne_back/migrations"
	"gorm.io/gorm"
)

func MigrateNetworkEditorGrantEvents(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, statement := range strings.Split(migrations.NetworkEditorGrantEventsSQL, "-- statement") {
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
