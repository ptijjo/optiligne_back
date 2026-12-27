package networks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestVersionCatalogIsolation(t *testing.T) {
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

	schema := "catalog_" + id.New()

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
		&models.Route{},
		&models.Trip{},
	); err != nil {
		t.Fatal(err)
	}

	network := models.Network{
		ID:       "network-rge",
		Code:     "rge",
		Name:     "Grand Est",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	if err := tx.Create(&network).Error; err != nil {
		t.Fatal(err)
	}

	for i := 1; i <= 2; i++ {
		versionID := fmt.Sprintf("version-%d", i)

		version := models.FeedVersion{
			ID:        versionID,
			NetworkID: &network.ID,
			Checksum:  fmt.Sprintf("checksum-%d", i),
			Active:    false,
		}

		if err := tx.Create(&version).Error; err != nil {
			t.Fatal(err)
		}

		route := models.Route{
			ID:            id.New(),
			FeedVersionID: versionID,
			RouteID:       "rge:R1",
			ShortName:     fmt.Sprintf("Ligne %d", i),
		}

		if err := tx.Create(&route).Error; err != nil {
			t.Fatal(err)
		}

		trip := models.Trip{
			ID:            id.New(),
			FeedVersionID: versionID,
			TripID:        fmt.Sprintf("rge:T%d", i),
			RouteID:       route.RouteID,
		}

		if err := tx.Create(&trip).Error; err != nil {
			t.Fatal(err)
		}
	}

	repo := NewVersionCatalog(tx)
	ctx := context.Background()

	t.Run("read_inactive_version", func(t *testing.T) {
		out, err := repo.ListRoutes(
			ctx, network.ID, "version-1", "", 0,
		)

		if err != nil {
			t.Fatal(err)
		}

		if len(out.Items) != 1 {
			t.Fatalf("expected 1 route, got %d", len(out.Items))
		}

		if out.Items[0].ShortName != "Ligne 1" ||
			out.Items[0].TripCount != 1 {
			t.Fatalf("unexpected route: %+v", out.Items[0])
		}
	})

	t.Run("version_isolation", func(t *testing.T) {
		out, err := repo.ListTrips(
			ctx, network.ID, "version-2", "rge:R1", 0,
		)

		if err != nil {
			t.Fatal(err)
		}

		if len(out.Items) != 1 ||
			out.Items[0].TripID != "rge:T2" {
			t.Fatalf("unexpected trips: %+v", out.Items)
		}
	})

	t.Run("reject_wrong_network", func(t *testing.T) {
		_, err := repo.ListRoutes(
			ctx, "network-casas", "version-1", "", 0,
		)

		if !errors.Is(err, ErrVersionNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_unknown_route", func(t *testing.T) {
		_, err := repo.ListTrips(
			ctx, network.ID, "version-1", "unknown", 0,
		)

		if !errors.Is(err, ErrRouteNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("search_routes", func(t *testing.T) {
		out, err := repo.ListRoutes(
			ctx, network.ID, "version-1", "Ligne 2", 0,
		)

		if err != nil {
			t.Fatal(err)
		}

		if len(out.Items) != 0 {
			t.Fatal("search must not return another version")
		}
	})
}
