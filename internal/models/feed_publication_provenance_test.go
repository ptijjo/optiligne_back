package models

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestFeedPublicationProvenanceMigration(t *testing.T) {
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

	mustExec := func(query string, args ...any) {
		t.Helper()
		if err := tx.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}

	expectSQLState := func(expected, query string) {
		t.Helper()

		err := tx.Transaction(func(inner *gorm.DB) error {
			return inner.Exec(query).Error
		})

		if err == nil {
			t.Fatalf("expected SQLSTATE %s", expected)
		}

		var state interface {
			SQLState() string
		}

		if !errors.As(err, &state) ||
			state.SQLState() != expected {
			t.Fatalf("expected SQLSTATE %s, got %v", expected, err)
		}
	}

	schema := fmt.Sprintf(
		"test_publication_%d",
		time.Now().UnixNano(),
	)

	mustExec("CREATE SCHEMA " + schema)
	mustExec("SET LOCAL search_path TO " + schema)

	mustExec(`
        CREATE TABLE feed_versions (
            id varchar(32) PRIMARY KEY,
            network_id varchar(32),
            active boolean NOT NULL DEFAULT false
        )
    `)

	mustExec(`
        INSERT INTO feed_versions (id, network_id, active)
        VALUES
            ('legacy-1', NULL, true),
            ('official-1', 'network-rge', false),
            ('official-2', 'network-rge', false),
            ('official-3', 'network-rge', false),
            ('official-4', 'network-casas', false)
    `)

	if err := MigrateFeedPublicationProvenance(tx); err != nil {
		t.Fatal(err)
	}

	if err := MigrateFeedPublicationProvenance(tx); err != nil {
		t.Fatalf("migration is not idempotent: %v", err)
	}

	assertKind := func(id, expected string) {
		t.Helper()

		var kind string

		if err := tx.Raw(`
            SELECT kind
            FROM feed_versions
            WHERE id = ?
        `, id).Scan(&kind).Error; err != nil {
			t.Fatal(err)
		}

		if kind != expected {
			t.Fatalf("expected %s, got %s", expected, kind)
		}
	}

	t.Run("classify_existing_versions", func(t *testing.T) {
		assertKind("legacy-1", "legacy")
		assertKind("official-1", "official")

		var active bool

		if err := tx.Raw(`
            SELECT active FROM feed_versions
            WHERE id = 'legacy-1'
        `).Scan(&active).Error; err != nil {
			t.Fatal(err)
		}

		if !active {
			t.Fatal("legacy version was deactivated")
		}

		var reviews int64

		if err := tx.Table("network_feed_source_reviews").
			Count(&reviews).Error; err != nil {
			t.Fatal(err)
		}

		if reviews != 0 {
			t.Fatal("sources must not be approved automatically")
		}
	})

	t.Run("approve_and_mark_test_sources", func(t *testing.T) {
		mustExec(`
            INSERT INTO network_feed_source_reviews (
                network_id, feed_version_id,
                status, reviewed_by, reason
            )
            VALUES
                ('network-rge', 'official-1',
                 'approved', 'admin-1', 'Verified provider archive'),
                ('network-rge', 'official-2',
                 'test', 'admin-1', 'Synthetic test archive')
        `)
	})

	t.Run("allow_approved_source", func(t *testing.T) {
		mustExec(`
            INSERT INTO feed_versions (
                id, network_id, source_version_id
            )
            VALUES (
                'effective-1', 'network-rge', 'official-1'
            )
        `)

		assertKind("effective-1", "effective")
	})

	t.Run("reject_unverified_source", func(t *testing.T) {
		expectSQLState("23503", `
            INSERT INTO feed_versions (
                id, network_id, source_version_id
            )
            VALUES (
                'effective-2', 'network-rge', 'official-3'
            )
        `)
	})

	t.Run("reject_test_source", func(t *testing.T) {
		expectSQLState("23503", `
            INSERT INTO feed_versions (
                id, network_id, source_version_id
            )
            VALUES (
                'effective-3', 'network-rge', 'official-2'
            )
        `)
	})

	t.Run("reject_cross_network_source", func(t *testing.T) {
		expectSQLState("23503", `
            INSERT INTO feed_versions (
                id, network_id, source_version_id
            )
            VALUES (
                'effective-4', 'network-casas', 'official-1'
            )
        `)
	})

	t.Run("reject_effective_source_review", func(t *testing.T) {
		expectSQLState("23503", `
            INSERT INTO network_feed_source_reviews (
                network_id, feed_version_id,
                status, reviewed_by, reason
            )
            VALUES (
                'network-rge', 'effective-1',
                'approved', 'admin-1', 'Invalid review'
            )
        `)
	})

	t.Run("reject_self_reference", func(t *testing.T) {
		expectSQLState("23514", `
            INSERT INTO feed_versions (
                id, network_id, source_version_id
            )
            VALUES (
                'invalid-1', 'network-rge', 'invalid-1'
            )
        `)
	})

	t.Run("reject_legacy_source_reference", func(t *testing.T) {
		expectSQLState("23514", `
            INSERT INTO feed_versions (
                id, network_id, source_version_id
            )
            VALUES (
                'invalid-2', NULL, 'official-1'
            )
        `)
	})

	t.Run("reject_review_without_reason", func(t *testing.T) {
		expectSQLState("23514", `
            INSERT INTO network_feed_source_reviews (
                network_id, feed_version_id,
                status, reviewed_by, reason
            )
            VALUES (
                'network-rge', 'official-3',
                'approved', 'admin-1', '   '
            )
        `)
	})

	t.Run("reject_test_reclassification", func(t *testing.T) {
		expectSQLState("55000", `
            UPDATE network_feed_source_reviews
            SET status = 'approved'
            WHERE feed_version_id = 'official-2'
        `)
	})

	t.Run("reject_review_deletion", func(t *testing.T) {
		expectSQLState("55000", `
            DELETE FROM network_feed_source_reviews
            WHERE feed_version_id = 'official-2'
        `)
	})
}
