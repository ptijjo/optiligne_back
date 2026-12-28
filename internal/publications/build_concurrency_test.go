package publications

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// Unlike the sequential integration test, the fixture here is committed.
// Each test owns a unique schema and independent database connections.
func openPublicationConcurrencyFixture(t *testing.T, forActivation ...bool) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}

	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	base, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	basePool, err := base.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := basePool.Close(); err != nil {
			t.Error(err)
		}
	})

	var database string
	if err := base.Raw("SELECT current_database()").Scan(&database).Error; err != nil {
		t.Fatal(err)
	}
	if database != "optiligne_test" {
		t.Fatalf("refusing database %q", database)
	}
	// Never create a database-wide extension from a committed test fixture.
	var postgisInstalled bool
	if err := base.Raw(`
		SELECT EXISTS (
			SELECT 1 FROM pg_extension e
			JOIN pg_namespace n ON n.oid = e.extnamespace
			WHERE e.extname = 'postgis' AND n.nspname = 'public'
		)
	`).Scan(&postgisInstalled).Error; err != nil {
		t.Fatal(err)
	}
	if !postgisInstalled {
		t.Fatal("PostGIS must already be installed in public of optiligne_test")
	}
	schema := fmt.Sprintf("test_publication_race_%d", time.Now().UnixNano())

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		// The identifier is generated locally, never supplied by a caller.
		if err := base.WithContext(ctx).Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error; err != nil {
			t.Errorf("cleanup %s: %v", schema, err)
		}
	})

	tx := base.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	if err := tx.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec("SET LOCAL search_path TO " + schema + ", public").Error; err != nil {
		t.Fatal(err)
	}
	setupPublicationBuildFixture(t, tx, forActivation...)
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}

	// All connections from this dedicated pool start in the unique schema.
	// No session search_path is left behind in the application's pool.
	if config.RuntimeParams == nil {
		config.RuntimeParams = make(map[string]string)
	}
	config.RuntimeParams["search_path"] = schema + ",public"
	pool := stdlib.OpenDB(*config)
	pool.SetMaxOpenConns(8)
	pool.SetMaxIdleConns(8)
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	})
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var currentSchema string
	if err := db.Raw("SELECT current_schema()").Scan(&currentSchema).Error; err != nil {
		t.Fatal(err)
	}
	if currentSchema != schema {
		t.Fatalf("incorrect fixture schema %q", currentSchema)
	}
	return db
}

func publicationRaceInput(t *testing.T, ctx context.Context, db *gorm.DB) BuildInput {
	t.Helper()
	report, err := NewRepository(db).Preflight(ctx, "network-rge", "source-1")
	if err != nil {
		t.Fatal(err)
	}
	if !report.ReadyForPreparation || len(report.PreparationFingerprint) != 64 {
		t.Fatalf("fixture not ready: %+v", report.Blockers)
	}
	return BuildInput{
		NetworkID:           "network-rge",
		SourceVersionID:     "source-1",
		ExpectedFingerprint: report.PreparationFingerprint,
		RequestedBy:         "admin-1",
	}
}

func publicationRaceCount(t *testing.T, db *gorm.DB, want int64, query string, args ...any) {
	t.Helper()
	var got int64
	if err := db.Raw(query, args...).Scan(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("count = %d, want %d; query: %s", got, want, query)
	}
}

type publicationBlockedWorker struct {
	pid  int
	done <-chan error
}

