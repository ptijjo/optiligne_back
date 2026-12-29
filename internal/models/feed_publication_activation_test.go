package models

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestFeedPublicationActivationMigration(t *testing.T) {
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}
	db, err := gorm.Open(postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true}), &gorm.Config{})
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

	tx := db.Begin(&sql.TxOptions{Isolation: sql.LevelReadCommitted})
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
	create := func(t *testing.T, value any) {
		t.Helper()
		if err := tx.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	expectState := func(t *testing.T, expected, query string, args ...any) {
		t.Helper()
		err := tx.Transaction(func(inner *gorm.DB) error {
			return inner.Exec(query, args...).Error
		})
		var state interface{ SQLState() string }
		if err == nil || !errors.As(err, &state) || state.SQLState() != expected {
			t.Fatalf("expected SQLSTATE %s, got %v", expected, err)
		}
	}
	count := func(t *testing.T, expected int64, query string, args ...any) {
		t.Helper()
		var actual int64
		if err := tx.Raw(query, args...).Scan(&actual).Error; err != nil {
			t.Fatal(err)
		}
		if actual != expected {
			t.Fatalf("expected count %d, got %d: %s", expected, actual, query)
		}
	}

	schema := fmt.Sprintf("test_publication_activation_%d", time.Now().UnixNano())
	exec(t, "CREATE SCHEMA "+schema)
	exec(t, "SET LOCAL search_path TO "+schema+", public")
	if err := tx.AutoMigrate(&Network{}, &FeedVersion{}); err != nil {
		t.Fatal(err)
	}
	if err := AutoMigrate(tx); err != nil {
		t.Fatal(err)
	}
	var installed bool
	if err := tx.Raw("SELECT to_regclass(?) IS NOT NULL", schema+".network_publication_events").Scan(&installed).Error; err != nil {
		t.Fatal(err)
	}
	if !installed {
		t.Fatal("publication event table missing (migration 0012)")
	}

	rge := "network-rge"
	other := "network-casas"
	create(t, &Network{ID: rge, Code: "rge", Name: "RGE", Timezone: "Europe/Paris", Enabled: true})
	create(t, &Network{ID: other, Code: "casas", Name: "CASAS", Timezone: "Europe/Paris", Enabled: true})
	create(t, &Operator{ID: "op", Code: "transavold", Name: "Transavold"})
	create(t, &Depot{ID: "dep1", Code: "fluo57", Name: "Fluo 57", OperatorID: "op"})
	create(t, &Depot{ID: "dep2", Code: "casc", Name: "CASC", OperatorID: "op"})

	// Legacy remains mutable while it is the operational feed.
	create(t, &FeedVersion{ID: "legacy", Checksum: "legacy-checksum", Active: true})
	create(t, &Route{ID: "legacy-route", FeedVersionID: "legacy", RouteID: "1001", ShortName: "57S1", LongName: "Line 1", RouteType: 712})
	for _, depot := range []string{"dep1", "dep2"} {
		create(t, &RouteAssignment{ID: "legacy-" + depot, FeedVersionID: "legacy", OperatorID: "op", DepotID: depot, RouteID: "1001"})
	}

	create(t, &FeedVersion{ID: "source", NetworkID: &rge, Checksum: "approved-checksum"})
	create(t, &FeedVersion{ID: "unverified", NetworkID: &rge, Checksum: "unverified-checksum"})
	create(t, &FeedVersion{ID: "test-source", NetworkID: &rge, Checksum: "test-checksum"})
	create(t, &FeedVersion{ID: "other-source", NetworkID: &other, Checksum: "other-checksum"})

	for _, review := range []struct {
		network, source, status string
	}{
		{rge, "source", "approved"},
		{rge, "test-source", "test"},
		{other, "other-source", "approved"},
	} {
		exec(t, `INSERT INTO network_feed_source_reviews
			(network_id,feed_version_id,status,reviewed_by,reason)
			VALUES (?,?,?,'admin','fixture review')`, review.network, review.source, review.status)
	}

	fingerprint1 := strings.Repeat("a", 64)
	fingerprint2 := strings.Repeat("b", 64)
	fingerprintBad := strings.Repeat("c", 64)
	fingerprintOther := strings.Repeat("d", 64)
	fingerprintUnsealed := strings.Repeat("e", 64)

	build := func(version, network, source, checksum, fingerprint, routeID string, depots []string, seal bool) {
		t.Helper()
		exec(t, `INSERT INTO feed_versions
			(id,network_id,source_version_id,checksum,active,created_at,updated_at)
			VALUES (?,?,?,?,false,now(),now())`, version, network, source, "effective:"+fingerprint)
		create(t, &Route{ID: version + "-route", FeedVersionID: version, RouteID: routeID, ShortName: "57S1", LongName: "Line 1", RouteType: 713})
		for _, depot := range depots {
			create(t, &RouteAssignment{ID: version + "-" + depot, FeedVersionID: version, OperatorID: "op", DepotID: depot, RouteID: routeID})
		}
		if seal {
			// Minimal valid structural manifest for this migration test. The
			// publication service will validate its real preparation fingerprint.
			manifest := fmt.Sprintf(`{"networkId":%q,"sourceVersionId":%q,"sourceChecksum":%q,"algorithmVersion":"v1","assignments":[],"corrections":[]}`, network, source, checksum)
			create(t, &NetworkPublicationBuild{
				EffectiveVersionID: version, NetworkID: network, SourceVersionID: source,
				Fingerprint: fingerprint, Manifest: manifest, RequestedBy: "admin",
			})
		}
	}
	build("effective-1", rge, "source", "approved-checksum", fingerprint1, "rge:1001", []string{"dep1", "dep2"}, true)
	build("effective-2", rge, "source", "approved-checksum", fingerprint2, "rge:1001", []string{"dep1", "dep2"}, true)
	build("effective-bad", rge, "source", "approved-checksum", fingerprintBad, "rge:1001", []string{"dep1"}, true)
	build("other-effective", other, "other-source", "other-checksum", fingerprintOther, "casas:1001", []string{"dep1", "dep2"}, true)
	build("unsealed", rge, "source", "approved-checksum", fingerprintUnsealed, "rge:1001", []string{"dep1", "dep2"}, false)

	const eventSQL = `INSERT INTO network_publication_events
		(id,network_id,revision,action,previous_version_id,effective_version_id,fingerprint,retired_legacy_version_id,requested_by,reason)
		VALUES (?,?,?,?,?,?,?,?,'admin','fixture activation')`

	assertActive := func(t *testing.T, id string, events int64) {
		t.Helper()
		count(t, 1, "SELECT count(*) FROM feed_versions WHERE active")
		count(t, 1, "SELECT count(*) FROM feed_versions WHERE active AND id=?", id)
		count(t, events, "SELECT count(*) FROM network_publication_events")
	}

	t.Run("reject_direct_activation", func(t *testing.T) {
		for _, id := range []string{"effective-1", "unsealed", "source", "unverified", "test-source"} {
			expectState(t, "55000", "UPDATE feed_versions SET active=true WHERE id=?", id)
		}
		expectState(t, "55000", "INSERT INTO feed_versions (id,network_id,checksum,active) VALUES ('direct',?,'direct',true)", rge)
		expectState(t, "55000", "UPDATE feed_versions SET active=false WHERE id='legacy'")
		assertActive(t, "legacy", 0)
	})
	t.Run("reject_invalid_event", func(t *testing.T) {
		expectState(t, "55000", eventSQL, "bad-event", rge, 2, "activated", nil, "effective-1", fingerprint1, "legacy")
		expectState(t, "55000", eventSQL, "bad-event", rge, 1, "activated", nil, "effective-1", fingerprint2, "legacy")
		expectState(t, "55000", eventSQL, "bad-event", rge, 1, "activated", nil, "unsealed", fingerprintUnsealed, "legacy")
		expectState(t, "55000", eventSQL, "bad-event", rge, 1, "activated", nil, "other-effective", fingerprintOther, "legacy")
		expectState(t, "55000", eventSQL, "bad-event", rge, 1, "activated", nil, "effective-bad", fingerprintBad, nil)
		expectState(t, "55000", eventSQL, "bad-event", rge, 1, "activated", nil, "effective-1", fingerprint1, "wrong-legacy")
		assertActive(t, "legacy", 0)
	})
	t.Run("reject_incomplete_legacy_coverage", func(t *testing.T) {
		expectState(t, "55000", eventSQL, "bad-event", rge, 1, "activated", nil, "effective-bad", fingerprintBad, "legacy")
		expectState(t, "55000", eventSQL, "bad-event", other, 1, "activated", nil, "other-effective", fingerprintOther, "legacy")
		assertActive(t, "legacy", 0)
	})
	t.Run("progressive_networks_coexist_and_migration_is_idempotent", func(t *testing.T) {
		// Isolate this branch of history from the existing global cutover tests.
		const savepoint = "progressive_networks"
		if err := tx.SavePoint(savepoint).Error; err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := tx.RollbackTo(savepoint).Error; err != nil {
				t.Fatal(err)
			}
		}()
		create(t, &Route{ID: "legacy-casas-route", FeedVersionID: "legacy", RouteID: "casas:1001", ShortName: "57S1", LongName: "Line 1", RouteType: 712})
		create(t, &RouteAssignment{ID: "legacy-casas-dep", FeedVersionID: "legacy", OperatorID: "op", DepotID: "dep1", RouteID: "casas:1001"})
		exec(t, eventSQL, "progressive-casas", other, 1, "activated", nil, "other-effective", fingerprintOther, nil)
		count(t, 2, "SELECT count(*) FROM feed_versions WHERE active")
		// An explicit global cutover cannot retire legacy behind another publication.
		expectState(t, "55000", eventSQL, "bad-event", rge, 1, "activated", nil, "effective-1", fingerprint1, "legacy")
		exec(t, eventSQL, "progressive-rge", rge, 1, "activated", nil, "effective-1", fingerprint1, nil)
		count(t, 3, "SELECT count(*) FROM feed_versions WHERE active")
		count(t, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND active AND legacy_retired_at IS NULL")
		count(t, 3, "SELECT count(*) FROM route_assignments WHERE feed_version_id='legacy'")
		if err := AutoMigrate(tx); err != nil {
			t.Fatal(err)
		}
		count(t, 3, "SELECT count(*) FROM feed_versions WHERE active")
		count(t, 2, "SELECT count(*) FROM network_publication_events")
	})
	t.Run("first_cutover_is_atomic", func(t *testing.T) {
		// Force the final target update to fail, after legacy retirement.
		exec(t, `ALTER TABLE feed_versions ADD CONSTRAINT test_reject_activation
			CHECK (NOT active OR id <> 'effective-1')`)
		expectState(t, "23514", eventSQL, "event-1", rge, 1, "activated", nil, "effective-1", fingerprint1, "legacy")
		count(t, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND legacy_retired_at IS NULL")
		assertActive(t, "legacy", 0)
		exec(t, "ALTER TABLE feed_versions DROP CONSTRAINT test_reject_activation")

		exec(t, eventSQL, "event-1", rge, 1, "activated", nil, "effective-1", fingerprint1, "legacy")
		assertActive(t, "effective-1", 1)
		count(t, 1, `SELECT count(*) FROM feed_versions f
			JOIN network_publication_events e ON e.retired_legacy_version_id=f.id
			WHERE f.id='legacy' AND NOT f.active AND f.legacy_retired_at=e.created_at
			AND e.revision=1 AND e.previous_version_id IS NULL`)
		count(t, 2, "SELECT count(*) FROM route_assignments WHERE feed_version_id='legacy'")
	})
	t.Run("preserve_retired_legacy_and_audit", func(t *testing.T) {
		expectState(t, "55000", "UPDATE feed_versions SET active=true WHERE id='legacy'")
		expectState(t, "55000", "UPDATE feed_versions SET legacy_retired_at=NULL WHERE id='legacy'")
		expectState(t, "55000", "UPDATE feed_versions SET checksum='changed' WHERE id='legacy'")
		expectState(t, "55000", "UPDATE routes SET short_name='changed' WHERE feed_version_id='legacy'")
		expectState(t, "55000", "DELETE FROM route_assignments WHERE feed_version_id='legacy'")
		expectState(t, "55000", "INSERT INTO routes(id,feed_version_id,route_id) VALUES ('new-route','legacy','new')")
		expectState(t, "55000", "INSERT INTO feed_versions(id,checksum,active) VALUES ('new-legacy','new-legacy',true)")
		expectState(t, "55000", "UPDATE network_publication_events SET reason='changed' WHERE id='event-1'")
		expectState(t, "55000", "DELETE FROM network_publication_events WHERE id='event-1'")
		expectState(t, "55000", "TRUNCATE network_publication_events")
		expectState(t, "55000", "TRUNCATE routes")
		expectState(t, "55000", "UPDATE feed_versions SET active=false WHERE id='effective-1'")
		expectState(t, "55000", "UPDATE routes SET short_name='changed' WHERE feed_version_id='effective-1'")
		assertActive(t, "effective-1", 1)
	})
	t.Run("switch_and_rollback_only_to_previous_publication", func(t *testing.T) {
		expectState(t, "55000", eventSQL, "bad-event", rge, 2, "rolled_back", "effective-1", "effective-2", fingerprint2, nil)
		expectState(t, "55000", eventSQL, "bad-event", rge, 2, "activated", nil, "effective-2", fingerprint2, nil)
		exec(t, eventSQL, "event-2", rge, 2, "activated", "effective-1", "effective-2", fingerprint2, nil)
		assertActive(t, "effective-2", 2)
		expectState(t, "55000", eventSQL, "bad-event", rge, 3, "activated", "effective-2", "effective-1", fingerprint1, nil)
		expectState(t, "55000", eventSQL, "bad-event", rge, 2, "rolled_back", "effective-2", "effective-1", fingerprint1, nil)
		exec(t, eventSQL, "event-3", rge, 3, "rolled_back", "effective-2", "effective-1", fingerprint1, nil)
		assertActive(t, "effective-1", 3)
	})
	t.Run("other_network_activation_is_independent", func(t *testing.T) {
		exec(t, eventSQL, "event-other", other, 1, "activated", nil, "other-effective", fingerprintOther, nil)
		count(t, 2, "SELECT count(*) FROM feed_versions WHERE active")
		count(t, 1, "SELECT count(*) FROM feed_versions WHERE active AND id='effective-1'")
		count(t, 1, "SELECT count(*) FROM feed_versions WHERE active AND id='other-effective'")
		count(t, 4, "SELECT count(*) FROM network_publication_events")
	})
	t.Run("migration_restart_keeps_guards", func(t *testing.T) {
		if err := AutoMigrate(tx); err != nil {
			t.Fatal(err)
		}
		count(t, 4, "SELECT count(*) FROM network_publication_events")
		count(t, 2, "SELECT count(*) FROM feed_versions WHERE active")
		expectState(t, "55000", "UPDATE feed_versions SET active=false WHERE id='effective-1'")
		expectState(t, "55000", "UPDATE routes SET short_name='changed' WHERE feed_version_id='legacy'")
		expectState(t, "55000", "UPDATE network_publication_events SET reason='changed'")
	})
}
