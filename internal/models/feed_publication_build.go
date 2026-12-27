package models

import (
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/migrations"

	"gorm.io/gorm"
)

type NetworkPublicationBuild struct {
	EffectiveVersionID string `gorm:"primaryKey;size:32"`
	NetworkID          string `gorm:"size:32;not null"`
	SourceVersionID    string `gorm:"size:32;not null"`
	Fingerprint        string `gorm:"size:64;not null"`
	Manifest           string `gorm:"type:jsonb;not null"`
	RequestedBy        string `gorm:"size:32;not null"`
	CreatedAt          time.Time
}

func (NetworkPublicationBuild) TableName() string {
	return "network_publication_builds"
}

func MigrateFeedPublicationBuilds(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		statements := strings.Split(
			migrations.FeedPublicationBuildsSQL,
			"-- statement",
		)

		for _, statement := range statements {
			statement = strings.TrimSpace(statement)

			if statement == "" {
				continue
			}

			if err := tx.Exec(statement).Error; err != nil {
				return err
			}
		}

		return nil
	})
}
