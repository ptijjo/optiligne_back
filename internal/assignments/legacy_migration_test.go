package assignments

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

func TestLegacyAssignmentMigration(t *testing.T) {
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

	schema := "legacy_assign_" + id.New()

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
		&models.Operator{},
		&models.Depot{},
		&models.RouteAssignment{},
	); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateFeedPublicationProvenance(tx); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateNetworkRouteAssignments(tx); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateNetworkRouteAssignmentEvents(tx); err != nil {
		t.Fatal(err)
	}

	rge := "network-rge"

	fixtures := []any{
		&models.Network{
			ID:       rge,
			Code:     "rge",
			Name:     "Grand Est",
			Timezone: "Europe/Paris",
			Enabled:  true,
		},
		&models.FeedVersion{
			ID:       "legacy",
			Checksum: "checksum-legacy",
			Active:   true,
		},
		&models.FeedVersion{
			ID:        "incoming",
			NetworkID: &rge,
			Checksum:  "checksum-incoming",
		},
		&models.Operator{
			ID:   "operator-1",
			Code: "operator1",
			Name: "Transporteur 1",
		},
		&models.Depot{
			ID:         "depot-1",
			OperatorID: "operator-1",
			Code:       "depot1",
			Name:       "Depot 1",
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "legacy",
			RouteID:       "1001",
			ShortName:     "R1",
			LongName:      "Ville A - Ville B",
			RouteType:     712,
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "legacy",
			RouteID:       "1002",
			ShortName:     "R2",
			LongName:      "Ville C - Ville D",
			RouteType:     712,
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "incoming",
			RouteID:       "rge:1001",
			ShortName:     "R1",
			LongName:      "Ville A - Ville B",
			RouteType:     712,
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "incoming",
			RouteID:       "rge:1002",
			ShortName:     "R2",
			LongName:      "Ville C - Ville D",
			RouteType:     713,
		},
		&models.RouteAssignment{
			ID:            id.New(),
			FeedVersionID: "legacy",
			RouteID:       "1001",
			OperatorID:    "operator-1",
			DepotID:       "depot-1",
		},
		&models.RouteAssignment{
			ID:            id.New(),
			FeedVersionID: "legacy",
			RouteID:       "1002",
			OperatorID:    "operator-1",
			DepotID:       "depot-1",
		},
	}

	for _, fixture := range fixtures {
		if err := tx.Create(fixture).Error; err != nil {
			t.Fatal(err)
		}
	}

	repo := NewRepository(tx)
	ctx := context.Background()

	input := LegacyMigrationInput{
		NetworkID:       rge,
		LegacyVersionID: "legacy",
		TargetVersionID: "incoming",
		RequestedBy:     "admin-1",
		ExpectedCount:   2,
	}

	t.Run("reject_unapproved_type_change", func(t *testing.T) {
		_, err := repo.MigrateLegacyRGE(ctx, input)

		if !errors.Is(err, ErrMigrationReviewRequired) {
			t.Fatalf("unexpected error: %v", err)
		}

		var count int64

		if err := tx.Model(
			&models.NetworkRouteAssignment{},
		).Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		if count != 0 {
			t.Fatal("migration must be atomic")
		}
	})

	input.ApprovedTypeChanges = []string{"rge:1002"}

	t.Run("reject_wrong_expected_count", func(t *testing.T) {
		invalid := input
		invalid.ExpectedCount = 3

		_, err := repo.MigrateLegacyRGE(ctx, invalid)

		if !errors.Is(err, ErrInvalidMigration) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("migrate_assignments", func(t *testing.T) {
		out, err := repo.MigrateLegacyRGE(ctx, input)
		if err != nil {
			t.Fatal(err)
		}

		if out.Total != 2 ||
			out.Created != 2 ||
			out.Existing != 0 ||
			out.Revoked != 0 {
			t.Fatalf("unexpected result: %+v", out)
		}
	})

	t.Run("retry_is_idempotent", func(t *testing.T) {
		out, err := repo.MigrateLegacyRGE(ctx, input)
		if err != nil {
			t.Fatal(err)
		}

		if out.Created != 0 || out.Existing != 2 {
			t.Fatalf("unexpected result: %+v", out)
		}
	})

	t.Run("preserve_revoked_assignment", func(t *testing.T) {
		var assignment models.NetworkRouteAssignment

		if err := tx.
			Where("route_id = ?", "rge:1001").
			Take(&assignment).Error; err != nil {
			t.Fatal(err)
		}

		if _, err := repo.Revoke(
			ctx,
			rge,
			assignment.ID,
			"admin-2",
			"Fin du contrat",
			1,
		); err != nil {
			t.Fatal(err)
		}

		out, err := repo.MigrateLegacyRGE(ctx, input)
		if err != nil {
			t.Fatal(err)
		}

		if out.Created != 0 ||
			out.Existing != 1 ||
			out.Revoked != 1 {
			t.Fatalf("unexpected result: %+v", out)
		}

		var current models.NetworkRouteAssignment

		if err := tx.
			Where("id = ?", assignment.ID).
			Take(&current).Error; err != nil {
			t.Fatal(err)
		}

		if current.Revision != 2 || current.RevokedAt == nil {
			t.Fatal("revocation must be preserved")
		}
	})

	t.Run("preserve_legacy_and_official_data", func(t *testing.T) {
		var legacy models.FeedVersion
		var incoming models.FeedVersion
		var route models.Route

		if err := tx.
			Where("id = ?", "legacy").
			Take(&legacy).Error; err != nil {
			t.Fatal(err)
		}

		if err := tx.
			Where("id = ?", "incoming").
			Take(&incoming).Error; err != nil {
			t.Fatal(err)
		}

		if !legacy.Active || incoming.Active {
			t.Fatal("publication state must be unchanged")
		}

		if err := tx.
			Where(
				"feed_version_id = ? AND route_id = ?",
				"incoming",
				"rge:1002",
			).
			Take(&route).Error; err != nil {
			t.Fatal(err)
		}

		if route.RouteType != 713 {
			t.Fatal("official route type must be preserved")
		}

		var legacyCount int64

		if err := tx.Model(&models.RouteAssignment{}).
			Count(&legacyCount).Error; err != nil {
			t.Fatal(err)
		}

		if legacyCount != 2 {
			t.Fatal("legacy assignments must be preserved")
		}

		var events int64

		if err := tx.
			Table("network_route_assignment_events").
			Count(&events).Error; err != nil {
			t.Fatal(err)
		}

		if events != 3 {
			t.Fatalf("expected 3 events, got %d", events)
		}
	})
}
