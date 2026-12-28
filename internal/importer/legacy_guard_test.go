package importer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/ptijjo/optiligne_back/internal/gtfs"
	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func legacyGuardDB(t *testing.T) *gorm.DB {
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
	var publicTables int64
	if err := db.Raw("SELECT COUNT(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'spatial_ref_sys'").Scan(&publicTables).Error; err != nil || publicTables != 0 {
		t.Fatalf("expected isolated test database: %d %v", publicTables, err)
	}
	schema := fmt.Sprintf("legacy_import_guard_%d", time.Now().UnixNano())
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
	if err := models.AutoMigrate(scoped); err != nil {
		t.Fatal(err)
	}
	return scoped
}

func legacyGuardFiles(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	copyTree(t, filepath.Join("..", "..", "test", "fixtures", "gtfs"), dir)
	feed, err := gtfs.ParseDirWithoutShapes(dir)
	if err != nil || len(feed.Routes) == 0 {
		t.Fatalf("invalid fixture: %v", err)
	}
	perim := t.TempDir()
	write(t, perim, "operators.csv", "code,name\ntransavold,Transavold\n")
	write(t, perim, "depots.csv", "code,operator_code,name\nfluo57,transavold,Fluo\n")
	write(t, perim, "assignments.csv", "operator_code,depot_code,ligne\ntransavold,fluo57,"+feed.Routes[0].RouteID+"\n")
	return dir, perim
}

func legacyGuardCreate(t *testing.T, db *gorm.DB, value any) {
	t.Helper()
	if err := db.Create(value).Error; err != nil {
		t.Fatal(err)
	}
}

