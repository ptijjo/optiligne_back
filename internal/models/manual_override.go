package models

import (
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/migrations"

	"gorm.io/gorm"
)

type ManualOverride struct {
	ID            string `gorm:"primaryKey;size:32"`
	NetworkID     string `gorm:"size:32;not null"`
	EntityKind    string `gorm:"size:32;not null"`
	EntityID      string `gorm:"type:text;not null"`
	Field         string `gorm:"size:64;not null"`
	Revision      int64  `gorm:"not null"`
	BaseVersionID string `gorm:"size:32;not null"`
	BaseValue     string `gorm:"type:jsonb;not null"`
	DesiredValue  string `gorm:"type:jsonb;not null"`
	RequestedBy   string `gorm:"size:32;not null"`

	CreatedAt time.Time `gorm:"autoCreateTime"`
}

func (ManualOverride) TableName() string {
	return "manual_overrides"
}

func MigrateManualOverrides(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, statement := range strings.Split(
			migrations.ManualOverridesSQL,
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
