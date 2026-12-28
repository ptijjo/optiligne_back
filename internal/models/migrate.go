package models

import "gorm.io/gorm"

func AutoMigrate(db *gorm.DB) error {
	if err := migrateNetworkModels(db); err != nil {

		return err
	}

	if err := db.AutoMigrate(
		&Agency{},
		&Route{},
		&Trip{},
		&Stop{},
		&StopTime{},
		&Calendar{},
		&CalendarDate{},
		&Shape{},
		&StopFrac{},
		&Operator{},
		&Depot{},
		&RouteAssignment{},
		&AdminUser{},
		&RefreshToken{},
		&GTFSImportJob{},
	); err != nil {
		return err
	}

	if err := db.Exec(`
		ALTER TABLE shapes
		ADD COLUMN IF NOT EXISTS geom geometry(LineString, 4326)
	`).Error; err != nil {
		return err
	}

	if err := MigrateManualOverrides(db); err != nil {
		return err
	}

	if err := MigrateGTFSReconciliation(db); err != nil {
		return err
	}

	if err := MigrateGTFSReconciliationDecisions(db); err != nil {
		return err
	}

	if err := MigrateGTFSReconciliationApplications(db); err != nil {
		return err
	}

	if err := MigrateNetworkRouteAssignments(db); err != nil {
		return err
	}
	if err := MigrateNetworkRouteAssignmentEvents(db); err != nil {
		return err
	}

	if err := MigrateFeedPublicationProvenance(db); err != nil {
		return err
	}

	if err := MigrateFeedPublicationBuilds(db); err != nil {
		return err
	}

	if err := MigrateFeedPublicationActivations(db); err != nil {
		return err
	}

	if err := MigrateLegacyPublicationRecovery(db); err != nil {
		return err
	}

	if err := MigratePublicationAuthorization(db); err != nil {
		return err
	}

	if err := MigratePublicationGrantEvents(db); err != nil {
		return err
	}

	if err := MigrateNetworkEditorAuthorization(db); err != nil {
		return err
	}

	if err := MigrateNetworkEditorGrantEvents(db); err != nil {
		return err
	}

	return db.Exec(`
		CREATE INDEX IF NOT EXISTS idx_shapes_geom
		ON shapes USING GIST (geom)
	`).Error
}
