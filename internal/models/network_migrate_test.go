package models

import (
	"fmt"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestNetworkMigration_PreservesLegacyData(t *testing.T) {
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}

	db, err := gorm.Open(
		postgres.New(postgres.Config{
			DSN:                  dsn,
			PreferSimpleProtocol: true,
		}),
		&gorm.Config{},
	)
	if err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()

	var databaseName string

	if err := db.Raw("SELECT current_database()").
		Scan(&databaseName).Error; err != nil {
		t.Fatal(err)
	}

	if databaseName != "optiligne_test" {
		t.Fatalf("refusing to test on database %q", databaseName)
	}

	migration, err := os.ReadFile(
		"../../migrations/0002_network_versioning.sql",
	)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		migrate func(*gorm.DB) error
	}{
		{
			name:    "gorm_migration",
			migrate: migrateNetworkModels,
		},
		{
			name: "sql_migration",
			migrate: func(tx *gorm.DB) error {
				return tx.Exec(string(migration)).Error
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			defer tx.Rollback()

			schema := fmt.Sprintf(
				"network_legacy_%d",
				time.Now().UnixNano(),
			)

			statements := []string{
				"CREATE SCHEMA " + schema,

				"SET LOCAL search_path TO " + schema,

				`CREATE TABLE feed_versions (
					id VARCHAR(32) PRIMARY KEY,
					checksum VARCHAR(128) UNIQUE NOT NULL,
					publisher VARCHAR(255),
					feed_version VARCHAR(64),
					start_date VARCHAR(8),
					end_date VARCHAR(8),
					active BOOLEAN NOT NULL DEFAULT FALSE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
					updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
				)`,

				`INSERT INTO feed_versions (
					id, checksum, feed_version, active
				) VALUES (
					'legacy-feed',
					'legacy-checksum',
					'2026',
					true
				)`,

				`CREATE TABLE stops (
					id VARCHAR(32) PRIMARY KEY,
					feed_version_id VARCHAR(32) NOT NULL,
					stop_id VARCHAR(64) NOT NULL,
					name VARCHAR(255),
					lat DOUBLE PRECISION NOT NULL,
					lon DOUBLE PRECISION NOT NULL,
					UNIQUE (feed_version_id, stop_id)
				)`,

				`INSERT INTO stops (
					id,
					feed_version_id,
					stop_id,
					name,
					lat,
					lon
				) VALUES (
					'manual-stop',
					'legacy-feed',
					'rge:123',
					'Arret corrige manuellement',
					49.18,
					6.90
				)`,
			}

			for _, statement := range statements {
				if err := tx.Exec(statement).Error; err != nil {
					t.Fatal(err)
				}
			}

			// Première migration.
			if err := tt.migrate(tx); err != nil {
				t.Fatalf("first migration: %v", err)
			}

			// Vérification de l'idempotence.
			if err := tt.migrate(tx); err != nil {
				t.Fatalf("second migration: %v", err)
			}

			// Vérification de la compatibilité avec AutoMigrate.
			if err := migrateNetworkModels(tx); err != nil {
				t.Fatalf("GORM compatibility: %v", err)
			}

			var legacy FeedVersion

			err := tx.First(
				&legacy,
				"id = ?",
				"legacy-feed",
			).Error
			if err != nil {
				t.Fatal(err)
			}

			if legacy.NetworkID != nil {
				t.Fatal("legacy feed must remain unassigned")
			}

			if !legacy.Active {
				t.Fatal("legacy feed must remain active")
			}

			if legacy.Checksum != "legacy-checksum" {
				t.Fatal("legacy checksum was modified")
			}

			var stop Stop

			err = tx.First(
				&stop,
				"id = ?",
				"manual-stop",
			).Error
			if err != nil {
				t.Fatal(err)
			}

			if stop.Name != "Arret corrige manuellement" {
				t.Fatal("manual stop correction was lost")
			}

			if stop.FeedVersionID != legacy.ID {
				t.Fatal("stop feed association was modified")
			}

			if stop.StopID != "rge:123" ||
				stop.Lat != 49.18 ||
				stop.Lon != 6.90 {
				t.Fatal("stop data was modified")
			}

			network := Network{
				ID:       "network-rge",
				Code:     "rge",
				Name:     "Grand Est",
				Timezone: "Europe/Paris",
				Enabled:  true,
			}

			if err := tx.Create(&network).Error; err != nil {
				t.Fatal(err)
			}

			// L'ancienne unicité globale ne doit plus bloquer
			// un checksum identique dans un réseau.
			version := FeedVersion{
				ID:        "new-version",
				NetworkID: &network.ID,
				Checksum:  legacy.Checksum,
				Active:    false,
			}

			if err := tx.Create(&version).Error; err != nil {
				t.Fatalf("create network version: %v", err)
			}
		})
	}
}
