package publications

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestOperationalPreflight(t *testing.T) {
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

	var database string

	if err := db.Raw("SELECT current_database()").
		Scan(&database).Error; err != nil {
		t.Fatal(err)
	}

	if database != "optiligne_test" {
		t.Fatalf("refusing database %q", database)
	}

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	exec := func(query string) {
		t.Helper()
		if err := tx.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}

	schema := fmt.Sprintf(
		"test_preflight_%d",
		time.Now().UnixNano(),
	)

	exec("CREATE SCHEMA " + schema)
	exec("SET LOCAL search_path TO " + schema + ", public")

	statements := []string{
		`CREATE TABLE feed_versions (
            id varchar(32) PRIMARY KEY,
            network_id varchar(32),
            checksum varchar(128) NOT NULL,
            active boolean NOT NULL DEFAULT false
        )`,
		`CREATE TABLE routes (
            id text PRIMARY KEY,
            feed_version_id text NOT NULL,
            route_id text NOT NULL
        )`,
		`CREATE TABLE trips (
            id text PRIMARY KEY,
            feed_version_id text NOT NULL,
            trip_id text NOT NULL,
            route_id text NOT NULL,
            shape_id text
        )`,
		`CREATE TABLE shapes (
            id text PRIMARY KEY,
            feed_version_id text NOT NULL,
            shape_id text NOT NULL,
            geom geometry(LineString, 4326)
        )`,
		`CREATE TABLE stops (
            id text PRIMARY KEY,
            feed_version_id text NOT NULL,
            stop_id text NOT NULL,
            lat double precision,
            lon double precision
        )`,
		`CREATE TABLE stop_times (
            id text PRIMARY KEY,
            feed_version_id text NOT NULL,
            trip_id text NOT NULL,
            stop_id text NOT NULL,
            stop_sequence integer NOT NULL
        )`,
		`CREATE TABLE stop_fracs (
            id text PRIMARY KEY,
            feed_version_id text NOT NULL,
            trip_id text NOT NULL,
            stop_id text NOT NULL,
            stop_sequence integer NOT NULL,
            frac double precision
        )`,
		`CREATE TABLE network_route_assignments (
            id text PRIMARY KEY,
            network_id text NOT NULL,
            route_id text NOT NULL,
            revoked_at timestamptz
        )`,
		`INSERT INTO feed_versions (id, network_id, checksum)
        VALUES
            ('source-1', 'network-rge', 'checksum-1'),
            ('source-2', 'network-rge', 'checksum-2'),
            ('source-3', 'network-rge', 'checksum-3')`,
		`INSERT INTO routes VALUES
            ('route-1', 'source-1', 'R1'),
            ('route-2', 'source-1', 'R2')`,
		`INSERT INTO trips VALUES
            ('trip-1', 'source-1', 'T1', 'R1', 'SH1'),
            ('trip-2', 'source-1', 'T2', 'R2', NULL)`,
		`INSERT INTO shapes VALUES (
            'shape-1', 'source-1', 'SH1',
            ST_GeomFromText(
                'LINESTRING(6.7 49.0,6.8 49.1)', 4326
            )
        )`,
		`INSERT INTO stops VALUES
            ('stop-1', 'source-1', 'S1', 49.0, 6.7),
            ('stop-2', 'source-1', 'S2', 49.1, 6.8)`,
		`INSERT INTO stop_times VALUES
            ('time-1', 'source-1', 'T1', 'S1', 1),
            ('time-2', 'source-1', 'T1', 'S2', 2)`,
		`INSERT INTO stop_fracs VALUES
            ('frac-1', 'source-1', 'T1', 'S1', 1, 0),
            ('frac-2', 'source-1', 'T1', 'S2', 2, 1)`,
		`INSERT INTO network_route_assignments VALUES
            ('assignment-1', 'network-rge', 'R1', NULL),
            ('assignment-2', 'network-rge', 'R1', NULL),
            ('assignment-3', 'network-rge', 'R2', now()),
            ('assignment-4', 'network-casas', 'R9', NULL)`,
	}

	for _, statement := range statements {
		exec(statement)
	}

	if err := models.MigrateFeedPublicationProvenance(tx); err != nil {
		t.Fatal(err)
	}

	exec(`
        INSERT INTO network_feed_source_reviews (
            network_id, feed_version_id,
            status, reviewed_by, reason
        )
        VALUES
            ('network-rge', 'source-1',
             'approved', 'admin-1', 'Verified archive'),
            ('network-rge', 'source-3',
             'test', 'admin-1', 'Synthetic archive')
    `)

	repo := NewRepository(tx)
	ctx := context.Background()

	inspect := func(t *testing.T, versionID string) *PreflightReport {
		t.Helper()

		report, err := repo.Preflight(
			ctx, "network-rge", versionID,
		)

		if err != nil {
			t.Fatal(err)
		}

		return report
	}

	assertBlocker := func(
		t *testing.T,
		report *PreflightReport,
		code string,
	) {
		t.Helper()

		if report.OperationalChecksPassed {
			t.Fatal("report must be blocked")
		}

		for _, issue := range report.Blockers {
			if issue.Code == code && issue.Count > 0 {
				return
			}
		}

		t.Fatalf("missing blocker %q: %+v", code, report.Blockers)
	}

	t.Run("healthy_assigned_routes", func(t *testing.T) {
		report := inspect(t, "source-1")

		if !report.OperationalChecksPassed ||
			len(report.Blockers) != 0 ||
			report.Stats.TotalRoutes != 2 ||
			report.Stats.Assignments != 2 ||
			report.Stats.AssignedRoutes != 1 ||
			report.Stats.AssignedTrips != 1 {
			t.Fatalf("unexpected report: %+v", report)
		}
	})

	t.Run("reject_unverified_source", func(t *testing.T) {
		assertBlocker(
			t, inspect(t, "source-2"), "source_unverified",
		)
	})

	t.Run("reject_test_source", func(t *testing.T) {
		assertBlocker(
			t, inspect(t, "source-3"), "source_is_test",
		)
	})

	t.Run("reject_cross_network", func(t *testing.T) {
		_, err := repo.Preflight(
			ctx, "network-casas", "source-1",
		)

		if !errors.Is(err, ErrSourceNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("block_missing_assigned_route", func(t *testing.T) {
		exec(`
            INSERT INTO network_route_assignments
            VALUES ('missing-1', 'network-rge', 'R9', NULL)
        `)

		assertBlocker(
			t, inspect(t, "source-1"), "assigned_routes_missing",
		)

		exec(`
            DELETE FROM network_route_assignments
            WHERE id = 'missing-1'
        `)
	})

	t.Run("block_route_without_trips", func(t *testing.T) {
		exec(`
            INSERT INTO routes
            VALUES ('route-3', 'source-1', 'R3')
        `)

		exec(`
            INSERT INTO network_route_assignments
            VALUES ('empty-1', 'network-rge', 'R3', NULL)
        `)

		assertBlocker(
			t, inspect(t, "source-1"), "assigned_routes_without_trips",
		)

		exec(`
            DELETE FROM network_route_assignments
            WHERE id = 'empty-1'
        `)
		exec("DELETE FROM routes WHERE id = 'route-3'")
	})

	t.Run("block_missing_shape", func(t *testing.T) {
		exec("UPDATE trips SET shape_id = NULL WHERE id = 'trip-1'")

		assertBlocker(
			t, inspect(t, "source-1"), "invalid_trip_shapes",
		)

		exec("UPDATE trips SET shape_id = 'SH1' WHERE id = 'trip-1'")
	})

	t.Run("block_zero_length_shape", func(t *testing.T) {
		exec(`
            UPDATE shapes SET geom = ST_GeomFromText(
                'LINESTRING(6.7 49.0,6.7 49.0)', 4326
            )
            WHERE id = 'shape-1'
        `)

		assertBlocker(
			t, inspect(t, "source-1"), "invalid_trip_shapes",
		)

		exec(`
            UPDATE shapes SET geom = ST_GeomFromText(
                'LINESTRING(6.7 49.0,6.8 49.1)', 4326
            )
            WHERE id = 'shape-1'
        `)
	})

	t.Run("block_trip_with_insufficient_stops", func(t *testing.T) {
		exec("DELETE FROM stop_times WHERE id = 'time-2'")

		report := inspect(t, "source-1")

		assertBlocker(t, report, "trips_with_insufficient_stops")
		assertBlocker(t, report, "extra_stop_projections")

		exec(`
            INSERT INTO stop_times VALUES
                ('time-2', 'source-1', 'T1', 'S2', 2)
        `)
	})

	t.Run("block_missing_stop", func(t *testing.T) {
		exec("DELETE FROM stops WHERE id = 'stop-2'")

		assertBlocker(
			t, inspect(t, "source-1"), "missing_stops",
		)

		exec(`
            INSERT INTO stops VALUES
                ('stop-2', 'source-1', 'S2', 49.1, 6.8)
        `)
	})

	t.Run("block_invalid_coordinates", func(t *testing.T) {
		exec("UPDATE stops SET lat = 91 WHERE id = 'stop-2'")

		assertBlocker(
			t, inspect(t, "source-1"), "invalid_stop_positions",
		)

		exec("UPDATE stops SET lat = 49.1 WHERE id = 'stop-2'")
	})

	t.Run("block_missing_projection", func(t *testing.T) {
		exec("DELETE FROM stop_fracs WHERE id = 'frac-2'")

		assertBlocker(
			t, inspect(t, "source-1"), "invalid_stop_projections",
		)

		exec(`
            INSERT INTO stop_fracs VALUES
                ('frac-2', 'source-1', 'T1', 'S2', 2, 1)
        `)
	})

	t.Run("block_mismatched_projection", func(t *testing.T) {
		exec("UPDATE stop_fracs SET stop_id = 'S1' WHERE id = 'frac-2'")

		assertBlocker(
			t, inspect(t, "source-1"), "invalid_stop_projections",
		)

		exec("UPDATE stop_fracs SET stop_id = 'S2' WHERE id = 'frac-2'")
	})

	t.Run("block_decreasing_fractions", func(t *testing.T) {
		exec("UPDATE stop_fracs SET frac = 0.9 WHERE id = 'frac-1'")
		exec("UPDATE stop_fracs SET frac = 0.1 WHERE id = 'frac-2'")

		assertBlocker(
			t, inspect(t, "source-1"), "decreasing_stop_projections",
		)

		exec("UPDATE stop_fracs SET frac = 0 WHERE id = 'frac-1'")
		exec("UPDATE stop_fracs SET frac = 1 WHERE id = 'frac-2'")
	})

	t.Run("block_network_without_assignments", func(t *testing.T) {
		exec(`
            UPDATE network_route_assignments
            SET revoked_at = now()
            WHERE network_id = 'network-rge'
              AND revoked_at IS NULL
        `)

		assertBlocker(
			t, inspect(t, "source-1"), "no_assignments",
		)

		exec(`
            UPDATE network_route_assignments
            SET revoked_at = NULL
            WHERE id IN ('assignment-1', 'assignment-2')
        `)
	})

	t.Run("preserve_healthy_source", func(t *testing.T) {
		report := inspect(t, "source-1")

		if report.Source.Active ||
			!report.OperationalChecksPassed {
			t.Fatalf("unexpected final report: %+v", report)
		}
	})
}
