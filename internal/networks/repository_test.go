package networks

import (
	"context"
	"errors"
	"os"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestRepository_Networks(t *testing.T) {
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
		t.Fatalf("unexpected test database: %s", databaseName)
	}

	err = db.Transaction(func(tx *gorm.DB) error {
		queries := []string{
			`CREATE TEMP TABLE networks (
				id TEXT PRIMARY KEY,
				code TEXT NOT NULL,
				name TEXT NOT NULL,
				timezone TEXT NOT NULL,
				enabled BOOLEAN NOT NULL
			) ON COMMIT DROP`,

			`CREATE TEMP TABLE feed_versions (
				id TEXT PRIMARY KEY,
				network_id TEXT,
				feed_version TEXT NOT NULL,
				publisher TEXT NOT NULL DEFAULT '',
				start_date TEXT NOT NULL DEFAULT '',
				end_date TEXT NOT NULL DEFAULT '',
				active BOOLEAN NOT NULL,
				kind TEXT NOT NULL DEFAULT 'official',
				created_at TIMESTAMPTZ NOT NULL
			) ON COMMIT DROP`,

			`INSERT INTO networks VALUES
				('network-rge', 'rge', 'Grand Est', 'Europe/Paris', true),
				('network-casas', 'casas', 'CASAS', 'Europe/Paris', true),
				('network-empty', 'empty', 'Empty', 'Europe/Paris', false)`,

			`INSERT INTO feed_versions
				(id, network_id, feed_version, active, created_at)
			VALUES
				('rge-v1', 'network-rge', '20260101', true, '2026-01-01'),
				('rge-v2', 'network-rge', '20260201', false, '2026-02-01'),
				('casas-v1', 'network-casas', '20260101', false, '2026-01-01'),
				('legacy-v1', NULL, '20250101', true, '2025-01-01')`,
			`UPDATE feed_versions SET kind = 'effective' WHERE id = 'rge-v1'`,
			`UPDATE feed_versions SET kind = 'legacy' WHERE id = 'legacy-v1'`,
		}

		for _, query := range queries {
			if err := tx.Exec(query).Error; err != nil {
				return err
			}
		}

		for _, table := range []string{
			"routes",
			"trips",
			"stops",
			"stop_times",
			"shapes",
		} {
			query := "CREATE TEMP TABLE " + table +
				" (feed_version_id TEXT NOT NULL) ON COMMIT DROP"

			if err := tx.Exec(query).Error; err != nil {
				return err
			}
		}

		data := []string{
			`INSERT INTO routes VALUES
				('rge-v2'), ('rge-v2'), ('casas-v1')`,

			`INSERT INTO trips VALUES
				('rge-v2'), ('rge-v2'), ('rge-v2')`,

			`INSERT INTO stops VALUES
				('rge-v2'), ('rge-v2')`,

			`INSERT INTO stop_times VALUES
				('rge-v2'), ('rge-v2'), ('rge-v2'), ('rge-v2')`,

			`INSERT INTO shapes VALUES ('rge-v2')`,
		}

		for _, query := range data {
			if err := tx.Exec(query).Error; err != nil {
				return err
			}
		}

		repo := NewRepository(tx)
		ctx := context.Background()

		t.Run("list_networks", func(t *testing.T) {
			items, err := repo.List(ctx)
			if err != nil {
				t.Fatal(err)
			}

			if len(items) != 3 {
				t.Fatalf("expected 3 networks, got %d", len(items))
			}

			byCode := make(map[string]NetworkSummary)

			for _, item := range items {
				byCode[item.Code] = item
			}

			rge := byCode["rge"]

			if rge.VersionCount != 2 {
				t.Errorf("expected 2 RGE versions, got %d",
					rge.VersionCount)
			}

			if rge.ActiveVersionID == nil ||
				*rge.ActiveVersionID != "rge-v1" {
				t.Error("unexpected active version")
			}

			if byCode["casas"].ActiveVersionID != nil {
				t.Error("CASAS must not have an active version")
			}

			if byCode["empty"].VersionCount != 0 {
				t.Error("empty network must have no versions")
			}

			if byCode["empty"].Enabled {
				t.Error("empty network must be disabled")
			}
		})

		t.Run("list_versions_and_statistics", func(t *testing.T) {
			versions, err := repo.Versions(ctx, "network-rge")
			if err != nil {
				t.Fatal(err)
			}

			if len(versions) != 2 {
				t.Fatalf("expected 2 versions, got %d", len(versions))
			}

			latest := versions[0]

			if latest.ID != "rge-v2" {
				t.Fatal("latest version must be first")
			}

			if latest.Kind != "official" || versions[1].Kind != "effective" {
				t.Fatalf("unexpected version kinds: %+v", versions)
			}

			if latest.Active {
				t.Error("latest version must be inactive")
			}

			if !versions[1].Active {
				t.Error("previous version must be active")
			}

			if latest.RouteCount != 2 ||
				latest.TripCount != 3 ||
				latest.StopCount != 2 ||
				latest.StopTimeCount != 4 ||
				latest.ShapeCount != 1 {
				t.Errorf("unexpected statistics: %+v", latest)
			}

			if versions[1].RouteCount != 0 {
				t.Error("statistics must be isolated by version")
			}
		})

		t.Run("network_without_versions", func(t *testing.T) {
			versions, err := repo.Versions(ctx, "network-empty")
			if err != nil {
				t.Fatal(err)
			}

			if versions == nil || len(versions) != 0 {
				t.Fatal("expected a non-nil empty slice")
			}
		})

		t.Run("unknown_network", func(t *testing.T) {
			_, err := repo.Versions(ctx, "unknown")

			if !errors.Is(err, ErrNetworkNotFound) {
				t.Fatalf("expected ErrNetworkNotFound, got %v", err)
			}
		})

		return nil
	})

	if err != nil {
		t.Fatal(err)
	}
}
