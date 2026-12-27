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

func TestFeedPublicationBuildMigration(t *testing.T) {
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

	exec := func(query string, args ...any) {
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

		var state interface {
			SQLState() string
		}

		if err == nil ||
			!errors.As(err, &state) ||
			state.SQLState() != expected {
			t.Fatalf("expected SQLSTATE %s, got %v", expected, err)
		}
	}

	assertSealed := func(id string, expected bool) {
		t.Helper()

		var sealed bool

		if err := tx.Raw(`
            SELECT sealed_at IS NOT NULL
            FROM feed_versions
            WHERE id = ?
        `, id).Scan(&sealed).Error; err != nil {
			t.Fatal(err)
		}

		if sealed != expected {
			t.Fatalf("unexpected seal state for %s", id)
		}
	}

	schema := fmt.Sprintf(
		"test_publication_build_%d",
		time.Now().UnixNano(),
	)

	exec("CREATE SCHEMA " + schema)
	exec("SET LOCAL search_path TO " + schema)

	exec(`
        CREATE TABLE feed_versions (
            id varchar(32) PRIMARY KEY,
            network_id varchar(32),
            checksum varchar(128) NOT NULL,
            publisher varchar(255),
            feed_version varchar(64),
            start_date varchar(8),
            end_date varchar(8),
            active boolean NOT NULL DEFAULT false,
            created_at timestamptz NOT NULL DEFAULT now(),
            updated_at timestamptz NOT NULL DEFAULT now()
        )
    `)

	tables := []string{
		"agencies",
		"routes",
		"trips",
		"stops",
		"stop_times",
		"calendars",
		"calendar_dates",
		"shapes",
		"stop_fracs",
		"route_assignments",
	}

	for _, table := range tables {
		exec(fmt.Sprintf(`
            CREATE TABLE %s (
                id varchar(32) PRIMARY KEY,
                feed_version_id varchar(32) NOT NULL,
                payload integer NOT NULL DEFAULT 0
            )
        `, table))
	}

	exec(`
        INSERT INTO feed_versions (
            id, network_id, checksum, active
        )
        VALUES
            ('legacy-1', NULL, 'legacy-checksum', true),
            ('official-1', 'network-rge', 'checksum-1', false),
            ('official-2', 'network-rge', 'checksum-2', false),
            ('official-3', 'network-rge', 'checksum-3', false)
    `)

	if err := MigrateFeedPublicationProvenance(tx); err != nil {
		t.Fatal(err)
	}

	for _, table := range tables {
		exec(fmt.Sprintf(`
            INSERT INTO %s (id, feed_version_id)
            VALUES ('official-data', 'official-1')
        `, table))
	}

	exec(`
        INSERT INTO network_feed_source_reviews (
            network_id, feed_version_id,
            status, reviewed_by, reason
        )
        VALUES (
            'network-rge', 'official-1',
            'approved', 'admin-1', 'Verified archive'
        )
    `)

	if err := MigrateFeedPublicationBuilds(tx); err != nil {
		t.Fatal(err)
	}

	if err := MigrateFeedPublicationBuilds(tx); err != nil {
		t.Fatalf("migration is not idempotent: %v", err)
	}

	t.Run("seal_existing_reviewed_sources", func(t *testing.T) {
		assertSealed("official-1", true)
		assertSealed("official-2", false)
		assertSealed("legacy-1", false)
	})

	t.Run("seal_new_source_reviews", func(t *testing.T) {
		exec(`
            INSERT INTO network_feed_source_reviews (
                network_id, feed_version_id,
                status, reviewed_by, reason
            )
            VALUES (
                'network-rge', 'official-3',
                'test', 'admin-1', 'Test archive'
            )
        `)

		assertSealed("official-3", true)
	})

	t.Run("preserve_legacy_and_import_workflow", func(t *testing.T) {
		exec(`
            INSERT INTO stops (id, feed_version_id)
            VALUES
                ('legacy-data', 'legacy-1'),
                ('import-data', 'official-2')
        `)

		exec(`
            UPDATE stops SET payload = 2
            WHERE id = 'import-data'
        `)

		exec(`
            DELETE FROM stops
            WHERE id = 'import-data'
        `)
	})

	t.Run("reject_reviewed_source_mutations", func(t *testing.T) {
		for _, table := range tables {
			expectSQLState("55000", fmt.Sprintf(`
                UPDATE %s SET payload = 1
                WHERE id = 'official-data'
            `, table))

			expectSQLState("55000", fmt.Sprintf(`
                DELETE FROM %s WHERE id = 'official-data'
            `, table))

			expectSQLState("55000", fmt.Sprintf(`
                INSERT INTO %s (id, feed_version_id)
                VALUES ('new-data', 'official-1')
            `, table))
		}
	})

	t.Run("reject_cross_version_mutation", func(t *testing.T) {
		expectSQLState("55000", `
            UPDATE stops
            SET feed_version_id = 'official-2'
            WHERE id = 'official-data'
        `)
	})

	t.Run("prepare_effective_version", func(t *testing.T) {
		exec(`
            INSERT INTO feed_versions (
                id, network_id, checksum, source_version_id
            )
            VALUES (
                'effective-1', 'network-rge',
                'effective-checksum', 'official-1'
            )
        `)

		assertSealed("effective-1", false)

		for _, table := range tables {
			exec(fmt.Sprintf(`
                INSERT INTO %s (id, feed_version_id)
                VALUES ('effective-data', 'effective-1')
            `, table))
		}
	})

	t.Run("persist_build_and_seal_version", func(t *testing.T) {
		exec(`
            INSERT INTO network_publication_builds (
                network_id, source_version_id,
                effective_version_id, fingerprint,
                manifest, requested_by
            )
            VALUES (
                'network-rge', 'official-1', 'effective-1',
                repeat('a', 64),
                '{
                    "algorithmVersion":"v1",
                    "networkId":"network-rge",
                    "sourceVersionId":"official-1",
                    "sourceChecksum":"checksum-1",
                    "assignments":[],
                    "corrections":[]
                }',
                'admin-1'
            )
        `)

		assertSealed("effective-1", true)
	})

	t.Run("reject_sealed_effective_mutations", func(t *testing.T) {
		for _, table := range tables {
			expectSQLState("55000", fmt.Sprintf(`
                UPDATE %s SET payload = 1
                WHERE id = 'effective-data'
            `, table))
		}

		expectSQLState("55000", `
            UPDATE feed_versions
            SET checksum = 'changed'
            WHERE id = 'effective-1'
        `)

		expectSQLState("55000", `
            UPDATE feed_versions
            SET sealed_at = NULL
            WHERE id = 'effective-1'
        `)
	})

	t.Run("reject_manifest_mutations", func(t *testing.T) {
		expectSQLState("55000", `
            UPDATE network_publication_builds
            SET fingerprint = repeat('b', 64)
        `)

		expectSQLState("55000", `
            DELETE FROM network_publication_builds
        `)
	})

	t.Run("reject_premature_activation", func(t *testing.T) {
		expectSQLState("55000", `
            UPDATE feed_versions
            SET active = true
            WHERE id = 'effective-1'
        `)

		expectSQLState("55000", `
            UPDATE feed_versions
            SET active = true
            WHERE id = 'official-3'
        `)

		var active bool

		if err := tx.Raw(`
            SELECT active FROM feed_versions
            WHERE id = 'legacy-1'
        `).Scan(&active).Error; err != nil {
			t.Fatal(err)
		}

		if !active {
			t.Fatal("legacy version modified")
		}
	})
}