func legacyGuardCount(t *testing.T, db *gorm.DB, model any, predicate string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := db.Model(model).Where(predicate, args...).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func TestLegacyImportGuard(t *testing.T) {
	db := legacyGuardDB(t)
	ctx := context.Background()
	dir, perim := legacyGuardFiles(t)
	missing := filepath.Join(t.TempDir(), "missing")
	run := func(name string, fn func(*testing.T, *gorm.DB)) {
		t.Run(name, func(t *testing.T) {
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			defer tx.Rollback()
			fn(t, tx)
		})
	}
	run("legacy_bootstrap_and_idempotency", func(t *testing.T, tx *gorm.DB) {
		n, err := Import(ctx, tx, dir, perim)
		if err != nil || n == 0 {
			t.Fatalf("legacy import: %d %v", n, err)
		}
		if again, err := Import(ctx, tx, dir, perim); err != nil || again != n {
			t.Fatalf("legacy retry: %d %v", again, err)
		}
		if got := legacyGuardCount(t, tx, &models.FeedVersion{}, "network_id IS NULL AND active = true"); got != 1 {
			t.Fatalf("expected exactly one legacy version, got %d", got)
		}
		if got, err := Import(ctx, tx, missing, missing); err != nil || got != n {
			t.Fatalf("legacy fallback: %d %v", got, err)
		}
	})
	run("retired_checksum_cannot_be_modified", func(t *testing.T, tx *gorm.DB) {
		if _, err := Import(ctx, tx, dir, perim); err != nil {
			t.Fatal(err)
		}
		var old models.FeedVersion
		if err := tx.Where("active = true").First(&old).Error; err != nil {
			t.Fatal(err)
		}
		if err := tx.Model(&models.FeedVersion{}).Where("id = ?", old.ID).Update("active", false).Error; err != nil {
			t.Fatal(err)
		}
		legacyGuardCreate(t, tx, &models.FeedVersion{ID: "new-legacy", Checksum: "different", Active: true})
		if err := tx.Where("feed_version_id = ?", old.ID).Delete(&models.RouteAssignment{}).Error; err != nil {
			t.Fatal(err)
		}
		_, err := Import(ctx, tx, dir, perim)
		if err == nil || err.Error() != "legacy checksum belongs to an inactive feed" {
			t.Errorf("expected retired checksum refusal, got %v", err)
		}
		if got := legacyGuardCount(t, tx, &models.RouteAssignment{}, "feed_version_id = ?", old.ID); got != 0 {
			t.Errorf("retired version mutated: %d assignments", got)
		}
	})
	run("ambiguous_legacy_rejected", func(t *testing.T, tx *gorm.DB) {
		legacyGuardCreate(t, tx, &models.FeedVersion{ID: "legacy-1", Checksum: "a", Active: true})
		legacyGuardCreate(t, tx, &models.FeedVersion{ID: "legacy-2", Checksum: "b", Active: true})
		legacyGuardCreate(t, tx, &models.Operator{ID: "op", Code: "transavold", Name: "Transavold"})
		legacyGuardCreate(t, tx, &models.Depot{ID: "dep", OperatorID: "op", Code: "fluo57", Name: "Fluo"})
		_, err := Import(ctx, tx, missing, missing)
		if err == nil || err.Error() != "ambiguous active legacy feed" {
			t.Errorf("expected ambiguity refusal, got %v", err)
		}
	})
	run("fallback_rolls_back_partial_assignments", func(t *testing.T, tx *gorm.DB) {
		legacyGuardCreate(t, tx, &models.FeedVersion{ID: "legacy", Checksum: "fallback", Active: true})
		legacyGuardCreate(t, tx, &models.Operator{ID: "op", Code: "transavold", Name: "Transavold"})
		legacyGuardCreate(t, tx, &models.Depot{ID: "dep", OperatorID: "op", Code: "fluo57", Name: "Fluo"})
		for _, routeID := range []string{"R1", "R2"} {
			legacyGuardCreate(t, tx, &models.Route{ID: routeID, FeedVersionID: "legacy", RouteID: routeID})
		}
		// On the second insert, force a real SQL failure. The first insert
		// must be rolled back by Import's transaction/savepoint.
		if err := tx.Exec(`
			CREATE FUNCTION test_reject_second_assignment() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF EXISTS (SELECT 1 FROM route_assignments WHERE feed_version_id=NEW.feed_version_id) THEN
					RAISE EXCEPTION 'injected second assignment failure';
				END IF;
				RETURN NEW;
			END $$;
		`).Error; err != nil {
			t.Fatal(err)
		}
		if err := tx.Exec(`CREATE TRIGGER test_reject_second_assignment BEFORE INSERT ON route_assignments FOR EACH ROW EXECUTE FUNCTION test_reject_second_assignment()`).Error; err != nil {
			t.Fatal(err)
		}
		// In GREEN Import has its own savepoint, so the outer transaction
		// remains usable after the injected SQL failure.
		if _, err := Import(ctx, tx, missing, missing); err == nil {
			t.Fatal("expected assignment failure")
		}
		if got := legacyGuardCount(t, tx, &models.RouteAssignment{}, "feed_version_id = ?", "legacy"); got != 0 {
			t.Errorf("partial assignments persisted: %d", got)
		}
	})
}

func TestLegacyImportConcurrentFirstNetwork(t *testing.T) {
	db := legacyGuardDB(t)
	dir, _ := legacyGuardFiles(t)
	missing := filepath.Join(t.TempDir(), "missing")
	legacyGuardCreate(t, db, &models.Network{ID: "network-rge", Code: "rge", Name: "RGE", Timezone: "Europe/Paris", Enabled: true})
	legacyGuardCreate(t, db, &models.FeedVersion{ID: "legacy", Checksum: "legacy", Active: true})
	legacyGuardCreate(t, db, &models.Operator{ID: "op", Code: "transavold", Name: "Transavold"})
	legacyGuardCreate(t, db, &models.Depot{ID: "dep", OperatorID: "op", Code: "fluo57", Name: "Fluo"})
	legacyGuardCreate(t, db, &models.Route{ID: "legacy-route", FeedVersionID: "legacy", RouteID: "R1"})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	holder := db.WithContext(ctx).Begin()
	if holder.Error != nil {
		t.Fatal(holder.Error)
	}
	defer holder.Rollback()
	first, err := ImportNetwork(ctx, holder, "network-rge", dir)
	if err != nil || !first.Created {
		t.Fatalf("first network import: %+v %v", first, err)
	}
	var holderPID int
	if err := holder.Raw("SELECT pg_backend_pid()").Scan(&holderPID).Error; err != nil {
		t.Fatal(err)
	}

	pid := make(chan int, 1)
	type outcome struct {
		n   int
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		var n int
		err := db.WithContext(ctx).Connection(func(conn *gorm.DB) error {
			var workerPID int
			if err := conn.Raw("SELECT pg_backend_pid()").Scan(&workerPID).Error; err != nil {
				return err
			}
			pid <- workerPID
			var err error
			n, err = Import(ctx, conn, missing, missing)
			return err
		})
		done <- outcome{n, err}
	}()
	var workerPID int
	select {
	case workerPID = <-pid:
	case res := <-done:
		t.Fatalf("worker could not start: %v", res.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for {
		select {
		case res := <-done:
			t.Fatalf("legacy import bypassed uncommitted network import: %+v", res)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		default:
		}
		var blocked bool
		if err := db.WithContext(ctx).Raw("SELECT ? = ANY(pg_blocking_pids(?))", holderPID, workerPID).Scan(&blocked).Error; err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := holder.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if res.err != nil || res.n != 1 {
			t.Fatalf("legacy import should skip after lock: %+v", res)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got := legacyGuardCount(t, db, &models.RouteAssignment{}, "feed_version_id = ?", "legacy"); got != 0 {
		t.Fatalf("legacy assignments modified after network import: %d", got)
	}
	if got := legacyGuardCount(t, db, &models.FeedVersion{}, "network_id IS NOT NULL AND active = true"); got != 0 {
		t.Fatalf("network version activated unexpectedly: %d", got)
	}
}
