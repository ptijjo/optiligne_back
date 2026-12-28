package models

import (
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/migrations"
	"gorm.io/gorm"
)

type NetworkPublicationEvent struct {
	ID                     string
	NetworkID              string
	Revision               int64
	Action                 string
	PreviousVersionID      *string
	EffectiveVersionID     string
	Fingerprint            string
	RetiredLegacyVersionID *string
	RequestedBy            string
	Reason                 string
	CreatedAt              time.Time
}

func (NetworkPublicationEvent) TableName() string {
	return "network_publication_events"
}

func MigrateFeedPublicationActivations(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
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
