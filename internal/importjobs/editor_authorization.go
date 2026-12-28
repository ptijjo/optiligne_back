package importjobs

import (
	"context"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"gorm.io/gorm"
)

// The worker and internal repository API are unchanged. Only the HTTP enqueue
// command rechecks and locks the actor's current editor grant.
type authorizedJobRepository struct {
	*Repository
	db *gorm.DB
}

var _ JobRepository = (*authorizedJobRepository)(nil)

func (r *authorizedJobRepository) Enqueue(ctx context.Context, jobID, networkID, requestedBy, archiveName string, archiveBytes int64) (*models.GTFSImportJob, error) {
	return networkaccess.EditorWrite(ctx, r.db, requestedBy, networkID, func(tx *gorm.DB) (*models.GTFSImportJob, error) {
		return NewRepository(tx).Enqueue(ctx, jobID, networkID, requestedBy, archiveName, archiveBytes)
	})
}
