package models

import (
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/migrations"
	"gorm.io/gorm"
)

type NetworkPublicationEvent struct {
	ID                      string
	NetworkID               string
	Revision                int64
	Action                  string
	PreviousVersionID       *string
	EffectiveVersionID      string
	Fingerprint             string
	RetiredLegacyVersionID  *string
	RestoredLegacyVersionID *string
	ResumedLegacyVersionID  *string
	RequestedBy             string
	Reason                  string
	CreatedAt               time.Time
}

func (NetworkPublicationEvent) TableName() string {
	return "network_publication_events"
}

func MigrateFeedPublicationActivations(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// 0013 replaces the 0012 activation guards and recognizes emergency
		// state. Do not reinstall the older guards during startup.
		var upgraded bool
		if err := tx.Raw(`SELECT EXISTS (
			SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass(format('%I.network_publication_events',current_schema()))
			AND attname='restored_legacy_version_id' AND NOT attisdropped
		)`).Scan(&upgraded).Error; err != nil {
			return err
		}
		if upgraded {
			return nil
		}
		for _, statement := range strings.Split(migrations.FeedPublicationActivationsSQL, "-- statement") {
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

func MigrateLegacyPublicationRecovery(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// 0018 replaces only the lifecycle validation function. Install it
		// atomically with 0013 on every startup, including schema upgrades.
		for _, statement := range strings.Split(migrations.LegacyPublicationRecoverySQL+"\n-- statement\n"+migrations.ProgressivePublicationSQL, "-- statement") {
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
