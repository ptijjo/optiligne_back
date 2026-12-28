package overrides

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestStopPositionOverrides(t *testing.T) {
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

	var databaseName string

	if err := db.Raw("SELECT current_database()").
		Scan(&databaseName).Error; err != nil {
		t.Fatal(err)
	}

	if databaseName != "optiligne_test" {
		t.Fatal("tests must use optiligne_test")
	}

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	schema := "overrides_" + id.New()

	if err := tx.Exec(
		fmt.Sprintf("CREATE SCHEMA %q", schema),
	).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.Exec(
		fmt.Sprintf("SET LOCAL search_path TO %q", schema),
	).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.AutoMigrate(
		&models.Network{},
		&models.FeedVersion{},
		&models.Stop{},
	); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateFeedPublicationProvenance(tx); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateManualOverrides(tx); err != nil {
		t.Fatal(err)
	}

	// La migration doit pouvoir être rejouée.
	if err := models.MigrateManualOverrides(tx); err != nil {
		t.Fatal(err)
	}

	network := models.Network{
		ID:       "network-rge",
		Code:     "rge",
		Name:     "Grand Est",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	otherNetwork := models.Network{
		ID:       "network-casas",
		Code:     "casas",
		Name:     "CASAS",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	for _, n := range []models.Network{network, otherNetwork} {
		if err := tx.Create(&n).Error; err != nil {
			t.Fatal(err)
		}
	}

	version := models.FeedVersion{
		ID:        "version-rge",
		NetworkID: &network.ID,
		Checksum:  "checksum-rge",
	}

	if err := tx.Create(&version).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.Exec(`
		INSERT INTO stops (
			id, feed_version_id, stop_id, name, lat, lon
		)
		VALUES (?, ?, ?, ?, ?, ?)
	`,
		"stop-row",
		version.ID,
		"rge:S1",
		"Arrêt A",
		49.0,
		6.0,
	).Error; err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	repo := NewRepository(tx)

	var first *models.ManualOverride

	t.Run("create_correction", func(t *testing.T) {
		var err error

		first, err = repo.SaveStopPosition(
			ctx,
			network.ID,
			version.ID,
			"rge:S1",
			"admin-1",
			0,
			Position{Lat: 49.1, Lon: 6.1},
		)

		if err != nil {
			t.Fatal(err)
		}

		if first.Revision != 1 {
			t.Fatal("expected revision 1")
		}

		var base Position

		if err := json.Unmarshal(
			[]byte(first.BaseValue), &base,
		); err != nil {
			t.Fatal(err)
		}

		if base != (Position{Lat: 49.0, Lon: 6.0}) {
			t.Fatalf("unexpected base: %+v", base)
		}
	})

	if first == nil {
		t.Fatal("initial correction failed")
	}

	t.Run("preserve_history", func(t *testing.T) {
		second, err := repo.SaveStopPosition(
			ctx,
			network.ID,
			version.ID,
			"rge:S1",
			"admin-2",
			1,
			Position{Lat: 49.2, Lon: 6.2},
		)

		if err != nil {
			t.Fatal(err)
		}

		if second.Revision != 2 {
			t.Fatal("expected revision 2")
		}

		var firstBase, secondBase Position

		if err := json.Unmarshal(
			[]byte(first.BaseValue),
			&firstBase,
		); err != nil {
			t.Fatal(err)
		}

		if err := json.Unmarshal(
			[]byte(second.BaseValue),
			&secondBase,
		); err != nil {
			t.Fatal(err)
		}

		if firstBase != secondBase {
			t.Fatalf(
				"official base must be preserved: expected %+v, got %+v",
				firstBase,
				secondBase,
			)
		}

		var count int64

		if err := tx.Model(&models.ManualOverride{}).
			Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		if count != 2 {
			t.Fatalf("expected 2 revisions, got %d", count)
		}
	})

	t.Run("reject_stale_revision", func(t *testing.T) {
		_, err := repo.SaveStopPosition(
			ctx,
			network.ID,
			version.ID,
			"rge:S1",
			"admin-1",
			1,
			Position{Lat: 49.3, Lon: 6.3},
		)

		if !errors.Is(err, ErrRevisionConflict) {
			t.Fatalf("expected revision conflict, got %v", err)
		}
	})

	t.Run("reject_other_network", func(t *testing.T) {
		_, err := repo.SaveStopPosition(
			ctx,
			otherNetwork.ID,
			version.ID,
			"rge:S1",
			"admin-1",
			0,
			Position{Lat: 49.3, Lon: 6.3},
		)

		if !errors.Is(err, ErrStopNotFound) {
			t.Fatalf("expected stop not found, got %v", err)
		}
	})

	t.Run("reject_invalid_coordinates", func(t *testing.T) {
		_, err := repo.SaveStopPosition(
			ctx,
			network.ID,
			version.ID,
			"rge:S1",
			"admin-1",
			2,
			Position{Lat: 100, Lon: 6.3},
		)

		if !errors.Is(err, ErrInvalidCorrection) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("official_data_unchanged", func(t *testing.T) {
		var position Position

		if err := tx.Raw(`
			SELECT lat, lon
			FROM stops
			WHERE id = 'stop-row'
		`).Scan(&position).Error; err != nil {
			t.Fatal(err)
		}

		if position != (Position{Lat: 49.0, Lon: 6.0}) {
			t.Fatal("official data was modified")
		}

		var count int64
		if err := tx.Model(&models.ManualOverride{}).
			Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		if count != 2 {
			t.Fatalf("expected 2 revisions, got %d", count)
		}
	})

	t.Run("reconciliation_preview", func(t *testing.T) {
		testReconciliationPreview(
			t,
			tx,
			repo,
			network.ID,
			version.ID,
			otherNetwork.ID,
		)
	})
}
