package publications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestBuildPublication(t *testing.T) {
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
	if err := db.Raw("SELECT current_database()").Scan(&database).Error; err != nil {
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

	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if err := tx.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	count := func(t *testing.T, want int64, query string, args ...any) {
		t.Helper()
		var got int64
		if err := tx.Raw(query, args...).Scan(&got).Error; err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("count = %d, want %d; query: %s", got, want, query)
		}
	}

	schema := fmt.Sprintf("test_publication_build_%d", time.Now().UnixNano())
	exec(t, "CREATE SCHEMA "+schema)
	exec(t, "SET LOCAL search_path TO "+schema+", public")

	// Historical GTFS table definitions, with actual feature migrations.
	// All writes are rolled back; the shared test database is never reset.
	base, err := os.ReadFile("../../migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range strings.Split(string(base), ";") {
		if strings.TrimSpace(statement) != "" {
			exec(t, statement)
		}
	}
	exec(t, `
		CREATE TABLE networks (
			id varchar(32) PRIMARY KEY,
			code varchar(64) NOT NULL UNIQUE,
			name varchar(255) NOT NULL
		)
	`)
	exec(t, "ALTER TABLE feed_versions ADD COLUMN network_id varchar(32)")
	exec(t, "CREATE UNIQUE INDEX ux_build_feed_scope ON feed_versions(network_id,id)")

	for _, migrate := range []func(*gorm.DB) error{
		models.MigrateManualOverrides,
		models.MigrateGTFSReconciliation,
		models.MigrateGTFSReconciliationDecisions,
		models.MigrateGTFSReconciliationApplications,
		models.MigrateNetworkRouteAssignments,
		models.MigrateNetworkRouteAssignmentEvents,
		models.MigrateFeedPublicationProvenance,
		models.MigrateFeedPublicationBuilds,
	} {
		if err := migrate(tx); err != nil {
			t.Fatal(err)
		}
	}

	fixtures := []string{
		`INSERT INTO networks VALUES
			('network-rge','rge','Grand Est'),
			('network-other','other','Other network')`,
		`INSERT INTO feed_versions (id,network_id,checksum,publisher,feed_version,start_date,end_date,active) VALUES
			('legacy',NULL,'legacy-checksum','Legacy','20260101','20260101','20261231',true),
			('source-1','network-rge','source-checksum','Verified publisher','20261201','20261201','20271231',false),
			('source-test','network-rge','test-checksum','Test publisher','20261202','20261201','20271231',false)`,
		`INSERT INTO operators (id,code,name) VALUES ('operator-1','operator','Operator')`,
		`INSERT INTO depots (id,code,operator_id,name) VALUES
			('depot-1','one','operator-1','Depot One'),
			('depot-2','two','operator-1','Depot Two')`,
		`INSERT INTO agencies (id,feed_version_id,agency_id,name,timezone) VALUES
			('agency-1','source-1','A1','Test Agency','Europe/Paris')`,
		`INSERT INTO routes (id,feed_version_id,route_id,agency_id,short_name,long_name,route_type) VALUES
			('route-1','source-1','R1','A1','L1','Assigned line',3),
			('route-2','source-1','R2','A1','L2','Unassigned line',3)`,
		`INSERT INTO trips (id,feed_version_id,trip_id,route_id,service_id,shape_id,headsign,direction_id) VALUES
			('trip-1','source-1','T1','R1','WK','SH1','Destination',0),
			('trip-2','source-1','T2','R2','WK',NULL,'Unassigned',1)`,
		`INSERT INTO stops (id,feed_version_id,stop_id,name,lat,lon) VALUES
			('stop-1','source-1','S1','First stop',49.0,6.702),
			('stop-2','source-1','S2','Second stop',49.0,6.708)`,
		`INSERT INTO shapes (id,feed_version_id,shape_id,geom) VALUES
			('shape-1','source-1','SH1',ST_GeomFromText('LINESTRING(6.7 49,6.71 49)',4326))`,
		`INSERT INTO stop_times (id,feed_version_id,trip_id,stop_id,stop_sequence,arrival_sec,departure_sec,shape_dist) VALUES
			('time-1','source-1','T1','S1',1,90000,90030,100),
			('time-2','source-1','T1','S2',2,90100,90110,500)`,
		`INSERT INTO stop_fracs (id,feed_version_id,trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name) VALUES
			('frac-1','source-1','T1','S1',1,0.2,90000,'First stop'),
			('frac-2','source-1','T1','S2',2,0.8,90100,'Second stop')`,
		`INSERT INTO calendars (id,feed_version_id,service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date) VALUES
			('calendar-1','source-1','WK',true,true,true,true,true,false,false,'20261201','20271231')`,
		`INSERT INTO calendar_dates (id,feed_version_id,service_id,date,exception_type) VALUES
			('exception-1','source-1','WK','20261225',2)`,
		// Decoy in the official feed; only network-scoped assignments should
		// become assignments in the effective version.
		`INSERT INTO route_assignments (id,feed_version_id,operator_id,depot_id,route_id) VALUES
			('legacy-assignment','legacy','operator-1','depot-1','old-route'),
			('source-assignment','source-1','operator-1','depot-1','R2')`,
		`INSERT INTO network_route_assignments (
			id,network_id,route_id,operator_id,depot_id,created_by,created_at,updated_at,revision,revoked_at,revoked_by
		) VALUES
			('assignment-1','network-rge','R1','operator-1','depot-1','admin-1',now(),now(),1,NULL,NULL),
			('assignment-2','network-rge','R1','operator-1','depot-2','admin-1',now(),now(),1,NULL,NULL),
			('assignment-3','network-rge','R2','operator-1','depot-1','admin-1',now(),now(),2,now(),'admin-1'),
			('assignment-4','network-other','R9','operator-1','depot-1','admin-1',now(),now(),1,NULL,NULL)`,
		`INSERT INTO manual_overrides (
			id,network_id,entity_kind,entity_id,field,revision,base_version_id,base_value,desired_value,requested_by
		) VALUES
			('correction-1','network-rge','stop','S1','position',1,'source-1',
			'{"lat":49,"lon":6.702}','{"lat":49,"lon":6.704}','admin-1')`,
		`INSERT INTO network_feed_source_reviews (network_id,feed_version_id,status,reviewed_by,reason) VALUES
			('network-rge','source-1','approved','admin-1','Verified source'),
			('network-rge','source-test','test','admin-1','Synthetic feed')`,
	}
	for _, statement := range fixtures {
		exec(t, statement)
	}

	repo := NewRepository(tx)
	ctx := context.Background()
	policy := DefaultDistancePolicy()

	prepare := func(t *testing.T) BuildInput {
		t.Helper()
		report, err := repo.PreflightWithPolicy(ctx, "network-rge", "source-1", policy)
		if err != nil {
			t.Fatal(err)
		}
		if !report.ReadyForPreparation || len(report.PreparationFingerprint) != 64 {
			t.Fatalf("expected ready source, blockers: %+v", report.Blockers)
		}
		return BuildInput{
			NetworkID:           "network-rge",
			SourceVersionID:     "source-1",
			ExpectedFingerprint: report.PreparationFingerprint,
			RequestedBy:         "admin-1",
		}
	}
	build := func(t *testing.T, in BuildInput) *models.NetworkPublicationBuild {
		t.Helper()
		result, err := repo.BuildPublication(ctx, in, policy)
		if err != nil {
			t.Fatal(err)
		}
		if result == nil || result.EffectiveVersionID == "" {
			t.Fatal("empty build result")
		}
		return result
	}
	tables := []string{
		"agencies", "routes", "trips", "stops", "stop_times",
		"calendars", "calendar_dates", "shapes", "stop_fracs", "route_assignments",
	}
	assertNoBuild := func(t *testing.T) {
		t.Helper()
		count(t, 0, "SELECT COUNT(*) FROM network_publication_builds")
		count(t, 0, "SELECT COUNT(*) FROM feed_versions WHERE kind = 'effective'")
		for _, table := range tables {
			count(t, 0, "SELECT COUNT(*) FROM "+table+
				" WHERE feed_version_id NOT IN ('legacy','source-1','source-test')")
		}
		count(t, 1, "SELECT COUNT(*) FROM feed_versions WHERE id = 'legacy' AND active")
	}
	assertSnapshot := func(t *testing.T, result *models.NetworkPublicationBuild, input BuildInput) {
		t.Helper()
		if result.EffectiveVersionID == input.SourceVersionID ||
			result.NetworkID != input.NetworkID ||
			result.SourceVersionID != input.SourceVersionID ||
			result.Fingerprint != input.ExpectedFingerprint ||
			result.RequestedBy != input.RequestedBy {
			t.Fatalf("unexpected build: %+v", result)
		}
		count(t, 1, `SELECT COUNT(*) FROM feed_versions
			WHERE id = ? AND network_id = 'network-rge' AND kind = 'effective'
			AND source_version_id = 'source-1' AND sealed_at IS NOT NULL AND NOT active
			AND publisher = 'Verified publisher' AND feed_version = '20261201'
			AND checksum = ?`, result.EffectiveVersionID, "effective:"+input.ExpectedFingerprint)

		var persisted models.NetworkPublicationBuild
		if err := tx.Where("effective_version_id = ?", result.EffectiveVersionID).Take(&persisted).Error; err != nil {
			t.Fatal(err)
		}
		var manifest PreparationManifest
		if err := json.Unmarshal([]byte(persisted.Manifest), &manifest); err != nil {
			t.Fatal(err)
		}
		digest, err := manifest.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		if digest != input.ExpectedFingerprint || len(manifest.Assignments) != 2 || len(manifest.Corrections) != 1 {
			t.Fatalf("unexpected stored manifest: %+v", manifest)
		}
	}

	// Each case leaves the common fixture unchanged, even if an assertion fails.
	caseNumber := 0
	run := func(name string, fn func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			caseNumber++
			savepoint := fmt.Sprintf("build_case_%d", caseNumber)
			if err := tx.SavePoint(savepoint).Error; err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := tx.RollbackTo(savepoint).Error; err != nil {
					t.Error(err)
				}
			}()
			fn(t)
		})
	}

	// Validate the fixture before exercising the new method.
	prepare(t)

	run("build_effective_version_and_copy_official_data", func(t *testing.T) {
		input := prepare(t)
		result := build(t, input)
		assertSnapshot(t, result, input)
		expected := []int64{1, 2, 2, 2, 2, 1, 1, 1, 2, 2}
		for i, table := range tables {
			count(t, expected[i], "SELECT COUNT(*) FROM "+table+" WHERE feed_version_id = ?", result.EffectiveVersionID)
			// Every internal row ID must differ from the source row IDs.
			count(t, 0, "SELECT COUNT(*) FROM "+table+" e JOIN "+table+" s ON s.id=e.id "+
				"WHERE e.feed_version_id=? AND s.feed_version_id='source-1'", result.EffectiveVersionID)
		}
		count(t, 1, `SELECT COUNT(*) FROM trips WHERE feed_version_id=? AND trip_id='T2' AND route_id='R2'`, result.EffectiveVersionID)
		count(t, 1, `SELECT COUNT(*) FROM stop_times WHERE feed_version_id=? AND trip_id='T1'
			AND stop_sequence=1 AND arrival_sec=90000 AND departure_sec=90030 AND shape_dist=100`, result.EffectiveVersionID)
		count(t, 1, `SELECT COUNT(*) FROM shapes e JOIN shapes s
			ON s.feed_version_id='source-1' AND s.shape_id=e.shape_id
			WHERE e.feed_version_id=? AND ST_Equals(e.geom,s.geom)`, result.EffectiveVersionID)
	})

	run("apply_corrections_and_recompute_projections", func(t *testing.T) {
		result := build(t, prepare(t))
		count(t, 1, `SELECT COUNT(*) FROM stops WHERE feed_version_id=? AND stop_id='S1' AND lat=49 AND lon=6.704`, result.EffectiveVersionID)
		var frac float64
		if err := tx.Raw(`SELECT frac FROM stop_fracs
			WHERE feed_version_id=? AND trip_id='T1' AND stop_sequence=1`, result.EffectiveVersionID).Scan(&frac).Error; err != nil {
			t.Fatal(err)
		}
		if math.Abs(frac-0.4) > 1e-8 {
			t.Fatalf("recomputed fraction = %v; want 0.4", frac)
		}
		count(t, 1, `SELECT COUNT(*) FROM stop_fracs WHERE feed_version_id=? AND trip_id='T1'
			AND stop_sequence=1 AND arrival_sec=90000 AND stop_name='First stop'`, result.EffectiveVersionID)
		count(t, 1, `SELECT COUNT(*) FROM stops WHERE feed_version_id='source-1' AND stop_id='S1' AND lon=6.702`)
		count(t, 1, `SELECT COUNT(*) FROM stop_fracs WHERE feed_version_id='source-1' AND stop_id='S1' AND frac=0.2`)
		count(t, 1, "SELECT COUNT(*) FROM manual_overrides")
	})

	run("materialize_assignments_and_preserve_legacy", func(t *testing.T) {
		result := build(t, prepare(t))
		count(t, 2, `SELECT COUNT(*) FROM route_assignments WHERE feed_version_id=?
			AND route_id='R1' AND operator_id='operator-1' AND depot_id IN ('depot-1','depot-2')`, result.EffectiveVersionID)
		count(t, 0, `SELECT COUNT(*) FROM route_assignments WHERE feed_version_id=? AND route_id IN ('R2','R9')`, result.EffectiveVersionID)
		count(t, 1, "SELECT COUNT(*) FROM route_assignments WHERE feed_version_id='source-1' AND route_id='R2'")
		count(t, 1, "SELECT COUNT(*) FROM route_assignments WHERE feed_version_id='legacy' AND route_id='old-route'")
		count(t, 4, "SELECT COUNT(*) FROM network_route_assignments")
		count(t, 1, "SELECT COUNT(*) FROM feed_versions WHERE active")
		count(t, 1, "SELECT COUNT(*) FROM feed_versions WHERE id='legacy' AND active")
	})

	run("reject_invalid_input", func(t *testing.T) {
		input := prepare(t)
		input.ExpectedFingerprint = "invalid"
		out, err := repo.BuildPublication(ctx, input, policy)
		if !errors.Is(err, ErrInvalidBuild) || out != nil {
			t.Fatalf("expected invalid build, got %v / %v", out, err)
		}
		assertNoBuild(t)
	})

	run("reject_stale_fingerprint", func(t *testing.T) {
		input := prepare(t)
		exec(t, "UPDATE network_route_assignments SET revision=2 WHERE id='assignment-1'")
		out, err := repo.BuildPublication(ctx, input, policy)
		if !errors.Is(err, ErrPreparationStale) || out != nil {
			t.Fatalf("expected stale fingerprint, got %v / %v", out, err)
		}
		assertNoBuild(t)
	})

	run("reject_blocked_source", func(t *testing.T) {
		input := prepare(t)
		input.SourceVersionID = "source-test"
		out, err := repo.BuildPublication(ctx, input, policy)
		if !errors.Is(err, ErrPreparationBlocked) || out != nil {
			t.Fatalf("expected blocked source, got %v / %v", out, err)
		}
		assertNoBuild(t)
	})

	run("retry_is_idempotent", func(t *testing.T) {
		input := prepare(t)
		first := build(t, input)
		second := build(t, input)
		if first.EffectiveVersionID != second.EffectiveVersionID {
			t.Fatal("duplicate builds on retry")
		}
		count(t, 1, "SELECT COUNT(*) FROM network_publication_builds")
		count(t, 1, "SELECT COUNT(*) FROM feed_versions WHERE kind='effective'")
	})

	run("new_snapshot_preserves_previous_build", func(t *testing.T) {
		input := prepare(t)
		first := build(t, input)
		exec(t, `INSERT INTO manual_overrides (
			id,network_id,entity_kind,entity_id,field,revision,base_version_id,base_value,desired_value,requested_by
		) VALUES ('correction-2','network-rge','stop','S1','position',2,'source-1',
			'{"lat":49,"lon":6.702}','{"lat":49,"lon":6.705}','admin-1')`)
		if _, err := repo.BuildPublication(ctx, input, policy); !errors.Is(err, ErrPreparationStale) {
			t.Fatalf("old fingerprint must not be reused: %v", err)
		}
		second := build(t, prepare(t))
		if first.EffectiveVersionID == second.EffectiveVersionID {
			t.Fatal("new revision reused old version")
		}
		count(t, 2, "SELECT COUNT(*) FROM network_publication_builds")
		count(t, 1, "SELECT COUNT(*) FROM stops WHERE feed_version_id=? AND stop_id='S1' AND lon=6.704", first.EffectiveVersionID)
		count(t, 1, "SELECT COUNT(*) FROM stops WHERE feed_version_id=? AND stop_id='S1' AND lon=6.705", second.EffectiveVersionID)
	})

	run("rollback_invalid_projections", func(t *testing.T) {
		exec(t, `INSERT INTO manual_overrides (
			id,network_id,entity_kind,entity_id,field,revision,base_version_id,base_value,desired_value,requested_by
		) VALUES ('correction-2','network-rge','stop','S1','position',2,'source-1',
			'{"lat":49,"lon":6.702}','{"lat":49,"lon":6.709}','admin-1')`)
		// Both stops are on the shape, but correction moves S1 after S2.
		input := prepare(t)
		out, err := repo.BuildPublication(ctx, input, policy)
		if !errors.Is(err, ErrEffectiveValidationFailed) || out != nil {
			t.Fatalf("expected final geometry validation failure, got %v / %v", out, err)
		}
		if !strings.Contains(err.Error(), "decreasing_stop_projections") {
			t.Fatalf("missing geometry blocker: %v", err)
		}
		assertNoBuild(t)
	})

	run("rollback_when_projection_insert_fails", func(t *testing.T) {
		exec(t, `ALTER TABLE stop_fracs ADD CONSTRAINT test_reject_effective_fracs
			CHECK (feed_version_id = 'source-1')`)
		input := prepare(t)
		out, err := repo.BuildPublication(ctx, input, policy)
		if err == nil || out != nil || !strings.Contains(err.Error(), "test_reject_effective_fracs") {
			t.Fatalf("expected injected constraint failure, got %v / %v", out, err)
		}
		assertNoBuild(t)
	})

	assertNoBuild(t)
}
