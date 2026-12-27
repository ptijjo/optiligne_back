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

func TestRouteAssignments(t *testing.T) {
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

	schema := "route_assignments_" + id.New()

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
	); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateNetworkRouteAssignments(tx); err != nil {
		t.Fatal(err)
	}

	rge := "network-rge"
	casas := "network-casas"

	fixtures := []any{
		&models.Network{
			ID:       rge,
			Code:     "rge",
			Name:     "Grand Est",
			Timezone: "Europe/Paris",
			Enabled:  true,
		},
		&models.Network{
			ID:       casas,
			Code:     "casas",
			Name:     "CASAS",
			Timezone: "Europe/Paris",
			Enabled:  true,
		},
		&models.FeedVersion{
			ID:        "version-1",
			NetworkID: &rge,
			Checksum:  "checksum-1",
		},
		&models.FeedVersion{
			ID:        "version-2",
			NetworkID: &rge,
			Checksum:  "checksum-2",
		},
		&models.FeedVersion{
			ID:        "version-casas",
			NetworkID: &casas,
			Checksum:  "checksum-casas",
		},
		&models.FeedVersion{
			ID:        "version-active",
			NetworkID: &rge,
			Checksum:  "checksum-active",
			Active:    true,
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "version-1",
			RouteID:       "rge:R1",
			ShortName:     "R1",
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "version-1",
			RouteID:       "rge:R2",
			ShortName:     "R2",
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "version-2",
			RouteID:       "rge:R2",
			ShortName:     "R2",
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "version-casas",
			RouteID:       "casas:R1",
			ShortName:     "R1",
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "version-active",
			RouteID:       "rge:R1",
			ShortName:     "R1",
		},
		&models.Operator{
			ID:   "operator-1",
			Code: "operator1",
			Name: "Transporteur 1",
		},
		&models.Operator{
			ID:   "operator-2",
			Code: "operator2",
			Name: "Transporteur 2",
		},
		&models.Depot{
			ID:         "depot-1",
			OperatorID: "operator-1",
			Code:       "depot1",
			Name:       "Depot 1",
		},
		&models.Depot{
			ID:         "depot-2",
			OperatorID: "operator-1",
			Code:       "depot2",
			Name:       "Depot 2",
		},
		&models.Depot{
			ID:         "depot-3",
			OperatorID: "operator-2",
			Code:       "depot3",
			Name:       "Depot 3",
		},
	}

	for _, fixture := range fixtures {
		if err := tx.Create(fixture).Error; err != nil {
			t.Fatal(err)
		}
	}

	repo := NewRepository(tx)
	ctx := context.Background()

	valid := CreateInput{
		NetworkID:  rge,
		VersionID:  "version-1",
		RouteID:    "rge:R1",
		OperatorID: "operator-1",
		DepotID:    "depot-1",
		CreatedBy:  "admin-1",
	}

	t.Run("create_assignment", func(t *testing.T) {
		out, err := repo.Create(ctx, valid)
		if err != nil {
			t.Fatal(err)
		}

		if out.ID == "" ||
			out.NetworkID != rge ||
			out.RouteID != "rge:R1" ||
			out.OperatorID != "operator-1" ||
			out.DepotID != "depot-1" ||
			out.CreatedBy != "admin-1" {
			t.Fatalf("unexpected assignment: %+v", out)
		}
	})

	tests := []struct {
		name   string
		mutate func(*CreateInput)
		want   error
	}{
		{
			"reject_duplicate",
			func(in *CreateInput) {},
			ErrAlreadyAssigned,
		},
		{
			"reject_empty_route",
			func(in *CreateInput) {
				in.RouteID = ""
			},
			ErrInvalidAssignment,
		},
		{
			"reject_empty_author",
			func(in *CreateInput) {
				in.CreatedBy = "   "
			},
			ErrInvalidAssignment,
		},
		{
			"reject_unknown_network",
			func(in *CreateInput) {
				in.NetworkID = "unknown"
			},
			ErrNetworkNotFound,
		},
		{
			"reject_wrong_network_version",
			func(in *CreateInput) {
				in.VersionID = "version-casas"
			},
			ErrVersionNotFound,
		},
		{
			"reject_unknown_version",
			func(in *CreateInput) {
				in.VersionID = "unknown"
			},
			ErrVersionNotFound,
		},
		{
			"reject_route_from_other_network",
			func(in *CreateInput) {
				in.RouteID = "casas:R1"
			},
			ErrRouteNotFound,
		},
		{
			"reject_wrong_operator",
			func(in *CreateInput) {
				in.DepotID = "depot-3"
			},
			ErrInvalidDepot,
		},
		{
			"reject_unknown_depot",
			func(in *CreateInput) {
				in.DepotID = "unknown"
			},
			ErrInvalidDepot,
		},
		{
			"reject_active_version",
			func(in *CreateInput) {
				in.VersionID = "version-active"
			},
			ErrActiveVersion,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input := valid
			tc.mutate(&input)

			_, err := repo.Create(ctx, input)

			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}

	t.Run("allow_multiple_depots", func(t *testing.T) {
		input := valid
		input.DepotID = "depot-2"

		if _, err := repo.Create(ctx, input); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("assign_second_route", func(t *testing.T) {
		input := valid
		input.RouteID = "rge:R2"

		if _, err := repo.Create(ctx, input); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("list_version_assignments", func(t *testing.T) {
		page, err := repo.ListForVersion(
			ctx,
			rge,
			"version-1",
			0,
		)
		if err != nil {
			t.Fatal(err)
		}

		if len(page.Items) != 3 {
			t.Fatalf("expected 3 assignments, got %d", len(page.Items))
		}

		for _, item := range page.Items {
			if !item.RoutePresent {
				t.Fatal("expected route to be present")
			}
		}
	})

	t.Run("preserve_missing_routes_after_import", func(t *testing.T) {
		page, err := repo.ListForVersion(
			ctx,
			rge,
			"version-2",
			0,
		)
		if err != nil {
			t.Fatal(err)
		}

		if len(page.Items) != 3 {
			t.Fatalf("expected 3 assignments, got %d", len(page.Items))
		}

		missing := 0

		for _, item := range page.Items {
			if !item.RoutePresent {
				missing++
			}
		}

		if missing != 2 {
			t.Fatalf("expected 2 missing assignments, got %d", missing)
		}
	})

	t.Run("isolate_networks", func(t *testing.T) {
		page, err := repo.ListForVersion(
			ctx,
			casas,
			"version-casas",
			0,
		)
		if err != nil {
			t.Fatal(err)
		}

		if len(page.Items) != 0 {
			t.Fatal("assignments leaked across networks")
		}
	})

	t.Run("reject_wrong_network_listing", func(t *testing.T) {
		_, err := repo.ListForVersion(
			ctx,
			casas,
			"version-1",
			0,
		)

		if !errors.Is(err, ErrVersionNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_negative_offset", func(t *testing.T) {
		_, err := repo.ListForVersion(
			ctx,
			rge,
			"version-1",
			-1,
		)

		if !errors.Is(err, ErrInvalidAssignment) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("official_routes_unchanged", func(t *testing.T) {
		var count int64

		if err := tx.Model(&models.Route{}).
			Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		if count != 5 {
			t.Fatalf("expected 5 routes, got %d", count)
		}
	})
}
