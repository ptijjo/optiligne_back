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

func TestLegacyPublicationRecoveryMigration(t *testing.T) {
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}
	db, err := gorm.Open(postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var database string
	if err := db.Raw("SELECT current_database()").Scan(&database).Error; err != nil || database != "optiligne_test" {
		t.Fatalf("refusing database %q: %v", database, err)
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
	expect := func(t *testing.T, state, query string, args ...any) {
		t.Helper()
		err := tx.Transaction(func(inner *gorm.DB) error { return inner.Exec(query, args...).Error })
		var pg interface{ SQLState() string }
		if !errors.As(err, &pg) || pg.SQLState() != state {
			t.Fatalf("expected SQLSTATE %s, got %v", state, err)
		}
	}
	count := func(t *testing.T, expected int64, query string, args ...any) {
		t.Helper()
		var actual int64
		if err := tx.Raw(query, args...).Scan(&actual).Error; err != nil || actual != expected {
			t.Fatalf("expected %d, got %d: %v (%s)", expected, actual, err, query)
		}
	}

	schema := fmt.Sprintf("test_legacy_recovery_%d", time.Now().UnixNano())
	exec(t, "CREATE SCHEMA "+schema)
	exec(t, "SET LOCAL search_path TO "+schema+", public")
	if err := tx.AutoMigrate(&Network{}, &FeedVersion{}); err != nil {
		t.Fatal(err)
	}
	if err := AutoMigrate(tx); err != nil {
		t.Fatal(err)
	}
	var installed bool
	if err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM pg_attribute
		WHERE attrelid='network_publication_events'::regclass
		AND attname='restored_legacy_version_id' AND NOT attisdropped)`).Scan(&installed).Error; err != nil {
		t.Fatal(err)
	}
	if !installed {
		t.Fatal("legacy recovery migration missing")
	}

	rge, other := "network-rge", "network-other"
	create(t, &Network{ID: rge, Code: "rge", Name: "RGE", Timezone: "Europe/Paris", Enabled: true})
	create(t, &Network{ID: other, Code: "other", Name: "Other", Timezone: "Europe/Paris", Enabled: true})
	create(t, &Operator{ID: "op", Code: "operator", Name: "Operator"})
	create(t, &Depot{ID: "dep", OperatorID: "op", Code: "depot", Name: "Depot"})
	create(t, &FeedVersion{ID: "legacy", Checksum: "legacy", Active: true})
	create(t, &Route{ID: "old-route", FeedVersionID: "legacy", RouteID: "1001", ShortName: "L1", LongName: "Line 1", RouteType: 712})
	create(t, &RouteAssignment{ID: "legacy-assignment", FeedVersionID: "legacy", RouteID: "1001", OperatorID: "op", DepotID: "dep"})
	for _, source := range []struct{ id, network string }{{"source", rge}, {"other-source", other}} {
		n := source.network
		create(t, &FeedVersion{ID: source.id, NetworkID: &n, Checksum: source.id + "-checksum"})
		exec(t, `INSERT INTO network_feed_source_reviews
			(network_id,feed_version_id,status,reviewed_by,reason) VALUES (?,?,'approved','admin','fixture')`,
			n, source.id)
	}

	fp1, fp2, fpOther := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	for _, b := range []struct{ id, network, source, fp, route string }{
		{"first", rge, "source", fp1, "rge:1001"},
		{"second", rge, "source", fp2, "rge:1001"},
		{"other", other, "other-source", fpOther, "other:1001"},
	} {
		exec(t, `INSERT INTO feed_versions (id,network_id,source_version_id,checksum,active)
			VALUES (?,?,?,?,false)`, b.id, b.network, b.source, "effective:"+b.fp)
		create(t, &Route{ID: b.id + "-route", FeedVersionID: b.id, RouteID: b.route, ShortName: "L1", LongName: "Line 1", RouteType: 713})
		create(t, &RouteAssignment{ID: b.id + "-assignment", FeedVersionID: b.id, RouteID: b.route, OperatorID: "op", DepotID: "dep"})
		manifest := fmt.Sprintf(`{"networkId":%q,"sourceVersionId":%q,"sourceChecksum":%q,"algorithmVersion":"v1","assignments":[],"corrections":[]}`, b.network, b.source, b.source+"-checksum")
		create(t, &NetworkPublicationBuild{EffectiveVersionID: b.id, NetworkID: b.network, SourceVersionID: b.source, Fingerprint: b.fp, Manifest: manifest, RequestedBy: "admin"})
	}

	const eventSQL = `INSERT INTO network_publication_events
		(id,network_id,revision,action,previous_version_id,effective_version_id,fingerprint,
		retired_legacy_version_id,restored_legacy_version_id,resumed_legacy_version_id,requested_by,reason)
		VALUES (?,?,?,?,?,?,?,?,?,?,'admin','fixture')`
	active := func(t *testing.T, id string, events int64) {
		t.Helper()
		count(t, 1, "SELECT count(*) FROM feed_versions WHERE active")
		count(t, 1, "SELECT count(*) FROM feed_versions WHERE id=? AND active", id)
		count(t, events, "SELECT count(*) FROM network_publication_events")
	}

	t.Run("restore_requires_first_cutover", func(t *testing.T) {
		expect(t, "55000", eventSQL, "bad", rge, 1, "legacy_restored", nil, "first", fp1, nil, "legacy", nil)
		exec(t, eventSQL, "event-1", rge, 1, "activated", nil, "first", fp1, "legacy", nil, nil)
		active(t, "first", 1)
		expect(t, "55000", eventSQL, "bad", rge, 2, "legacy_restored", "first", "first", fp1, nil, "wrong-legacy", nil)
		expect(t, "55000", eventSQL, "bad", rge, 2, "legacy_restored", "first", "first", fp2, nil, "legacy", nil)
	})
	t.Run("reject_if_another_network_is_active", func(t *testing.T) {
		if err := tx.SavePoint("other_network").Error; err != nil {
			t.Fatal(err)
		}
		exec(t, eventSQL, "other-event", other, 1, "activated", nil, "other", fpOther, nil, nil, nil)
		expect(t, "55000", eventSQL, "bad", rge, 2, "legacy_restored", "first", "first", fp1, nil, "legacy", nil)
		if err := tx.RollbackTo("other_network").Error; err != nil {
			t.Fatal(err)
		}
		active(t, "first", 1)
	})
	t.Run("atomic_emergency_restore", func(t *testing.T) {
		exec(t, "ALTER TABLE feed_versions ADD CONSTRAINT test_recovery_failure CHECK (NOT active OR id<>'legacy')")
		expect(t, "23514", eventSQL, "event-2", rge, 2, "legacy_restored", "first", "first", fp1, nil, "legacy", nil)
		active(t, "first", 1)
		exec(t, "ALTER TABLE feed_versions DROP CONSTRAINT test_recovery_failure")
		exec(t, eventSQL, "event-2", rge, 2, "legacy_restored", "first", "first", fp1, nil, "legacy", nil)
		active(t, "legacy", 2)
		count(t, 1, `SELECT count(*) FROM feed_versions f JOIN network_publication_events e
			ON e.retired_legacy_version_id=f.id WHERE f.id='legacy' AND f.legacy_retired_at=e.created_at`)
	})
	t.Run("recovery_is_read_only_and_blocks_unreviewed_resume", func(t *testing.T) {
		expect(t, "55000", "UPDATE routes SET short_name='wrong' WHERE feed_version_id='legacy'")
		expect(t, "55000", "UPDATE feed_versions SET active=false WHERE id='legacy'")
		expect(t, "55000", "UPDATE feed_versions SET active=true WHERE id='first'")
		expect(t, "55000", eventSQL, "bad", other, 1, "activated", nil, "other", fpOther, "legacy", nil, nil)
		expect(t, "55000", eventSQL, "bad", rge, 3, "activated", "first", "second", fp2, nil, nil, nil)
		active(t, "legacy", 2)
		if err := AutoMigrate(tx); err != nil {
			t.Fatal(err)
		}
		active(t, "legacy", 2)
		expect(t, "55000", "UPDATE routes SET short_name='wrong' WHERE feed_version_id='legacy'")
	})
	t.Run("resume_requires_new_publication_and_preserves_legacy_seal", func(t *testing.T) {
		expect(t, "55000", eventSQL, "bad", rge, 3, "activated", "first", "second", fp2, nil, nil, "wrong-legacy")
		exec(t, eventSQL, "event-3", rge, 3, "activated", "first", "second", fp2, nil, nil, "legacy")
		active(t, "second", 3)
		count(t, 1, `SELECT count(*) FROM feed_versions f JOIN network_publication_events e
			ON e.retired_legacy_version_id=f.id WHERE f.id='legacy' AND f.legacy_retired_at=e.created_at`)
		expect(t, "55000", eventSQL, "bad", rge, 4, "legacy_restored", "second", "second", fp2, nil, "legacy", nil)
		expect(t, "55000", "UPDATE routes SET short_name='wrong' WHERE feed_version_id='legacy'")
	})
	t.Run("normal_effective_rollback_after_recovery", func(t *testing.T) {
		exec(t, eventSQL, "event-4", rge, 4, "rolled_back", "second", "first", fp1, nil, nil, nil)
		active(t, "first", 4)
		exec(t, eventSQL, "other-event", other, 1, "activated", nil, "other", fpOther, nil, nil, nil)
		count(t, 2, "SELECT count(*) FROM feed_versions WHERE active")
		if err := AutoMigrate(tx); err != nil {
			t.Fatal(err)
		}
		count(t, 5, "SELECT count(*) FROM network_publication_events")
		count(t, 2, "SELECT count(*) FROM feed_versions WHERE active")
	})
}
