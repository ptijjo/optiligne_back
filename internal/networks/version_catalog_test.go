package networks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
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

	if err := models.MigrateFeedPublicationProvenance(tx); err != nil {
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

	t.Run("versioned_stop_correction", func(t *testing.T) {
		if err := tx.AutoMigrate(
			&models.Stop{},
			&models.StopTime{},
		); err != nil {
			t.Fatal(err)
		}

		if err := models.MigrateManualOverrides(tx); err != nil {
			t.Fatal(err)
		}

		for i := 1; i <= 2; i++ {
			versionID := fmt.Sprintf("version-%d", i)
			tripID := fmt.Sprintf("rge:T%d", i)

			if err := tx.Exec(`
				INSERT INTO stops (
					id, feed_version_id, stop_id, name, lat, lon
				)
				VALUES (?, ?, ?, ?, ?, ?)
			`,
				id.New(),
				versionID,
				"rge:S1",
				"Arrêt A",
				49.0,
				6.0,
			).Error; err != nil {
				t.Fatal(err)
			}

			if err := tx.Exec(`
				INSERT INTO stop_times (
					id, feed_version_id, trip_id,
					stop_id, stop_sequence,
					arrival_sec, departure_sec
				)
				VALUES (?, ?, ?, ?, ?, ?, ?)
			`,
				id.New(),
				versionID,
				tripID,
				"rge:S1",
				1,
				28800,
				28800,
			).Error; err != nil {
				t.Fatal(err)
			}
		}

		before, err := repo.LoadCircuit(
			ctx,
			network.ID,
			"version-1",
			"rge:R1",
			"rge:T1",
		)
		if err != nil {
			t.Fatal(err)
		}

		if len(before.Stops) != 1 {
			t.Fatal("expected one stop")
		}

		if before.HasOfficialShape ||
			len(before.Shape.Coordinates) != 0 {
			t.Fatal("missing shape must not generate fake geometry")
		}

		if before.Stops[0].Revision != 0 ||
			!before.Stops[0].CanEdit {
			t.Fatal("expected editable official stop")
		}

		correction, err := repo.SaveCircuitStopPosition(
			ctx,
			network.ID,
			"version-1",
			"rge:R1",
			"rge:T1",
			"rge:S1",
			"admin-test",
			0,
			overrides.Position{
				Lat: 49.1,
				Lon: 6.1,
			},
		)

		if err != nil {
			t.Fatal(err)
		}

		if correction.Revision != 1 {
			t.Fatal("expected revision 1")
		}

		after, err := repo.LoadCircuit(
			ctx,
			network.ID,
			"version-1",
			"rge:R1",
			"rge:T1",
		)
		if err != nil {
			t.Fatal(err)
		}

		stop := after.Stops[0]

		if stop.Lat != 49.1 || stop.Lng != 6.1 {
			t.Fatal("expected corrected position")
		}

		if stop.OfficialLat != 49.0 ||
			stop.OfficialLng != 6.0 {
			t.Fatal("official position must remain unchanged")
		}

		if stop.Revision != 1 {
			t.Fatal("expected persisted revision")
		}

		if stop.DepartureSec == nil ||
			*stop.DepartureSec != 28800 {
			t.Fatal("schedule must remain unchanged")
		}

		// Une correction ne doit pas être appliquée
		// automatiquement à une autre version.
		other, err := repo.LoadCircuit(
			ctx,
			network.ID,
			"version-2",
			"rge:R1",
			"rge:T2",
		)
		if err != nil {
			t.Fatal(err)
		}

		if !other.Stops[0].NeedsRebase ||
			other.Stops[0].CanEdit ||
			other.Stops[0].Lat != 49.0 {
			t.Fatal("another version requires reconciliation")
		}

		// Une ancienne révision ne peut pas écraser la nouvelle.
		_, err = repo.SaveCircuitStopPosition(
			ctx,
			network.ID,
			"version-1",
			"rge:R1",
			"rge:T1",
			"rge:S1",
			"admin-test",
			0,
			overrides.Position{
				Lat: 49.2,
				Lon: 6.2,
			},
		)

		if !errors.Is(err, overrides.ErrRevisionConflict) {
			t.Fatalf("expected revision conflict, got %v", err)
		}

		// Un arrêt absent de la course ne peut pas être modifié.
		_, err = repo.SaveCircuitStopPosition(
			ctx,
			network.ID,
			"version-1",
			"rge:R1",
			"rge:T1",
			"unknown-stop",
			"admin-test",
			0,
			overrides.Position{
				Lat: 49.2,
				Lon: 6.2,
			},
		)

		if !errors.Is(err, overrides.ErrStopNotFound) {
			t.Fatalf("expected stop not found, got %v", err)
		}

		// Les versions actives sont protégées.
		if err := tx.Exec(`
			UPDATE feed_versions
			SET active = true
			WHERE id = 'version-2'
		`).Error; err != nil {
			t.Fatal(err)
		}

		_, err = repo.SaveCircuitStopPosition(
			ctx,
			network.ID,
			"version-2",
			"rge:R1",
			"rge:T2",
			"rge:S1",
			"admin-test",
			1,
			overrides.Position{
				Lat: 49.2,
				Lon: 6.2,
			},
		)

		if !errors.Is(err, ErrVersionActive) {
			t.Fatalf("expected active version rejection, got %v", err)
		}

		t.Run("http", func(t *testing.T) {
			testVersionCircuitHTTP(t, tx, repo)
		})

		t.Run("preserve_historical_correction_after_rebase", func(t *testing.T) {
			// Réactivation de l'édition de la version cible
			// uniquement dans les données de test.
			if err := tx.Exec(`
				UPDATE feed_versions
				SET active = false
				WHERE id = 'version-2'
			`).Error; err != nil {
				t.Fatal(err)
			}

			before, err := repo.LoadCircuit(
				ctx,
				network.ID,
				"version-1",
				"rge:R1",
				"rge:T1",
			)
			if err != nil {
				t.Fatal(err)
			}

			original := before.Stops[0]

			if original.Revision == 0 {
				t.Fatal("expected an existing manual correction")
			}

			// Simulation du résultat d'une future réconciliation.
			// On ajoute une révision sans modifier la précédente.
			rebased := models.ManualOverride{
				ID:            id.New(),
				NetworkID:     network.ID,
				EntityKind:    "stop",
				EntityID:      "rge:S1",
				Field:         "position",
				Revision:      original.Revision + 1,
				BaseVersionID: "version-2",
				BaseValue:     `{"lat":49,"lon":6}`,
				DesiredValue:  `{"lat":49.7,"lon":6.7}`,
				RequestedBy:   "admin-test",
			}

			if err := tx.Create(&rebased).Error; err != nil {
				t.Fatal(err)
			}

			// L'ancienne version conserve sa position corrigée.
			historical, err := repo.LoadCircuit(
				ctx,
				network.ID,
				"version-1",
				"rge:R1",
				"rge:T1",
			)
			if err != nil {
				t.Fatal(err)
			}

			oldStop := historical.Stops[0]

			if oldStop.Lat != original.Lat ||
				oldStop.Lng != original.Lng {
				t.Fatal("historical correction must be preserved")
			}

			if oldStop.Revision != original.Revision {
				t.Fatal("historical revision must be preserved")
			}

			if oldStop.CanEdit || !oldStop.NeedsRebase {
				t.Fatal("historical correction must be read-only")
			}

			// La nouvelle version utilise la nouvelle révision.
			current, err := repo.LoadCircuit(
				ctx,
				network.ID,
				"version-2",
				"rge:R1",
				"rge:T2",
			)
			if err != nil {
				t.Fatal(err)
			}

			newStop := current.Stops[0]

			if newStop.Lat != 49.7 || newStop.Lng != 6.7 {
				t.Fatal("expected rebased position")
			}

			if newStop.Revision != rebased.Revision {
				t.Fatal("expected latest revision")
			}

			if !newStop.CanEdit || newStop.NeedsRebase {
				t.Fatal("rebased correction must be editable")
			}

			if newStop.OfficialLat != 49 ||
				newStop.OfficialLng != 6 {
				t.Fatal("official position must remain unchanged")
			}
		})

		t.Run("reconciliation_http", func(t *testing.T) {
			testReconciliationHTTP(
				t,
				tx,
				repo,
				network.ID,
				"version-2",
			)
		})
	})

}
