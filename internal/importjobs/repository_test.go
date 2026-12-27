package importjobs

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func newTestDB(t *testing.T, sqlMigration bool) *gorm.DB {
	t.Helper()

	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")

	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}

	adminDB, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}

	adminPool, err := adminDB.DB()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		adminPool.Close()
	})

	var databaseName string

	if err := adminDB.Raw(
		"SELECT current_database()",
	).Scan(&databaseName).Error; err != nil {
		t.Fatal(err)
	}

	if databaseName != "optiligne_test" {
		t.Fatal("integration tests require optiligne_test")
	}

	schema := "test_importjobs_" + id.New()

	if err := adminDB.Exec(
		"CREATE SCHEMA " + schema,
	).Error; err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := adminDB.Exec(
			"DROP SCHEMA " + schema + " CASCADE",
		).Error; err != nil {
			t.Error(err)
		}
	})

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}

	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()

	db, err := gorm.Open(
		postgres.Open(u.String()),
		&gorm.Config{},
	)
	if err != nil {
		t.Fatal(err)
	}

	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}

	pool.SetMaxOpenConns(4)

	t.Cleanup(func() {
		pool.Close()
	})

	if err := db.AutoMigrate(
		&models.Network{},
		&models.FeedVersion{},
	); err != nil {
		t.Fatal(err)
	}

	if sqlMigration {
		migration, err := os.ReadFile(
			"../../migrations/0003_gtfs_import_jobs.sql",
		)
		if err != nil {
			t.Fatal(err)
		}

		if err := db.Exec(string(migration)).Error; err != nil {
			t.Fatal(err)
		}
	} else {
		if err := db.AutoMigrate(
			&models.GTFSImportJob{},
		); err != nil {
			t.Fatal(err)
		}
	}

	return db
}

func TestImportJobLifecycle(t *testing.T) {
	for _, migration := range []struct {
		name string
		sql  bool
	}{
		{"gorm", false},
		{"sql", true},
	} {
		t.Run(migration.name, func(t *testing.T) {
			testImportJobLifecycle(t, newTestDB(t, migration.sql))
		})
	}
}

func testImportJobLifecycle(t *testing.T, db *gorm.DB) {
	t.Helper()

	ctx := context.Background()
	repo := NewRepository(db)

	network := models.Network{
		ID:       "network-rge",
		Code:     "rge",
		Name:     "Région Grand Est",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	if err := db.Create(&network).Error; err != nil {
		t.Fatal(err)
	}

	version := models.FeedVersion{
		ID:        "version-rge",
		NetworkID: &network.ID,
		Checksum:  "checksum-rge",
		Active:    false,
	}

	if err := db.Create(&version).Error; err != nil {
		t.Fatal(err)
	}

	job, err := repo.Enqueue(
		ctx,
		"job-1",
		network.ID,
		"admin-1",
		"rge.zip",
		1024,
	)
	if err != nil {
		t.Fatal(err)
	}

	if job.Status != models.ImportPending {
		t.Fatalf("expected pending, got %s", job.Status)
	}

	// Un seul job ouvert par réseau.
	_, err = repo.Enqueue(
		ctx,
		"job-duplicate",
		network.ID,
		"admin-2",
		"rge-new.zip",
		2048,
	)
	if !errors.Is(err, ErrOpenJob) {
		t.Fatalf("expected ErrOpenJob, got %v", err)
	}

	// Deux workers tentent de récupérer le même job.
	type claimResult struct {
		job *models.GTFSImportJob
		err error
	}

	results := make(chan claimResult, 2)
	start := make(chan struct{})

	for i := 0; i < 2; i++ {
		go func() {
			<-start

			claimed, err := repo.Claim(ctx, time.Minute)

			results <- claimResult{
				job: claimed,
				err: err,
			}
		}()
	}

	close(start)

	var claimed *models.GTFSImportJob
	claims := 0

	for i := 0; i < 2; i++ {
		result := <-results

		if result.err != nil {
			t.Fatal(result.err)
		}

		if result.job != nil {
			claimed = result.job
			claims++
		}
	}

	if claims != 1 {
		t.Fatalf("expected exactly one claim, got %d", claims)
	}

	if claimed.Status != models.ImportRunning ||
		claimed.LeaseToken == nil ||
		claimed.Attempts != 1 {
		t.Fatalf("invalid running job: %+v", claimed)
	}

	oldToken := *claimed.LeaseToken

	// Simuler la disparition du worker.
	if err := db.Exec(`
		UPDATE gtfs_import_jobs
		SET lease_until = NOW() - INTERVAL '1 second'
		WHERE id = ?
	`, claimed.ID).Error; err != nil {
		t.Fatal(err)
	}

	recovered, err := repo.Claim(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	if recovered == nil ||
		recovered.LeaseToken == nil ||
		recovered.ID != claimed.ID ||
		recovered.Attempts != 2 {
		t.Fatal("expected recovered job")
	}

	if *recovered.LeaseToken == oldToken {
		t.Fatal("expected new lease token")
	}

	// L'ancien worker ne peut plus finaliser le job.
	err = repo.Succeed(
		ctx,
		claimed.ID,
		oldToken,
		version.ID,
		true,
	)

	if !errors.Is(err, ErrTransitionRejected) {
		t.Fatalf("expected transition rejection, got %v", err)
	}

	// Le nouveau worker termine correctement.
	err = repo.Succeed(
		ctx,
		recovered.ID,
		*recovered.LeaseToken,
		version.ID,
		true,
	)
	if err != nil {
		t.Fatal(err)
	}

	finished, err := repo.FindByID(ctx, recovered.ID)
	if err != nil {
		t.Fatal(err)
	}

	if finished.Status != models.ImportSucceeded ||
		finished.VersionID == nil ||
		*finished.VersionID != version.ID ||
		finished.FinishedAt == nil ||
		finished.LeaseToken != nil ||
		finished.LeaseUntil != nil {
		t.Fatalf("invalid finished job: %+v", finished)
	}

	// La version doit toujours rester inactive.
	if err := db.First(
		&version,
		"id = ?",
		version.ID,
	).Error; err != nil {
		t.Fatal(err)
	}

	if version.Active {
		t.Fatal("import must not publish the GTFS version")
	}

	// Un nouvel import est maintenant autorisé.
	_, err = repo.Enqueue(
		ctx,
		"job-2",
		network.ID,
		"admin-1",
		"rge-broken.zip",
		1024,
	)
	if err != nil {
		t.Fatal(err)
	}

	second, err := repo.Claim(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	if second == nil || second.LeaseToken == nil {
		t.Fatal("expected second job")
	}

	err = repo.Fail(
		ctx,
		second.ID,
		*second.LeaseToken,
		"invalid_archive",
	)
	if err != nil {
		t.Fatal(err)
	}

	failed, err := repo.FindByID(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}

	if failed.Status != models.ImportFailed ||
		failed.ErrorCode != "invalid_archive" ||
		failed.FinishedAt == nil ||
		failed.LeaseToken != nil {
		t.Fatalf("invalid failed job: %+v", failed)
	}

	empty, err := repo.Claim(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	if empty != nil {
		t.Fatal("expected empty queue")
	}

}