// A worker pins a separate connection but starts its own real transaction
// inside BuildPublication. pg_blocking_pids proves it actually waited for
// a PostgreSQL lock instead of merely relying on timing or a sleep.
func startPublicationBlockedWorker(
	t *testing.T, ctx context.Context, db *gorm.DB,
	fn func(*gorm.DB) error,
) publicationBlockedWorker {
	t.Helper()
	pids := make(chan int, 1)
	done := make(chan error, 1)
	go func() {
		err := db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
			var pid int
			if err := conn.Raw("SELECT pg_backend_pid()").Scan(&pid).Error; err != nil {
				return err
			}
			pids <- pid
			return fn(conn)
		})
		done <- err
	}()

	var pid int
	select {
	case pid = <-pids:
	case err := <-done:
		t.Fatalf("worker stopped before acquiring a connection: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		if err := db.WithContext(ctx).Raw(
			"SELECT cardinality(pg_blocking_pids(?)) > 0", pid,
		).Scan(&blocked).Error; err != nil {
			t.Fatal(err)
		}
		if blocked {
			return publicationBlockedWorker{pid: pid, done: done}
		}
		select {
		case err := <-done:
			t.Fatalf("worker %d finished without waiting for a PostgreSQL lock: %v", pid, err)
		case <-ctx.Done():
			t.Fatalf("worker %d never blocked: %v", pid, ctx.Err())
		case <-ticker.C:
		}
	}
}

func waitPublicationWorker(t *testing.T, ctx context.Context, worker publicationBlockedWorker) error {
	t.Helper()
	select {
	case err := <-worker.done:
		return err
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return ctx.Err()
	}
}

