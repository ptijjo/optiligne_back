package models

import (
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/migrations"

	"gorm.io/gorm"
)

type NetworkRouteAssignment struct {
	ID         string    `gorm:"primaryKey;size:32"`
	NetworkID  string    `gorm:"size:32;not null"`
	RouteID    string    `gorm:"size:64;not null"`
	OperatorID string    `gorm:"size:32;not null"`
	DepotID    string    `gorm:"size:32;not null"`
	CreatedBy  string    `gorm:"size:32;not null"`
	CreatedAt  time.Time `gorm:"autoCreateTime"`
	UpdatedAt  time.Time `gorm:"autoUpdateTime"`
	Revision   int64     `gorm:"not null;default:1"`
	RevokedAt  *time.Time
	RevokedBy  *string `gorm:"size:32"`
}

func (NetworkRouteAssignment) TableName() string {
	return "network_route_assignments"
}

func MigrateNetworkRouteAssignments(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, statement := range strings.Split(
			migrations.NetworkRouteAssignmentsSQL,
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

func MigrateNetworkRouteAssignmentEvents(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, statement := range strings.Split(
			migrations.NetworkRouteAssignmentEventsSQL,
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
