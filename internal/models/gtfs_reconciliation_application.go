package models

import (
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/migrations"
	"gorm.io/gorm"
)

type GTFSReconciliationApplication struct {
	RunID       string `gorm:"primaryKey;size:32"`
	NetworkID   string `gorm:"size:32;not null"`
	RequestedBy string `gorm:"size:32;not null"`

	CreatedAt time.Time `gorm:"autoCreateTime"`
}

func (GTFSReconciliationApplication) TableName() string {
	return "gtfs_reconciliation_applications"
}

type GTFSReconciliationApplicationItem struct {
	ItemID        string  `gorm:"primaryKey;size:32"`
	NetworkID     string  `gorm:"size:32;not null"`
	RunID         string  `gorm:"size:32;not null"`
	DecisionID    *string `gorm:"size:32"`
	NewOverrideID *string `gorm:"size:32"`
}

func (GTFSReconciliationApplicationItem) TableName() string {
	return "gtfs_reconciliation_application_items"
}

func MigrateGTFSReconciliationApplications(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, statement := range strings.Split(
			migrations.GTFSReconciliationApplicationsSQL,
			";",
		) {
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