func TestPublicationConcurrency(t *testing.T) {
	t.Run("concurrent_build_same_fingerprint", func(t *testing.T) {
		db := openPublicationConcurrencyFixture(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		input := publicationRaceInput(t, ctx, db)

		holder := db.WithContext(ctx).Begin()
		if holder.Error != nil {
			t.Fatal(holder.Error)
		}
		defer holder.Rollback()
		if err := lockNetwork(holder, input.NetworkID); err != nil {
			t.Fatal(err)
		}

		var first, second *models.NetworkPublicationBuild
		a := startPublicationBlockedWorker(t, ctx, db, func(conn *gorm.DB) error {
			var err error
			first, err = NewRepository(conn).BuildPublication(ctx, input, DefaultDistancePolicy())
			return err
		})
		b := startPublicationBlockedWorker(t, ctx, db, func(conn *gorm.DB) error {
			var err error
			second, err = NewRepository(conn).BuildPublication(ctx, input, DefaultDistancePolicy())
			return err
		})
		if a.pid == b.pid {
			t.Fatal("workers did not use independent connections")
		}

		if err := holder.Commit().Error; err != nil {
			t.Fatal(err)
		}
		for _, worker := range []publicationBlockedWorker{a, b} {
			if err := waitPublicationWorker(t, ctx, worker); err != nil {
				t.Fatal(err)
			}
		}
		if first == nil || second == nil ||
			first.EffectiveVersionID != second.EffectiveVersionID {
			t.Fatalf("expected same build, got %v and %v", first, second)
		}
		publicationRaceCount(t, db, 1, "SELECT COUNT(*) FROM network_publication_builds")
		publicationRaceCount(t, db, 1, "SELECT COUNT(*) FROM feed_versions WHERE kind='effective' AND sealed_at IS NOT NULL AND NOT active")
		publicationRaceCount(t, db, 2, "SELECT COUNT(*) FROM route_assignments WHERE feed_version_id=?", first.EffectiveVersionID)
		publicationRaceCount(t, db, 2, "SELECT COUNT(*) FROM stop_fracs WHERE feed_version_id=?", first.EffectiveVersionID)
		publicationRaceCount(t, db, 1, "SELECT COUNT(*) FROM feed_versions WHERE id='legacy' AND active")
	})

	t.Run("assignment_revision_committed_while_build_waits", func(t *testing.T) {
		db := openPublicationConcurrencyFixture(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		input := publicationRaceInput(t, ctx, db)

		holder := db.WithContext(ctx).Begin()
		if holder.Error != nil {
			t.Fatal(holder.Error)
		}
		defer holder.Rollback()
		// Exercise the real audited lifecycle writer and its network lock.
		if _, err := assignments.NewRepository(holder).Revoke(
			ctx, input.NetworkID, "assignment-1", "admin-1",
			"Concurrent publication test", 1,
		); err != nil {
			t.Fatal(err)
		}
		worker := startPublicationBlockedWorker(t, ctx, db, func(conn *gorm.DB) error {
			_, err := NewRepository(conn).BuildPublication(ctx, input, DefaultDistancePolicy())
			return err
		})
		if err := holder.Commit().Error; err != nil {
			t.Fatal(err)
		}
		if err := waitPublicationWorker(t, ctx, worker); !errors.Is(err, ErrPreparationStale) {
			t.Fatalf("expected stale preparation, got %v", err)
		}
		publicationRaceCount(t, db, 0, "SELECT COUNT(*) FROM network_publication_builds")
		publicationRaceCount(t, db, 0, "SELECT COUNT(*) FROM feed_versions WHERE kind='effective'")
		if fresh := publicationRaceInput(t, ctx, db); fresh.ExpectedFingerprint == input.ExpectedFingerprint {
			t.Fatal("assignment change did not change fingerprint")
		}
	})

	t.Run("correction_revision_committed_while_build_waits", func(t *testing.T) {
		db := openPublicationConcurrencyFixture(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		input := publicationRaceInput(t, ctx, db)

		holder := db.WithContext(ctx).Begin()
		if holder.Error != nil {
			t.Fatal(holder.Error)
		}
		defer holder.Rollback()
		// The actual append-only correction writer holds the same network lock.
		if _, err := overrides.NewRepository(holder).SaveStopPosition(
			ctx, input.NetworkID, input.SourceVersionID, "S1",
			"admin-1", 1, overrides.Position{Lat: 49, Lon: 6.705},
		); err != nil {
			t.Fatal(err)
		}
		worker := startPublicationBlockedWorker(t, ctx, db, func(conn *gorm.DB) error {
			_, err := NewRepository(conn).BuildPublication(ctx, input, DefaultDistancePolicy())
			return err
		})
		if err := holder.Commit().Error; err != nil {
			t.Fatal(err)
		}
		if err := waitPublicationWorker(t, ctx, worker); !errors.Is(err, ErrPreparationStale) {
			t.Fatalf("expected stale preparation, got %v", err)
		}
		publicationRaceCount(t, db, 0, "SELECT COUNT(*) FROM network_publication_builds")
		publicationRaceCount(t, db, 0, "SELECT COUNT(*) FROM feed_versions WHERE kind='effective'")
		if fresh := publicationRaceInput(t, ctx, db); fresh.ExpectedFingerprint == input.ExpectedFingerprint {
			t.Fatal("correction change did not change fingerprint")
		}
	})

	t.Run("source_sealed_while_data_update_waits", func(t *testing.T) {
		db := openPublicationConcurrencyFixture(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := db.Exec(`
			INSERT INTO feed_versions (id,network_id,checksum,active)
			VALUES ('source-race','network-rge','race-checksum',false)
		`).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`
			INSERT INTO stops (id,feed_version_id,stop_id,name,lat,lon)
			VALUES ('race-stop','source-race','SR1','Original',49,6.7)
		`).Error; err != nil {
			t.Fatal(err)
		}

		holder := db.WithContext(ctx).Begin()
		if holder.Error != nil {
			t.Fatal(holder.Error)
		}
		defer holder.Rollback()
		if _, err := NewRepository(holder).ReviewSource(ctx, SourceReviewInput{
			NetworkID:        "network-rge",
			VersionID:        "source-race",
			ExpectedChecksum: "race-checksum",
			Status:           models.FeedSourceApproved,
			ReviewedBy:       "admin-1",
			Reason:           "Concurrent sealing test",
		}); err != nil {
			t.Fatal(err)
		}

		worker := startPublicationBlockedWorker(t, ctx, db, func(conn *gorm.DB) error {
			return conn.Exec("UPDATE stops SET name='Changed' WHERE id='race-stop'").Error
		})
		if err := holder.Commit().Error; err != nil {
			t.Fatal(err)
		}
		err := waitPublicationWorker(t, ctx, worker)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
			t.Fatalf("expected sealed source SQLSTATE 55000, got %v", err)
		}
		publicationRaceCount(t, db, 1, "SELECT COUNT(*) FROM stops WHERE id='race-stop' AND name='Original'")
		publicationRaceCount(t, db, 1, "SELECT COUNT(*) FROM feed_versions WHERE id='source-race' AND sealed_at IS NOT NULL")
	})
}
