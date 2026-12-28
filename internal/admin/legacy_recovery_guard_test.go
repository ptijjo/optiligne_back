package admin

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestRecoveryLegacyEditorReadOnly(t *testing.T) {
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
	defer pool.Close()
	var database string
	if err := db.Raw("SELECT current_database()").Scan(&database).Error; err != nil || database != "optiligne_test" {
		t.Fatalf("refusing database %q: %v", database, err)
	}
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	schema := fmt.Sprintf("test_admin_recovery_%d", time.Now().UnixNano())
	for _, q := range []string{
		"CREATE SCHEMA " + schema,
		"SET LOCAL search_path TO " + schema,
		"CREATE TABLE feed_versions (id text PRIMARY KEY, network_id text, active boolean, legacy_retired_at timestamptz)",
		"INSERT INTO feed_versions VALUES ('legacy',NULL,true,now())",
	} {
		if err := tx.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	if id, err := findActiveLegacyID(tx, false); err != nil || id != "legacy" {
		t.Fatalf("legacy read should work: %q, %v", id, err)
	}
	if _, err := findActiveLegacyID(tx, true); !errors.Is(err, ErrLegacyEditorReadOnly) {
		t.Fatalf("expected read-only editor, got %v", err)
	}
}
