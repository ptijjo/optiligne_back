package models

import (
	"fmt"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestNetworkVersioning(t *testing.T) {
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	// Schéma isolé, supprimé par le rollback final.
	schema := fmt.Sprintf(
		"network_test_%d",
		time.Now().UnixNano(),
	)

	if err := tx.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.Exec(
		"SET LOCAL search_path TO " + schema,
	).Error; err != nil {
		t.Fatal(err)
	}

	// Simuler une table existante avant migration.
	if err := tx.Exec(`
		CREATE TABLE feed_versions (
    id VARCHAR(32) PRIMARY KEY,
    checksum VARCHAR(128),
    active BOOLEAN NOT NULL DEFAULT FALSE
);

CREATE UNIQUE INDEX idx_feed_versions_checksum
ON feed_versions (checksum);
	`).Error; err != nil {
		t.Fatal(err)
	}

	var databaseName string

	if err := db.Raw("SELECT current_database()").
		Scan(&databaseName).Error; err != nil {
		t.Fatal(err)
	}

	if databaseName != "optiligne_test" {
		t.Fatalf(
			"refusing to run integration tests on database %q",
			databaseName,
		)
	}

	if err := tx.Exec(`
		INSERT INTO feed_versions (id, checksum, active)
		VALUES ('legacy-feed', 'legacy-checksum', true)
	`).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.AutoMigrate(
		&Network{},
		&FeedVersion{},
	); err != nil {
		t.Fatal(err)
	}

	rge := Network{
		ID:       "network-rge",
		Code:     "rge",
		Name:     "Région Grand Est",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	casas := Network{
		ID:       "network-casas",
		Code:     "casas",
		Name:     "CASAS",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	if err := tx.Create(&rge).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.Create(&casas).Error; err != nil {
		t.Fatal(err)
	}

	t.Run("unique network code", func(t *testing.T) {
		err := tx.Transaction(func(nested *gorm.DB) error {
			return nested.Create(&Network{
				ID:       "duplicate-rge",
				Code:     "rge",
				Name:     "Duplicate",
				Timezone: "Europe/Paris",
				Enabled:  true,
			}).Error
		})

		if err == nil {
			t.Fatal("expected duplicate network code rejection")
		}
	})

	t.Run("associate version with network", func(t *testing.T) {
		version := FeedVersion{
			ID:        "feed-rge",
			NetworkID: &rge.ID,
			Checksum:  "rge-checksum",
		}

		if err := tx.Create(&version).Error; err != nil {
			t.Fatal(err)
		}

		var actual FeedVersion

		if err := tx.First(
			&actual,
			"id = ?",
			version.ID,
		).Error; err != nil {
			t.Fatal(err)
		}

		if actual.NetworkID == nil ||
			*actual.NetworkID != rge.ID {
			t.Fatal("unexpected network association")
		}
	})

	t.Run("preserve legacy feed", func(t *testing.T) {
		var legacy FeedVersion

		if err := tx.First(
			&legacy,
			"id = ?",
			"legacy-feed",
		).Error; err != nil {
			t.Fatal(err)
		}

		if legacy.NetworkID != nil {
			t.Fatal("legacy feed must remain unassigned")
		}

		if !legacy.Active {
			t.Fatal("legacy feed must remain active")
		}
	})
}
