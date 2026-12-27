package models

import (
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/migrations"

	"gorm.io/gorm"
)

type GTFSReconciliationDecision struct {
	ID        string `gorm:"primaryKey;size:32"`
	NetworkID string `gorm:"size:32;not null"`
	RunID     string `gorm:"size:32;not null"`
	ItemID    string `gorm:"size:32;not null"`

	Revision      int64   `gorm:"not null"`
	Action        string  `gorm:"size:32;not null"`
	SelectedValue *string `gorm:"type:jsonb"`

	RequestedBy string    `gorm:"size:32;not null"`
	CreatedAt   time.Time `gorm:"autoCreateTime"`
}

func (GTFSReconciliationDecision) TableName() string {
	return "gtfs_reconciliation_decisions"
}

func MigrateGTFSReconciliationDecisions(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, statement := range strings.Split(
			migrations.GTFSReconciliationDecisionsSQL,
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
