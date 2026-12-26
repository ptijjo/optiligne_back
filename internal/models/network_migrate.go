package models

import (
	"fmt"

	"gorm.io/gorm"
)

func migrateNetworkModels(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// Normaliser les contraintes des anciennes installations SQL.
		if err := tx.Exec(`
			ALTER TABLE IF EXISTS feed_versions
			DROP CONSTRAINT IF EXISTS feed_versions_checksum_key
		`).Error; err != nil {
			return err
		}

		if err := tx.Exec(`
			ALTER TABLE IF EXISTS feed_versions
			DROP CONSTRAINT IF EXISTS uni_feed_versions_checksum
		`).Error; err != nil {
			return err
		}

		if err := tx.AutoMigrate(
			&Network{},
			&FeedVersion{},
		); err != nil {
			return err
		}

		statements := []string{
			`CREATE UNIQUE INDEX IF NOT EXISTS
				ux_feed_versions_network_checksum
			ON feed_versions (network_id, checksum)
			WHERE network_id IS NOT NULL`,

			`CREATE UNIQUE INDEX IF NOT EXISTS
				ux_feed_versions_legacy_checksum
			ON feed_versions (checksum)
			WHERE network_id IS NULL`,

			`CREATE UNIQUE INDEX IF NOT EXISTS
				ux_feed_versions_network_active
			ON feed_versions (network_id)
			WHERE network_id IS NOT NULL AND active = true`,

			`DROP INDEX IF EXISTS idx_feed_versions_checksum`,
		}

		for _, statement := range statements {
			if err := tx.Exec(statement).Error; err != nil {
				return fmt.Errorf(
					"network versioning migration: %w",
					err,
				)
			}
		}

		return nil
	})
}
