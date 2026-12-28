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

	if err := models.MigrateFeedPublicationProvenance(tx); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateNetworkRouteAssignments(tx); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		if err := models.MigrateNetworkRouteAssignmentEvents(tx); err != nil {
			t.Fatal(err)
		}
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

	t.Run("assignment_lifecycle", func(t *testing.T) {
		var assignment models.NetworkRouteAssignment

		if err := tx.
			Where(
				"network_id = ? AND route_id = ? AND depot_id = ?",
				rge,
				"rge:R1",
				"depot-1",
			).
			Take(&assignment).Error; err != nil {
			t.Fatal(err)
		}

		if assignment.Revision != 1 {
			t.Fatal("expected initial revision 1")
		}

		t.Run("reject_empty_reason", func(t *testing.T) {
			_, err := repo.Revoke(
				ctx, rge, assignment.ID,
				"admin-2", "   ", 1,
			)

			if !errors.Is(err, ErrInvalidAssignment) {
				t.Fatalf("unexpected error: %v", err)
			}
		})

		t.Run("reject_wrong_network", func(t *testing.T) {
			_, err := repo.Revoke(
				ctx, casas, assignment.ID,
				"admin-2", "Test", 1,
			)

			if !errors.Is(err, ErrAssignmentNotFound) {
				t.Fatalf("unexpected error: %v", err)
			}
		})

		t.Run("revoke_assignment", func(t *testing.T) {
			out, err := repo.Revoke(
				ctx, rge, assignment.ID,
				"admin-2", "Fin du contrat", 1,
			)
			if err != nil {
				t.Fatal(err)
			}

			if out.Revision != 2 ||
				out.RevokedAt == nil ||
				out.RevokedBy == nil ||
				*out.RevokedBy != "admin-2" {
				t.Fatalf("unexpected assignment: %+v", out)
			}
		})

		t.Run("reject_stale_revision", func(t *testing.T) {
			_, err := repo.Revoke(
				ctx, rge, assignment.ID,
				"admin-3", "Test", 1,
			)

			if !errors.Is(err, ErrRevisionConflict) {
				t.Fatalf("unexpected error: %v", err)
			}
		})

		t.Run("reject_already_revoked", func(t *testing.T) {
			_, err := repo.Revoke(
				ctx, rge, assignment.ID,
				"admin-3", "Test", 2,
			)

			if !errors.Is(err, ErrAssignmentState) {
				t.Fatalf("unexpected error: %v", err)
			}
		})

		t.Run("reject_restore_missing_route", func(t *testing.T) {
			_, err := repo.Restore(
				ctx, rge, "version-2", assignment.ID,
				"admin-3", "Nouveau contrat", 2,
			)

			if !errors.Is(err, ErrRouteNotFound) {
				t.Fatalf("unexpected error: %v", err)
			}
		})

		t.Run("restore_assignment", func(t *testing.T) {
			out, err := repo.Restore(
				ctx, rge, "version-1", assignment.ID,
				"admin-3", "Nouveau contrat", 2,
			)
			if err != nil {
				t.Fatal(err)
			}

			if out.Revision != 3 ||
				out.RevokedAt != nil ||
				out.RevokedBy != nil ||
				out.CreatedBy != "admin-1" {
				t.Fatalf("unexpected assignment: %+v", out)
			}

			var restored bool

			if err := tx.Raw(`
	SELECT
		revoked_at IS NULL
		AND revoked_by IS NULL
	FROM network_route_assignments
	WHERE id = ?
`, assignment.ID).Scan(&restored).Error; err != nil {
				t.Fatal(err)
			}

			if !restored {
				t.Fatal("revocation fields must be NULL in PostgreSQL")
			}
		})

		t.Run("preserve_event_history", func(t *testing.T) {
			type event struct {
				Revision    int64
				Action      string
				RequestedBy string
				Reason      *string
			}

			var events []event

			if err := tx.
				Table("network_route_assignment_events").
				Where("assignment_id = ?", assignment.ID).
				Order("revision ASC").
				Scan(&events).Error; err != nil {
				t.Fatal(err)
			}

			if len(events) != 3 {
				t.Fatalf("expected 3 events, got %d", len(events))
			}

			expectedActions := []string{
				"created",
				"revoked",
				"restored",
			}

			expectedAuthors := []string{
				"admin-1",
				"admin-2",
				"admin-3",
			}

			for i, event := range events {
				if event.Revision != int64(i+1) ||
					event.Action != expectedActions[i] ||
					event.RequestedBy != expectedAuthors[i] {
					t.Fatalf("unexpected event: %+v", event)
				}
			}

			if events[0].Reason != nil ||
				events[1].Reason == nil ||
				*events[1].Reason != "Fin du contrat" ||
				events[2].Reason == nil ||
				*events[2].Reason != "Nouveau contrat" {
				t.Fatal("event reasons must be preserved")
			}
		})
	})

	t.Run("paginate_assignments", func(t *testing.T) {
		// Crée 101 lignes d'affectation fictives dans
		// notre schéma PostgreSQL temporaire.
		if err := tx.Exec(`
			INSERT INTO network_route_assignments (
				id,
				network_id,
				route_id,
				operator_id,
				depot_id,
				created_by
			)
			SELECT
				'page-' || lpad(i::text, 3, '0'),
				?,
				'casas:page-' || lpad(i::text, 3, '0'),
				'operator-1',
				'depot-1',
				'admin-1'
			FROM generate_series(1, 101) AS i
		`, casas).Error; err != nil {
			t.Fatal(err)
		}

		if err := tx.Exec(`
			INSERT INTO network_route_assignment_events (
				network_id,
				assignment_id,
				revision,
				action,
				requested_by,
				created_at
			)
			SELECT
				network_id,
				id,
				1,
				'created',
				created_by,
				created_at
			FROM network_route_assignments
			WHERE network_id = ?
		`, casas).Error; err != nil {
			t.Fatal(err)
		}

		first, err := repo.ListForVersion(
			ctx,
			casas,
			"version-casas",
			0,
		)
		if err != nil {
			t.Fatal(err)
		}

		if len(first.Items) != 100 ||
			!first.HasMore ||
			first.Offset != 0 {
			t.Fatal("invalid first page")
		}

		second, err := repo.ListForVersion(
			ctx,
			casas,
			"version-casas",
			100,
		)
		if err != nil {
			t.Fatal(err)
		}

		if len(second.Items) != 1 ||
			second.HasMore ||
			second.Offset != 100 {
			t.Fatal("invalid second page")
		}

		seen := make(map[string]bool)

		for _, page := range []*AssignmentPage{
			first,
			second,
		} {
			for _, item := range page.Items {
				if seen[item.ID] {
					t.Fatalf("duplicate assignment: %s", item.ID)
				}

				seen[item.ID] = true

				if item.NetworkID != casas {
					t.Fatal("unexpected network")
				}

				if item.RoutePresent {
					t.Fatal("fixture route must be missing")
				}
			}
		}

		if len(seen) != 101 {
			t.Fatalf("expected 101 assignments, got %d", len(seen))
		}

		if second.Items[0].RouteID != "casas:page-101" {
			t.Fatal("unexpected pagination order")
		}

		empty, err := repo.ListForVersion(
			ctx,
			casas,
			"version-casas",
			200,
		)
		if err != nil {
			t.Fatal(err)
		}

		if len(empty.Items) != 0 || empty.HasMore {
			t.Fatal("expected empty page")
		}
	})
}
