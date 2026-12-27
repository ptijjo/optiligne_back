package importjobs

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
)

var (
	ErrInvalidJob         = errors.New("invalid_import_job")
	ErrTransitionRejected = errors.New("import_job_transition_rejected")
)

type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) Enqueue(
	ctx context.Context,
	jobID string,
	networkID string,
	requestedBy string,
	archiveName string,
	archiveBytes int64,
) (*models.GTFSImportJob, error) {
	if strings.TrimSpace(jobID) == "" ||
		strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(requestedBy) == "" ||
		strings.TrimSpace(archiveName) == "" ||
		archiveBytes <= 0 {
		return nil, ErrInvalidJob
	}

	job := models.GTFSImportJob{
		ID:           jobID,
		NetworkID:    networkID,
		RequestedBy:  requestedBy,
		ArchiveName:  archiveName,
		ArchiveBytes: archiveBytes,
		Status:       models.ImportPending,
	}

	if err := r.db.WithContext(ctx).Create(&job).Error; err != nil {
		return nil, err
	}

	return &job, nil
}

func (r *Repository) FindByID(
	ctx context.Context,
	jobID string,
) (*models.GTFSImportJob, error) {
	var job models.GTFSImportJob

	err := r.db.WithContext(ctx).
		Where("id = ?", jobID).
		First(&job).Error

	if err != nil {
		return nil, err
	}

	return &job, nil
}

// Claim récupère atomiquement le prochain job disponible.
// Un résultat nil sans erreur signifie que la file est vide.
func (r *Repository) Claim(
	ctx context.Context,
	lease time.Duration,
) (*models.GTFSImportJob, error) {
	seconds := int64(lease / time.Second)

	if seconds < 1 {
		return nil, ErrInvalidJob
	}

	token := id.New()

	var job models.GTFSImportJob

	result := r.db.WithContext(ctx).Raw(`
		WITH candidate AS (
			SELECT id
			FROM gtfs_import_jobs
			WHERE status = 'pending'
			   OR (
				   status = 'running'
				   AND lease_until <= NOW()
			   )
			ORDER BY created_at, id
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE gtfs_import_jobs AS j
		SET status = 'running',
		    lease_token = ?,
		    lease_until = NOW() + (? * INTERVAL '1 second'),
		    attempts = j.attempts + 1,
		    started_at = COALESCE(j.started_at, NOW()),
		    updated_at = NOW()
		FROM candidate
		WHERE j.id = candidate.id
		RETURNING j.*
	`, token, seconds).Scan(&job)

	if result.Error != nil {
		return nil, result.Error
	}

	if result.RowsAffected == 0 {
		return nil, nil
	}

	return &job, nil
}

func (r *Repository) Succeed(
	ctx context.Context,
	jobID string,
	leaseToken string,
	versionID string,
	createdNew bool,
) error {
	if versionID == "" || leaseToken == "" {
		return ErrInvalidJob
	}

	result := r.db.WithContext(ctx).
		Model(&models.GTFSImportJob{}).
		Where(
			"id = ? AND status = ? AND lease_token = ? AND lease_until > NOW()",
			jobID,
			models.ImportRunning,
			leaseToken,
		).
		Where(`
			EXISTS (
				SELECT 1
				FROM feed_versions f
				WHERE f.id = ?
				  AND f.network_id = gtfs_import_jobs.network_id
			)
		`, versionID).
		Updates(map[string]interface{}{
			"status":      models.ImportSucceeded,
			"version_id":  versionID,
			"created_new": createdNew,
			"error_code":  "",
			"lease_token": nil,
			"lease_until": nil,
			"finished_at": gorm.Expr("NOW()"),
			"updated_at":  gorm.Expr("NOW()"),
		})

	if result.Error != nil {
		return result.Error
	}

	if result.RowsAffected != 1 {
		return ErrTransitionRejected
	}

	return nil
}

func (r *Repository) Fail(
	ctx context.Context,
	jobID string,
	leaseToken string,
	errorCode string,
) error {
	if strings.TrimSpace(errorCode) == "" ||
		leaseToken == "" {
		return ErrInvalidJob
	}

	result := r.db.WithContext(ctx).
		Model(&models.GTFSImportJob{}).
		Where(
			"id = ? AND status = ? AND lease_token = ? AND lease_until > NOW()",
			jobID,
			models.ImportRunning,
			leaseToken,
		).
		Updates(map[string]interface{}{
			"status":      models.ImportFailed,
			"error_code":  errorCode,
			"lease_token": nil,
			"lease_until": nil,
			"finished_at": gorm.Expr("NOW()"),
			"updated_at":  gorm.Expr("NOW()"),
		})

	if result.Error != nil {
		return result.Error
	}

	if result.RowsAffected != 1 {
		return ErrTransitionRejected
	}

	return nil
}
