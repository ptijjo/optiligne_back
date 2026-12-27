package importjobs

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/ptijjo/optiligne_back/internal/gtfs"
	"github.com/ptijjo/optiligne_back/internal/models"
)

type WorkerRepository interface {
	Claim(
		ctx context.Context,
		lease time.Duration,
	) (*models.GTFSImportJob, error)

	Renew(
		ctx context.Context,
		jobID string,
		leaseToken string,
		lease time.Duration,
	) error

	Succeed(
		ctx context.Context,
		jobID string,
		leaseToken string,
		versionID string,
		createdNew bool,
	) error

	Fail(
		ctx context.Context,
		jobID string,
		leaseToken string,
		errorCode string,
	) error
}

type Worker struct {
	repo      WorkerRepository
	process   ProcessFunc
	poll      time.Duration
	lease     time.Duration
	heartbeat time.Duration
	timeout   time.Duration
}

func NewWorker(
	repo WorkerRepository,
	process ProcessFunc,
) *Worker {
	return &Worker{
		repo:      repo,
		process:   process,
		poll:      2 * time.Second,
		lease:     2 * time.Minute,
		heartbeat: 30 * time.Second,
		timeout:   20 * time.Minute,
	}
}

// Run traite les jobs successivement jusqu'à l'arrêt du contexte.
func (w *Worker) Run(ctx context.Context) {
	log.Print("GTFS import worker started")
	defer log.Print("GTFS import worker stopped")

	for ctx.Err() == nil {
		processed, err := w.RunOnce(ctx)

		if ctx.Err() != nil {
			return
		}

		if err != nil {
			log.Printf("GTFS worker: %v", err)
		}

		// Si un job a été traité correctement,
		// vérifier immédiatement le suivant.
		if processed && err == nil {
			continue
		}

		select {
		case <-ctx.Done():
			return

		case <-time.After(w.poll):
		}
	}
}

// RunOnce traite au maximum un job.
func (w *Worker) RunOnce(
	ctx context.Context,
) (bool, error) {
	claimCtx, cancelClaim := context.WithTimeout(
		ctx,
		10*time.Second,
	)

	job, err := w.repo.Claim(claimCtx, w.lease)

	cancelClaim()

	if err != nil {
		return false, err
	}

	if job == nil {
		return false, nil
	}

	if job.LeaseToken == nil || *job.LeaseToken == "" {
		return true, ErrInvalidJob
	}

	log.Printf(
		"GTFS import started: job=%s network=%s attempt=%d",
		job.ID,
		job.NetworkID,
		job.Attempts,
	)

	processCtx, cancelProcess := context.WithTimeout(
		ctx,
		w.timeout,
	)

	defer cancelProcess()

	heartbeatDone := make(chan error, 1)

	go func() {
		heartbeatDone <- w.keepLease(
			processCtx,
			job,
			cancelProcess,
		)
	}()

	result, processErr := w.process(
		processCtx,
		*job,
	)

	timedOut := errors.Is(
		processCtx.Err(),
		context.DeadlineExceeded,
	)

	cancelProcess()

	heartbeatErr := <-heartbeatDone

	// Si le backend s'arrête, le job reste récupérable.
	if ctx.Err() != nil {
		return true, ctx.Err()
	}

	// Si le lease est perdu, ne pas finaliser le job.
	if heartbeatErr != nil {
		return true, heartbeatErr
	}

	finishCtx, cancelFinish := context.WithTimeout(
		ctx,
		10*time.Second,
	)

	defer cancelFinish()

	if processErr != nil {
		errorCode := classifyImportError(
			processErr,
			timedOut,
		)

		log.Printf(
			"GTFS import failed: job=%s code=%s error=%v",
			job.ID,
			errorCode,
			processErr,
		)

		err := w.repo.Fail(
			finishCtx,
			job.ID,
			*job.LeaseToken,
			errorCode,
		)

		return true, err
	}

	if err := w.repo.Succeed(
		finishCtx,
		job.ID,
		*job.LeaseToken,
		result.VersionID,
		result.Created,
	); err != nil {
		return true, err
	}

	log.Printf(
		"GTFS import succeeded: job=%s version=%s created=%t",
		job.ID,
		result.VersionID,
		result.Created,
	)

	return true, nil
}

func (w *Worker) keepLease(
	ctx context.Context,
	job *models.GTFSImportJob,
	cancelProcess context.CancelFunc,
) error {
	ticker := time.NewTicker(w.heartbeat)

	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil

		case <-ticker.C:
			renewCtx, cancelRenew := context.WithTimeout(
				ctx,
				10*time.Second,
			)

			err := w.repo.Renew(
				renewCtx,
				job.ID,
				*job.LeaseToken,
				w.lease,
			)

			cancelRenew()

			if err != nil {
				if ctx.Err() != nil {
					return nil
				}

				cancelProcess()

				return err
			}
		}
	}
}

func classifyImportError(
	err error,
	timedOut bool,
) string {
	switch {
	case timedOut,
		errors.Is(err, context.DeadlineExceeded):
		return "import_timeout"

	case errors.Is(err, gtfs.ErrInvalidArchive):
		return "invalid_archive"

	case errors.Is(err, gtfs.ErrArchiveTooLarge):
		return "archive_too_large"

	default:
		return "import_failed"
	}
}
