package models

import (
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/migrations"

	"gorm.io/gorm"
)

type GTFSReconciliationRun struct {
	ID              string `gorm:"primaryKey;size:32"`
	NetworkID       string `gorm:"size:32;not null"`
	TargetVersionID string `gorm:"size:32;not null"`
	RequestedBy     string `gorm:"size:32;not null"`

	CreatedAt time.Time `gorm:"autoCreateTime"`
}

func (GTFSReconciliationRun) TableName() string {
	return "gtfs_reconciliation_runs"
}

type GTFSReconciliationItem struct {
	ID               string `gorm:"primaryKey;size:32"`
	RunID            string `gorm:"size:32;not null"`
	NetworkID        string `gorm:"size:32;not null"`
	OverrideID       string `gorm:"size:32;not null"`
	OverrideRevision int64  `gorm:"not null"`
	EntityID         string `gorm:"type:text;not null"`

	BaseValue      string  `gorm:"type:jsonb;not null"`
	DesiredValue   string  `gorm:"type:jsonb;not null"`
	IncomingValue  *string `gorm:"type:jsonb"`
	EffectiveValue *string `gorm:"type:jsonb"`

	Status string `gorm:"size:32;not null"`
}

func (GTFSReconciliationItem) TableName() string {
	return "gtfs_reconciliation_items"
}

func MigrateGTFSReconciliation(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, statement := range strings.Split(
			migrations.GTFSReconciliationSQL,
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
