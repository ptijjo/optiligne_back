package admin_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/ptijjo/optiligne_back/internal/admin"
	"github.com/ptijjo/optiligne_back/internal/admin/dto"
	"github.com/ptijjo/optiligne_back/internal/gtfs"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func legacyEditorFixture(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	var name string
	if err := db.Raw("SELECT current_database()").Scan(&name).Error; err != nil || name != "optiligne_test" {
		t.Fatalf("refusing non-test database %q: %v", name, err)
	}
	var postgis bool
	if err := db.Raw("SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'postgis')").Scan(&postgis).Error; err != nil || !postgis {
		t.Fatalf("PostGIS required in test database: %v", err)
	}
	schema := "legacy_editor_" + id.New()
	for _, c := range schema {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789_", c) {
			t.Fatal("invalid schema identifier")
		}
	}
	if err := db.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["search_path"] = schema + ",public"
	conn := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = conn.Close() })
	scoped, err := gorm.Open(postgres.New(postgres.Config{Conn: conn}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE TABLE feed_versions (id text PRIMARY KEY, network_id text, active boolean NOT NULL, feed_version text)`,
		`CREATE TABLE operators (id text PRIMARY KEY, code text)`,
		`CREATE TABLE depots (id text PRIMARY KEY, operator_id text, code text)`,
		`CREATE TABLE routes (id text PRIMARY KEY, feed_version_id text, route_id text, agency_id text, short_name text, long_name text, route_type integer)`,
		`CREATE TABLE trips (id text PRIMARY KEY, feed_version_id text, trip_id text, route_id text, service_id text, shape_id text, headsign text, direction_id integer)`,
		`CREATE TABLE stops (id text PRIMARY KEY, feed_version_id text, stop_id text, name text, lat double precision, lon double precision)`,
		`CREATE TABLE shapes (id text PRIMARY KEY, feed_version_id text, shape_id text, geom geometry(LineString,4326))`,
		`CREATE TABLE stop_times (id text PRIMARY KEY, feed_version_id text, trip_id text, stop_id text, stop_sequence integer, arrival_sec integer, departure_sec integer, shape_dist double precision)`,
		`CREATE TABLE stop_fracs (id text PRIMARY KEY, feed_version_id text, trip_id text, stop_id text, stop_sequence integer, frac double precision, arrival_sec integer, stop_name text)`,
		`CREATE TABLE route_assignments (id text PRIMARY KEY, feed_version_id text, route_id text, operator_id text, depot_id text)`,
		`CREATE TABLE calendars (id text PRIMARY KEY, feed_version_id text, service_id text, monday boolean, tuesday boolean, wednesday boolean, thursday boolean, friday boolean, saturday boolean, sunday boolean, start_date text, end_date text)`,
		`INSERT INTO feed_versions VALUES ('legacy',NULL,true,'legacy'), ('retired',NULL,false,'retired'), ('official','network-rge',false,'official'), ('effective','network-rge',true,'effective'), ('unsealed','network-casas',false,'unsealed')`,
		`INSERT INTO operators VALUES ('op','transavold')`,
		`INSERT INTO depots VALUES ('depot','op','fluo57')`,
		`INSERT INTO routes SELECT id||'-r',id,'R1','AG1','R1','Route '||id,712 FROM feed_versions`,
		`INSERT INTO trips SELECT id||'-t',id,'T1','R1','SVC','SH1','Destination',0 FROM feed_versions`,
		`INSERT INTO stops SELECT id||'-s1',id,'S1','Stop '||id,49.0,6.7 FROM feed_versions`,
		`INSERT INTO stops SELECT id||'-s2',id,'S2','Second '||id,49.1,6.8 FROM feed_versions`,
		`INSERT INTO shapes SELECT id||'-sh',id,'SH1',ST_GeomFromText('LINESTRING(6.7 49.0,6.8 49.1)',4326) FROM feed_versions`,
		`INSERT INTO stop_times SELECT id||'-st1',id,'T1','S1',1,25200,25200,0 FROM feed_versions`,
		`INSERT INTO stop_times SELECT id||'-st2',id,'T1','S2',2,25800,25800,0 FROM feed_versions`,
		`INSERT INTO stop_fracs SELECT id||'-f1',id,'T1','S1',1,0,25200,'Stop' FROM feed_versions`,
		`INSERT INTO stop_fracs SELECT id||'-f2',id,'T1','S2',2,1,25800,'Second' FROM feed_versions`,
		`INSERT INTO route_assignments SELECT id||'-a',id,'R1','op','depot' FROM feed_versions`,
	}
	for _, stmt := range statements {
		if err := scoped.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	return scoped
}

// Use the public error code string so the tests compile against the previous
// implementation for the RED run.
func expectLegacyReadOnly(t *testing.T, err error) {
	t.Helper()
	if err == nil || err.Error() != "legacy_editor_read_only" {
		t.Errorf("expected legacy_editor_read_only, got %v", err)
	}
}

func TestLegacyEditorProtection(t *testing.T) {
	db := legacyEditorFixture(t)
	ctx := context.Background()
	run := func(name string, fn func(*testing.T, *gorm.DB, *admin.Repository)) {
		t.Run(name, func(t *testing.T) {
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			defer tx.Rollback()
			fn(t, tx, admin.NewRepository(tx))
		})
	}
	run("read_only_legacy_even_with_active_effective", func(t *testing.T, _ *gorm.DB, repo *admin.Repository) {
		draft, err := repo.LoadDraft(ctx, "transavold", "fluo57", "R1", "T1")
		if err != nil || draft == nil || draft.FeedID != "legacy" {
			t.Fatalf("unexpected draft: %+v %v", draft, err)
		}
		hits, err := repo.SearchStops(ctx, "Stop", 20)
		if err != nil || len(hits) != 1 || hits[0].Name != "Stop legacy" {
			t.Errorf("unexpected stops: %+v %v", hits, err)
		}
		scope, err := repo.ResolveScope(ctx, "transavold", "fluo57")
		if err != nil || scope == nil || scope.FeedID != "legacy" {
			t.Errorf("unexpected scope: %+v %v", scope, err)
		}
	})
	run("reject_all_direct_writers_outside_legacy", func(t *testing.T, _ *gorm.DB, repo *admin.Repository) {
		pts := []gtfs.ShapePoint{{Lon: 6.7, Lat: 49}, {Lon: 6.8, Lat: 49.1}}
		for _, feed := range []string{"official", "effective", "unsealed", "retired", "unknown"} {
			t.Run(feed, func(t *testing.T) {
				// Stop on first failure in a RED run, avoiding subsequent writes.
				checks := []struct {
					name string
					call func() error
				}{
					{"route type", func() error { return repo.UpdateRouteType(ctx, feed, "R1", 713) }},
					{"stop", func() error { return repo.UpdateStop(ctx, feed, "S1", 49.01, 6.71) }},
					{"upsert stop", func() error {
						return repo.UpsertStop(ctx, feed, dto.EditorStop{StopID: "S1", Name: "changed", Lat: 49, Lng: 6.7})
					}},
					{"shape", func() error { return repo.UpdateShape(ctx, feed, "SH1", pts) }},
					{"times", func() error {
						return repo.ReplaceTripStopTimes(ctx, feed, "T1", []dto.TimedStop{{StopID: "S1", StopSequence: 1, ArrivalSec: 25200, DepartureSec: 25200}})
					}},
					{"rebuild fracs", func() error { return repo.RebuildFracsForTrips(ctx, feed, []string{"T1"}) }},
					{"recompute fracs", func() error { return repo.RecomputeFracs(ctx, feed, []string{"SH1"}) }},
					{"create route", func() error {
						return repo.CreateRoute(ctx, admin.CreateRouteInput{FeedID: feed, RouteID: "NEW", ShapePoints: pts, Trips: []admin.TripInput{{TripID: "NEW-T"}}})
					}},
				}
				for _, check := range checks {
					if err := check.call(); err == nil || err.Error() != "legacy_editor_read_only" {
						t.Fatalf("%s: expected legacy_editor_read_only, got %v", check.name, err)
					}
				}
			})
		}
	})
	run("reject_direct_reads_outside_legacy", func(t *testing.T, _ *gorm.DB, repo *admin.Repository) {
		_, err := repo.ListSiblingShapeIDs(ctx, "effective", "R1", "T1")
		expectLegacyReadOnly(t, err)
		_, err = repo.ListSiblingTripIDs(ctx, "official", "R1", "T1")
		expectLegacyReadOnly(t, err)
		_, err = repo.ListTripStopTimes(ctx, "retired", "T1")
		expectLegacyReadOnly(t, err)
	})
	run("legacy_edit_preserved", func(t *testing.T, tx *gorm.DB, repo *admin.Repository) {
		if err := repo.UpdateRouteType(ctx, "legacy", "R1", 713); err != nil {
			t.Fatal(err)
		}
		svc := admin.NewService(repo, nil, nil, nil, "")
		out, err := svc.PatchStop(ctx, "transavold", "fluo57", "R1", "S1", 49.01, 6.71)
		if err != nil || out == nil || out.FeedID != "legacy" || out.Stops[0].Lat != 49.01 {
			t.Fatalf("legacy edit failed: %+v %v", out, err)
		}
		var changed int64
		if err := tx.Raw("SELECT COUNT(*) FROM stops WHERE feed_version_id <> 'legacy' AND stop_id = 'S1' AND lat <> 49.0").Scan(&changed).Error; err != nil || changed != 0 {
			t.Fatalf("other versions changed: %d %v", changed, err)
		}
	})
	run("no_active_legacy", func(t *testing.T, tx *gorm.DB, repo *admin.Repository) {
		if err := tx.Exec("UPDATE feed_versions SET active=false WHERE id='legacy'").Error; err != nil {
			t.Fatal(err)
		}
		_, err := repo.LoadDraft(ctx, "transavold", "fluo57", "R1", "T1")
		expectLegacyReadOnly(t, err)
		_, err = repo.SearchStops(ctx, "Stop", 20)
		expectLegacyReadOnly(t, err)
		_, err = repo.ResolveScope(ctx, "transavold", "fluo57")
		expectLegacyReadOnly(t, err)
		files := &fakeFiles{}
		svc := admin.NewService(repo, nil, files, nil, "")
		_, err = svc.PatchRouteType(ctx, "transavold", "fluo57", "R1", 713)
		expectLegacyReadOnly(t, err)
		if files.routes != 0 {
			t.Error("legacy files modified after cutover")
		}
	})
	run("ambiguous_legacy_rejected", func(t *testing.T, tx *gorm.DB, repo *admin.Repository) {
		if err := tx.Exec("UPDATE feed_versions SET active=true WHERE id='retired'").Error; err != nil {
			t.Fatal(err)
		}
		_, err := repo.LoadDraft(ctx, "transavold", "fluo57", "R1", "T1")
		expectLegacyReadOnly(t, err)
		expectLegacyReadOnly(t, repo.UpdateRouteType(ctx, "legacy", "R1", 713))
	})
	run("database_rollback_on_file_error", func(t *testing.T, tx *gorm.DB, repo *admin.Repository) {
		files := &fakeFiles{routeErr: errors.New("injected file failure")}
		svc := admin.NewService(repo, nil, files, nil, "")
		_, err := svc.PatchRouteType(ctx, "transavold", "fluo57", "R1", 713)
		// The fault must occur during the file step, not earlier in the repository.
		if !errors.Is(err, admin.ErrGTFSFiles) {
			t.Fatalf("expected file error, got %v", err)
		}
		var kind int
		if err := tx.Raw("SELECT route_type FROM routes WHERE feed_version_id='legacy'").Scan(&kind).Error; err != nil || kind != 712 {
			t.Errorf("database edit not rolled back: %d %v", kind, err)
		}
	})
}

type blockingLegacyFiles struct {
	fakeFiles
	entered chan struct{}
	release chan struct{}
}

func (f *blockingLegacyFiles) UpsertRoute(string, string, string, string, int) error {
	close(f.entered)
	<-f.release
	return nil
}

func TestLegacyEditorCutoverLock(t *testing.T) {
	t.Run("edit_finishes_before_cutover", func(t *testing.T) {
		testLegacyCutoverLock(t, false)
	})
	t.Run("cancelled_request_keeps_lock_until_files_finish", func(t *testing.T) {
		testLegacyCutoverLock(t, true)
	})
}

func testLegacyCutoverLock(t *testing.T, cancelRequest bool) {
	db := legacyEditorFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	editCtx, cancelEdit := context.WithCancel(ctx)
	defer cancelEdit()
	files := &blockingLegacyFiles{entered: make(chan struct{}), release: make(chan struct{})}
	repo := admin.NewRepository(db)
	svc := admin.NewService(repo, nil, files, nil, "")
	done := make(chan error, 1)
	go func() {
		_, err := svc.PatchRouteType(editCtx, "transavold", "fluo57", "R1", 713)
		done <- err
	}()
	released := false
	defer func() {
		if !released {
			close(files.release)
			select {
			case <-done:
			case <-ctx.Done():
				t.Error("editor did not finish")
			}
		}
	}()
	select {
	case <-files.entered:
	case err := <-done:
		released = true
		close(files.release)
		t.Fatalf("editor exited before file synchronization: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if cancelRequest {
		cancelEdit()
	}
	// A second independent transaction cannot obtain the row needed by cutover
	// while the editor is still synchronizing the old GTFS files.
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.Exec("SELECT id FROM feed_versions WHERE id='legacy' FOR UPDATE NOWAIT").Error
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Errorf("cutover acquired row during edit, expected 55P03, got %v", err)
	}
	close(files.release)
	released = true
	select {
	case err := <-done:
		if cancelRequest {
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected request cancellation, got %v", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := db.WithContext(ctx).Exec("UPDATE feed_versions SET active=false WHERE id='legacy'").Error; err != nil {
		t.Fatal(err)
	}
	expectLegacyReadOnly(t, repo.UpdateRouteType(ctx, "legacy", "R1", 204))
	want := 713
	if cancelRequest {
		want = 712
	}
	var kind int
	if err := db.Raw("SELECT route_type FROM routes WHERE feed_version_id='legacy'").Scan(&kind).Error; err != nil || kind != want {
		t.Errorf("retired data changed: %d %v", kind, err)
	}
}
