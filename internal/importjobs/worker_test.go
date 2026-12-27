package importjobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/gtfs"
	"github.com/ptijjo/optiligne_back/internal/importer"
	"github.com/ptijjo/optiligne_back/internal/models"
)

func TestWorker_Lifecycle(t *testing.T) {
	db := newTestDB(t, false)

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

	t.Run("empty_queue", func(t *testing.T) {
		worker := NewWorker(
			repo,
			func(
				ctx context.Context,
				job models.GTFSImportJob,
			) (importer.NetworkImportResult, error) {
				t.Fatal("processor should not be called")

				return importer.NetworkImportResult{}, nil
			},
		)

		processed, err := worker.RunOnce(ctx)

		if err != nil || processed {
			t.Fatalf(
				"expected empty queue, got %t, %v",
				processed,
				err,
			)
		}
	})

	t.Run("successful_import", func(t *testing.T) {
		job, err := repo.Enqueue(
			ctx,
			"job-success",
			network.ID,
			"admin-test",
			"rge.zip",
			1024,
		)
		if err != nil {
			t.Fatal(err)
		}

		worker := NewWorker(
			repo,
			func(
				ctx context.Context,
				job models.GTFSImportJob,
			) (importer.NetworkImportResult, error) {
				return importer.NetworkImportResult{
					VersionID: version.ID,
					Created:   true,
				}, nil
			},
		)

		processed, err := worker.RunOnce(ctx)

		if err != nil || !processed {
			t.Fatalf(
				"expected successful processing: %t %v",
				processed,
				err,
			)
		}

		out, err := repo.FindByID(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}

		if out.Status != models.ImportSucceeded ||
			out.VersionID == nil ||
			*out.VersionID != version.ID ||
			out.FinishedAt == nil {
			t.Fatalf("unexpected job: %+v", out)
		}

		var current models.FeedVersion

		if err := db.First(
			&current,
			"id = ?",
			version.ID,
		).Error; err != nil {
			t.Fatal(err)
		}

		if current.Active {
			t.Fatal("worker must not publish the version")
		}
	})

	t.Run("failed_import", func(t *testing.T) {
		job, err := repo.Enqueue(
			ctx,
			"job-failure",
			network.ID,
			"admin-test",
			"broken.zip",
			1024,
		)
		if err != nil {
			t.Fatal(err)
		}

		worker := NewWorker(
			repo,
			func(
				ctx context.Context,
				job models.GTFSImportJob,
			) (importer.NetworkImportResult, error) {
				return importer.NetworkImportResult{},
					gtfs.ErrInvalidArchive
			},
		)

		processed, err := worker.RunOnce(ctx)

		if err != nil || !processed {
			t.Fatalf(
				"expected processed failure: %t %v",
				processed,
				err,
			)
		}

		out, err := repo.FindByID(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}

		if out.Status != models.ImportFailed ||
			out.ErrorCode != "invalid_archive" ||
			out.FinishedAt == nil {
			t.Fatalf("unexpected job: %+v", out)
		}
	})

	t.Run("shutdown_and_recovery", func(t *testing.T) {
		job, err := repo.Enqueue(
			ctx,
			"job-recovery",
			network.ID,
			"admin-test",
			"rge.zip",
			1024,
		)
		if err != nil {
			t.Fatal(err)
		}

		workerCtx, cancel := context.WithCancel(ctx)

		defer cancel()

		worker := NewWorker(
			repo,
			func(
				ctx context.Context,
				job models.GTFSImportJob,
			) (importer.NetworkImportResult, error) {
				cancel()

				return importer.NetworkImportResult{},
					context.Canceled
			},
		)

		processed, err := worker.RunOnce(workerCtx)

		if !processed ||
			!errors.Is(err, context.Canceled) {
			t.Fatalf(
				"expected cancellation: %t %v",
				processed,
				err,
			)
		}

		out, err := repo.FindByID(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}

		if out.Status != models.ImportRunning {
			t.Fatalf(
				"expected recoverable running job, got %s",
				out.Status,
			)
		}

		// Simuler l'expiration du lease après l'arrêt.
		if err := db.Exec(`
			UPDATE gtfs_import_jobs
			SET lease_until = NOW() - INTERVAL '1 second'
			WHERE id = ?
		`, job.ID).Error; err != nil {
			t.Fatal(err)
		}

		restarted := NewWorker(
			repo,
			func(
				ctx context.Context,
				job models.GTFSImportJob,
			) (importer.NetworkImportResult, error) {
				return importer.NetworkImportResult{
					VersionID: version.ID,
					Created:   false,
				}, nil
			},
		)

		processed, err = restarted.RunOnce(ctx)

		if err != nil || !processed {
			t.Fatalf(
				"expected recovered import: %t %v",
				processed,
				err,
			)
		}

		out, err = repo.FindByID(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}

		if out.Status != models.ImportSucceeded ||
			out.Attempts != 2 {
			t.Fatalf("unexpected recovered job: %+v", out)
		}
	})
}

func TestWorker_RenewLease(t *testing.T) {
	db := newTestDB(t, false)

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

	_, err := repo.Enqueue(
		ctx,
		"job-renew",
		network.ID,
		"admin-test",
		"rge.zip",
		1024,
	)
	if err != nil {
		t.Fatal(err)
	}

	job, err := repo.Claim(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	if job == nil ||
		job.LeaseToken == nil ||
		job.LeaseUntil == nil {
		t.Fatal("expected claimed job")
	}

	originalExpiration := *job.LeaseUntil

	if err := repo.Renew(
		ctx,
		job.ID,
		*job.LeaseToken,
		5*time.Minute,
	); err != nil {
		t.Fatal(err)
	}

	updated, err := repo.FindByID(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}

	if updated.LeaseUntil == nil ||
		!updated.LeaseUntil.After(originalExpiration) {
		t.Fatal("lease must have been extended")
	}

	err = repo.Renew(
		ctx,
		job.ID,
		"wrong-token",
		time.Minute,
	)

	if !errors.Is(err, ErrTransitionRejected) {
		t.Fatalf("expected rejection, got %v", err)
	}
}
