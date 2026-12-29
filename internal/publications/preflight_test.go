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

	exec(`
        CREATE TABLE networks (
            id varchar(32) PRIMARY KEY
        )
    `)

	exec(`
        INSERT INTO networks VALUES
            ('network-rge'), ('network-casas')
    `)

	exec(`
        CREATE UNIQUE INDEX ux_test_feed_version_scope
        ON feed_versions (network_id, id)
    `)

	migrations := []func(*gorm.DB) error{
		models.MigrateManualOverrides,
		models.MigrateGTFSReconciliation,
		models.MigrateGTFSReconciliationDecisions,
		models.MigrateGTFSReconciliationApplications,
	}

	for _, migrate := range migrations {
		if err := migrate(tx); err != nil {
			t.Fatal(err)
		}
	}

	exec(`
        ALTER TABLE trips
        ADD COLUMN service_id text NOT NULL DEFAULT 'SERVICE1'
    `)

	exec(`
        ALTER TABLE stop_times
        ADD COLUMN arrival_sec integer NOT NULL DEFAULT 0,
        ADD COLUMN departure_sec integer NOT NULL DEFAULT 0
    `)

	exec(`
        ALTER TABLE stop_fracs
        ADD COLUMN arrival_sec integer NOT NULL DEFAULT 0
    `)

	exec(`
        CREATE TABLE calendars (
            id text PRIMARY KEY,
            feed_version_id text NOT NULL,
            service_id text NOT NULL,
            monday boolean NOT NULL,
            tuesday boolean NOT NULL,
            wednesday boolean NOT NULL,
            thursday boolean NOT NULL,
            friday boolean NOT NULL,
            saturday boolean NOT NULL,
            sunday boolean NOT NULL,
            start_date text NOT NULL,
            end_date text NOT NULL
        )
    `)

	exec(`
        CREATE TABLE calendar_dates (
            id text PRIMARY KEY,
            feed_version_id text NOT NULL,
            service_id text NOT NULL,
            date text NOT NULL,
            exception_type integer NOT NULL
        )
    `)

	exec(`
        INSERT INTO calendars VALUES (
            'calendar-1', 'source-1', 'SERVICE1',
            true, true, true, true, true, true, true,
            '20260101', '20261231'
        )
    `)

	exec(`
        ALTER TABLE network_route_assignments
        ADD COLUMN operator_id text NOT NULL DEFAULT 'operator-1',
        ADD COLUMN depot_id text NOT NULL DEFAULT 'depot-1',
        ADD COLUMN revision bigint NOT NULL DEFAULT 1
    `)

	exec(`
        UPDATE network_route_assignments
        SET depot_id = 'depot-2'
        WHERE id = 'assignment-2'
    `)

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

	t.Run("warn_decreasing_source_fractions", func(t *testing.T) {
		exec("UPDATE stop_fracs SET frac = 0.9 WHERE id = 'frac-1'")
		exec("UPDATE stop_fracs SET frac = 0.1 WHERE id = 'frac-2'")

		report := inspect(t, "source-1")
		if !report.ReadyForPreparation || report.Stats.DecreasingStopProjections != 1 {
			t.Fatalf("expected rebuildable source: %+v", report)
		}
		found := false
		for _, issue := range report.Warnings {
			if issue.Code == "decreasing_stop_projections" && issue.Count == 1 {
				found = true
			}
		}
		if !found {
			t.Fatal("missing projection warning")
		}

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

	assertCorrectionBlocker := func(
		t *testing.T,
		report *PreflightReport,
		code string,
	) {
		t.Helper()

		if report.CorrectionChecksPassed {
			t.Fatal("corrections must be blocked")
		}

		for _, issue := range report.Blockers {
			if issue.Code == code && issue.Count > 0 {
				return
			}
		}

		t.Fatalf("missing correction blocker %q", code)
	}

	t.Run("stable_preparation_fingerprint", func(t *testing.T) {
		first := inspect(t, "source-1")
		second := inspect(t, "source-1")

		if !first.ReadyForPreparation ||
			first.PreparationManifest == nil ||
			len(first.PreparationFingerprint) != 64 ||
			first.PreparationFingerprint != second.PreparationFingerprint {
			t.Fatal("preparation fingerprint is not stable")
		}

		if len(first.PreparationManifest.Assignments) != 2 {
			t.Fatal("unexpected assignment snapshot")
		}
	})

	t.Run("assignment_revision_changes_fingerprint", func(t *testing.T) {
		if err := tx.SavePoint("assignment_snapshot").Error; err != nil {
			t.Fatal(err)
		}
		defer tx.RollbackTo("assignment_snapshot")

		before := inspect(t, "source-1")

		exec(`
            UPDATE network_route_assignments
            SET revision = 2
            WHERE id = 'assignment-1'
        `)

		after := inspect(t, "source-1")

		if !after.ReadyForPreparation ||
			before.PreparationFingerprint == after.PreparationFingerprint {
			t.Fatal("assignment revision change not detected")
		}
	})

	t.Run("revocation_changes_fingerprint", func(t *testing.T) {
		if err := tx.SavePoint("revoked_snapshot").Error; err != nil {
			t.Fatal(err)
		}
		defer tx.RollbackTo("revoked_snapshot")

		before := inspect(t, "source-1")

		exec(`
            UPDATE network_route_assignments
            SET revision = 2, revoked_at = now()
            WHERE id = 'assignment-1'
        `)

		after := inspect(t, "source-1")

		if !after.ReadyForPreparation ||
			after.PreparationManifest == nil ||
			len(after.PreparationManifest.Assignments) != 1 ||
			before.PreparationFingerprint == after.PreparationFingerprint {
			t.Fatal("revocation not detected")
		}
	})

	t.Run("correction_revision_changes_fingerprint", func(t *testing.T) {
		if err := tx.SavePoint("correction_snapshot").Error; err != nil {
			t.Fatal(err)
		}
		defer tx.RollbackTo("correction_snapshot")

		before := inspect(t, "source-1")

		exec(`
            INSERT INTO manual_overrides (
                id, network_id, entity_kind, entity_id, field,
                revision, base_version_id,
                base_value, desired_value, requested_by
            )
            VALUES (
                'manifest-correction-1', 'network-rge', 'stop', 'S1',
                'position', 1, 'source-1',
                '{"lat":49.0,"lon":6.7}',
                '{"lat":49.0,"lon":6.7}',
                'admin-1'
            )
        `)

		first := inspect(t, "source-1")

		if !first.ReadyForPreparation ||
			first.PreparationManifest == nil ||
			len(first.PreparationManifest.Corrections) != 1 ||
			first.PreparationFingerprint == before.PreparationFingerprint {
			t.Fatal("new correction not detected")
		}

		exec(`
            INSERT INTO manual_overrides (
                id, network_id, entity_kind, entity_id, field,
                revision, base_version_id,
                base_value, desired_value, requested_by
            )
            VALUES (
                'manifest-correction-2', 'network-rge', 'stop', 'S1',
                'position', 2, 'source-1',
                '{"lat":49.0,"lon":6.7}',
                '{"lat":49.0,"lon":6.7}',
                'admin-1'
            )
        `)

		second := inspect(t, "source-1")

		if !second.ReadyForPreparation ||
			second.PreparationManifest == nil ||
			second.PreparationManifest.Corrections[0].Revision != 2 ||
			first.PreparationFingerprint == second.PreparationFingerprint {
			t.Fatal("correction revision change not detected")
		}
	})

	t.Run("policy_changes_fingerprint", func(t *testing.T) {
		before := inspect(t, "source-1")

		after, err := repo.PreflightWithPolicy(
			ctx, "network-rge", "source-1",
			DistancePolicy{
				WarningAboveM:  40,
				BlockingAboveM: 120,
			},
		)

		if err != nil {
			t.Fatal(err)
		}

		if !after.ReadyForPreparation ||
			before.PreparationFingerprint == after.PreparationFingerprint {
			t.Fatal("distance policy change not detected")
		}
	})

	t.Run("blocked_report_has_no_fingerprint", func(t *testing.T) {
		report := inspect(t, "source-3")

		if report.ReadyForPreparation ||
			report.PreparationFingerprint != "" ||
			report.PreparationManifest != nil {
			t.Fatal("blocked source received preparation fingerprint")
		}
	})

	t.Run("valid_stop_distances", func(t *testing.T) {
		report := inspect(t, "source-1")

		if !report.DistanceEvaluated ||
			!report.DistanceChecksPassed ||
			!report.ReadyForPreparation ||
			report.Distance.Checked != 2 ||
			report.Distance.WarningCount != 0 ||
			report.Distance.BlockingCount != 0 {
			t.Fatalf("unexpected distances: %+v", report.Distance)
		}
	})

	t.Run("distance_warning_and_blocker", func(t *testing.T) {
		exec(`
            UPDATE shapes SET geom = ST_GeomFromText(
                'LINESTRING(6.7 49.0,6.8 49.0)', 4326
            )
            WHERE id = 'shape-1'
        `)

		exec("UPDATE stops SET lat = 49.0 WHERE id = 'stop-2'")
		exec("UPDATE stops SET lat = 49.0009 WHERE id = 'stop-1'")

		report := inspect(t, "source-1")

		if !report.DistanceChecksPassed ||
			report.Distance.WarningCount != 1 ||
			report.Distance.BlockingCount != 0 ||
			len(report.Warnings) != 1 {
			t.Fatalf("unexpected warning: %+v", report)
		}

		exec("UPDATE stops SET lat = 49.002 WHERE id = 'stop-1'")

		report = inspect(t, "source-1")

		if report.DistanceChecksPassed ||
			report.ReadyForPreparation ||
			report.Distance.BlockingCount != 1 {
			t.Fatalf("expected distance blocker: %+v", report)
		}

		exec("UPDATE stops SET lat = 49.0 WHERE id = 'stop-1'")
		exec("UPDATE stops SET lat = 49.1 WHERE id = 'stop-2'")

		exec(`
            UPDATE shapes SET geom = ST_GeomFromText(
                'LINESTRING(6.7 49.0,6.8 49.1)', 4326
            )
            WHERE id = 'shape-1'
        `)
	})

	t.Run("corrected_position_used_for_distance", func(t *testing.T) {
		if err := tx.SavePoint("corrected_distance").Error; err != nil {
			t.Fatal(err)
		}
		defer tx.RollbackTo("corrected_distance")

		exec(`
            INSERT INTO manual_overrides (
                id, network_id, entity_kind, entity_id,
                field, revision, base_version_id,
                base_value, desired_value, requested_by
            )
            VALUES (
                'distance-correction', 'network-rge', 'stop', 'S1',
                'position', 1, 'source-1',
                '{"lat":49.0,"lon":6.7}',
                '{"lat":49.02,"lon":6.7}',
                'admin-1'
            )
        `)

		report := inspect(t, "source-1")

		if !report.CorrectionChecksPassed ||
			report.DistanceChecksPassed ||
			report.Distance.BlockingCount != 1 ||
			report.Distance.CorrectedOccurrences != 1 {
			t.Fatalf("corrected distance not evaluated: %+v", report)
		}

		var lat float64

		if err := tx.Raw(`
            SELECT lat FROM stops WHERE id = 'stop-1'
        `).Scan(&lat).Error; err != nil {
			t.Fatal(err)
		}

		if lat != 49.0 {
			t.Fatal("official coordinates modified")
		}
	})

	t.Run("correction_can_resolve_distance_blocker", func(t *testing.T) {
		if err := tx.SavePoint("corrected_nearby").Error; err != nil {
			t.Fatal(err)
		}
		defer tx.RollbackTo("corrected_nearby")

		exec("UPDATE stops SET lat = 49.02 WHERE id = 'stop-1'")

		exec(`
            INSERT INTO manual_overrides (
                id, network_id, entity_kind, entity_id,
                field, revision, base_version_id,
                base_value, desired_value, requested_by
            )
            VALUES (
                'distance-correction', 'network-rge', 'stop', 'S1',
                'position', 1, 'source-1',
                '{"lat":49.02,"lon":6.7}',
                '{"lat":49.0,"lon":6.7}',
                'admin-1'
            )
        `)

		report := inspect(t, "source-1")

		if !report.CorrectionChecksPassed ||
			!report.DistanceChecksPassed ||
			report.Distance.BlockingCount != 0 {
			t.Fatalf("corrected position rejected: %+v", report)
		}
	})

	t.Run("invalid_distance_policy", func(t *testing.T) {
		_, err := repo.PreflightWithPolicy(
			ctx, "network-rge", "source-1",
			DistancePolicy{
				WarningAboveM:  150,
				BlockingAboveM: 50,
			},
		)

		if !errors.Is(err, ErrInvalidDistancePolicy) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("defer_distance_when_corrections_pending", func(t *testing.T) {
		if err := tx.SavePoint("pending_distance").Error; err != nil {
			t.Fatal(err)
		}
		defer tx.RollbackTo("pending_distance")

		exec(`
            INSERT INTO manual_overrides (
                id, network_id, entity_kind, entity_id,
                field, revision, base_version_id,
                base_value, desired_value, requested_by
            )
            VALUES (
                'pending-correction', 'network-rge', 'stop', 'S1',
                'position', 1, 'source-2',
                '{"lat":49.0,"lon":6.7}',
                '{"lat":49.01,"lon":6.7}',
                'admin-1'
            )
        `)

		report := inspect(t, "source-1")

		if report.CorrectionChecksPassed ||
			report.DistanceEvaluated ||
			report.DistanceChecksPassed ||
			report.ReadyForPreparation {
			t.Fatalf("distance evaluated prematurely: %+v", report)
		}
	})

	t.Run("no_manual_corrections", func(t *testing.T) {
		report := inspect(t, "source-1")

		if report.Corrections.Total != 0 ||
			!report.CorrectionChecksPassed {
			t.Fatalf("unexpected corrections: %+v", report.Corrections)
		}
	})

	t.Run("correction_on_previous_version", func(t *testing.T) {
		exec(`
            INSERT INTO stops VALUES
                ('old-s1', 'source-2', 'S1', 49.0, 6.7),
                ('old-s9', 'source-2', 'S9', 49.2, 6.9)
        `)

		exec(`
            INSERT INTO manual_overrides (
                id, network_id, entity_kind, entity_id,
                field, revision, base_version_id,
                base_value, desired_value, requested_by
            )
            VALUES (
                'correction-1', 'network-rge', 'stop', 'S1',
                'position', 1, 'source-2',
                '{"lat":49.0,"lon":6.7}',
                '{"lat":49.01,"lon":6.7}',
                'admin-1'
            )
        `)

		report := inspect(t, "source-1")

		assertCorrectionBlocker(
			t, report, "corrections_need_reconciliation",
		)

		if report.Corrections.Pending != 1 {
			t.Fatalf("unexpected corrections: %+v", report.Corrections)
		}
	})

	t.Run("latest_revision_on_target", func(t *testing.T) {
		exec(`
            INSERT INTO manual_overrides (
                id, network_id, entity_kind, entity_id,
                field, revision, base_version_id,
                base_value, desired_value, requested_by
            )
            VALUES (
                'correction-2', 'network-rge', 'stop', 'S1',
                'position', 2, 'source-1',
                '{"lat":49.0,"lon":6.7}',
                '{"lat":49.01,"lon":6.7}',
                'admin-1'
            )
        `)

		report := inspect(t, "source-1")

		if !report.CorrectionChecksPassed ||
			report.Corrections.Total != 1 ||
			report.Corrections.Ready != 1 {
			t.Fatalf("unexpected corrections: %+v", report.Corrections)
		}
	})

	t.Run("orphan_requires_applied_decision", func(t *testing.T) {
		exec(`
            INSERT INTO manual_overrides (
                id, network_id, entity_kind, entity_id,
                field, revision, base_version_id,
                base_value, desired_value, requested_by
            )
            VALUES (
                'orphan-1', 'network-rge', 'stop', 'S9',
                'position', 1, 'source-2',
                '{"lat":49.2,"lon":6.9}',
                '{"lat":49.21,"lon":6.9}',
                'admin-1'
            )
        `)

		assertCorrectionBlocker(
			t, inspect(t, "source-1"),
			"corrections_need_reconciliation",
		)

		exec(`
            INSERT INTO gtfs_reconciliation_runs (
                id, network_id, target_version_id, requested_by
            )
            VALUES (
                'run-1', 'network-rge', 'source-1', 'admin-1'
            )
        `)

		exec(`
            INSERT INTO gtfs_reconciliation_items (
                id, run_id, network_id,
                override_id, override_revision, entity_id,
                base_value, desired_value, status
            )
            SELECT
                'item-1', 'run-1', network_id,
                id, revision, entity_id,
                base_value, desired_value, 'orphaned'
            FROM manual_overrides
            WHERE id = 'orphan-1'
        `)

		exec(`
            INSERT INTO gtfs_reconciliation_decisions (
                id, network_id, run_id, item_id,
                revision, action, requested_by
            )
            VALUES (
                'decision-1', 'network-rge', 'run-1', 'item-1',
                1, 'ignore_missing', 'admin-1'
            )
        `)

		assertCorrectionBlocker(
			t, inspect(t, "source-1"),
			"corrections_need_reconciliation",
		)

		exec(`
            INSERT INTO gtfs_reconciliation_applications (
                run_id, network_id, requested_by
            )
            VALUES ('run-1', 'network-rge', 'admin-1')
        `)

		exec(`
            INSERT INTO gtfs_reconciliation_application_items (
                item_id, network_id, run_id, decision_id
            )
            VALUES (
                'item-1', 'network-rge', 'run-1', 'decision-1'
            )
        `)

		report := inspect(t, "source-1")

		if !report.CorrectionChecksPassed ||
			report.Corrections.IgnoredMissing != 1 ||
			report.Corrections.Ready != 1 {
			t.Fatalf("unexpected corrections: %+v", report.Corrections)
		}
	})

	t.Run("orphan_snapshot_records_applied_decision", func(t *testing.T) {
		report := inspect(t, "source-1")

		for _, revision := range report.Corrections.Revisions {
			if revision.OverrideID == "orphan-1" {
				if revision.Disposition != "ignore_missing" ||
					revision.IgnoredDecisionID == nil ||
					*revision.IgnoredDecisionID != "decision-1" {
					t.Fatalf("unexpected orphan snapshot: %+v", revision)
				}

				return
			}
		}

		t.Fatal("ignored correction missing from snapshot")
	})

	t.Run("orphan_reappears", func(t *testing.T) {
		exec(`
            INSERT INTO stops VALUES
                ('new-s9', 'source-1', 'S9', 49.2, 6.9)
        `)

		assertCorrectionBlocker(
			t, inspect(t, "source-1"),
			"corrections_need_reconciliation",
		)

		exec("DELETE FROM stops WHERE id = 'new-s9'")
	})

	t.Run("new_revision_invalidates_previous_decision", func(t *testing.T) {
		exec(`
            INSERT INTO manual_overrides (
                id, network_id, entity_kind, entity_id,
                field, revision, base_version_id,
                base_value, desired_value, requested_by
            )
            VALUES (
                'orphan-2', 'network-rge', 'stop', 'S9',
                'position', 2, 'source-2',
                '{"lat":49.2,"lon":6.9}',
                '{"lat":49.22,"lon":6.9}',
                'admin-1'
            )
        `)

		report := inspect(t, "source-1")

		assertCorrectionBlocker(
			t, report, "corrections_need_reconciliation",
		)

		if report.Corrections.IgnoredMissing != 0 {
			t.Fatal("stale orphan decision accepted")
		}
	})

	t.Run("detect_changed_official_base", func(t *testing.T) {
		exec("UPDATE stops SET lat = 49.001 WHERE id = 'stop-1'")

		report := inspect(t, "source-1")

		assertCorrectionBlocker(
			t, report, "invalid_manual_corrections",
		)

		if report.Corrections.Invalid != 1 {
			t.Fatalf("unexpected corrections: %+v", report.Corrections)
		}

		exec("UPDATE stops SET lat = 49.0 WHERE id = 'stop-1'")
	})

	t.Run("preserve_all_override_revisions", func(t *testing.T) {
		var count int64

		if err := tx.Table("manual_overrides").
			Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		if count != 4 {
			t.Fatalf("expected 4 immutable revisions, got %d", count)
		}
	})

	assertScheduleBlocker := func(
		t *testing.T,
		report *PreflightReport,
		code string,
	) {
		t.Helper()

		if report.ScheduleChecksPassed {
			t.Fatal("schedule must be blocked")
		}

		for _, issue := range report.Blockers {
			if issue.Code == code && issue.Count > 0 {
				return
			}
		}

		t.Fatalf("missing schedule blocker %q", code)
	}

	t.Run("valid_calendar", func(t *testing.T) {
		report := inspect(t, "source-1")

		if !report.ScheduleChecksPassed ||
			report.Schedule.Services != 1 {
			t.Fatalf("unexpected schedule: %+v", report.Schedule)
		}
	})

	t.Run("missing_service_identifier", func(t *testing.T) {
		exec("UPDATE trips SET service_id = '' WHERE id = 'trip-1'")

		assertScheduleBlocker(
			t, inspect(t, "source-1"), "trips_without_service",
		)

		exec("UPDATE trips SET service_id = 'SERVICE1' WHERE id = 'trip-1'")
	})

	t.Run("missing_service_definition", func(t *testing.T) {
		exec("UPDATE trips SET service_id = 'UNKNOWN' WHERE id = 'trip-1'")

		assertScheduleBlocker(
			t, inspect(t, "source-1"), "missing_service_definitions",
		)

		exec("UPDATE trips SET service_id = 'SERVICE1' WHERE id = 'trip-1'")
	})

	t.Run("invalid_calendar_date", func(t *testing.T) {
		exec("UPDATE calendars SET start_date = '20260230'")

		assertScheduleBlocker(
			t, inspect(t, "source-1"), "invalid_calendars",
		)

		exec("UPDATE calendars SET start_date = '20260101'")
	})

	t.Run("service_without_operating_days", func(t *testing.T) {
		exec(`
            UPDATE calendars
            SET start_date = '20261228',
                end_date = '20261228'
        `)

		exec(`
            INSERT INTO calendar_dates VALUES (
                'exception-1', 'source-1', 'SERVICE1',
                '20261228', 2
            )
        `)

		assertScheduleBlocker(
			t, inspect(t, "source-1"), "services_without_operating_days",
		)

		exec("DELETE FROM calendar_dates WHERE id = 'exception-1'")

		exec(`
            UPDATE calendars
            SET start_date = '20260101',
                end_date = '20261231'
        `)
	})

	t.Run("accept_exception_only_service", func(t *testing.T) {
		exec("DELETE FROM calendars WHERE id = 'calendar-1'")

		exec(`
            INSERT INTO calendar_dates VALUES (
                'exception-2', 'source-1', 'SERVICE1',
                '20261228', 1
            )
        `)

		report := inspect(t, "source-1")

		if !report.ScheduleChecksPassed {
			t.Fatalf("unexpected schedule: %+v", report.Schedule)
		}

		exec("DELETE FROM calendar_dates WHERE id = 'exception-2'")

		exec(`
            INSERT INTO calendars VALUES (
                'calendar-1', 'source-1', 'SERVICE1',
                true, true, true, true, true, true, true,
                '20260101', '20261231'
            )
        `)
	})

	t.Run("reject_duplicate_exceptions", func(t *testing.T) {
		exec(`
            INSERT INTO calendar_dates VALUES
                ('exception-3', 'source-1', 'SERVICE1', '20261228', 1),
                ('exception-4', 'source-1', 'SERVICE1', '20261228', 2)
        `)

		assertScheduleBlocker(
			t, inspect(t, "source-1"), "invalid_calendar_exceptions",
		)

		exec(`
            DELETE FROM calendar_dates
            WHERE id IN ('exception-3', 'exception-4')
        `)
	})

	t.Run("valid_overnight_schedule", func(t *testing.T) {
		exec(`
            UPDATE stop_times
            SET arrival_sec = 86000, departure_sec = 86100
            WHERE id = 'time-1'
        `)

		exec(`
            UPDATE stop_times
            SET arrival_sec = 90000, departure_sec = 90100
            WHERE id = 'time-2'
        `)

		exec("UPDATE stop_fracs SET arrival_sec = 86000 WHERE id = 'frac-1'")
		exec("UPDATE stop_fracs SET arrival_sec = 90000 WHERE id = 'frac-2'")

		report := inspect(t, "source-1")

		if !report.ScheduleChecksPassed {
			t.Fatalf("overnight trip rejected: %+v", report.Schedule)
		}
	})

	t.Run("reject_departure_before_arrival", func(t *testing.T) {
		exec("UPDATE stop_times SET departure_sec = 85000 WHERE id = 'time-1'")

		assertScheduleBlocker(
			t, inspect(t, "source-1"), "invalid_stop_times",
		)

		exec("UPDATE stop_times SET departure_sec = 86100 WHERE id = 'time-1'")
	})

	t.Run("reject_decreasing_trip_times", func(t *testing.T) {
		exec(`
            UPDATE stop_times
            SET arrival_sec = 85000, departure_sec = 85100
            WHERE id = 'time-2'
        `)

		assertScheduleBlocker(
			t, inspect(t, "source-1"), "decreasing_trip_times",
		)

		exec(`
            UPDATE stop_times
            SET arrival_sec = 90000, departure_sec = 90100
            WHERE id = 'time-2'
        `)
	})

	t.Run("reject_projection_time_mismatch", func(t *testing.T) {
		exec("UPDATE stop_fracs SET arrival_sec = 89000 WHERE id = 'frac-2'")

		assertScheduleBlocker(
			t, inspect(t, "source-1"), "projection_time_mismatches",
		)

		exec("UPDATE stop_fracs SET arrival_sec = 90000 WHERE id = 'frac-2'")
	})
}
