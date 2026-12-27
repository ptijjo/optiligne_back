package importjobs

import (
	"context"
	"log"
	"os"
	"path/filepath"

	"github.com/ptijjo/optiligne_back/internal/gtfs"
	"github.com/ptijjo/optiligne_back/internal/importer"
	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
)

type ProcessFunc func(
	ctx context.Context,
	job models.GTFSImportJob,
) (importer.NetworkImportResult, error)

func NewProcessor(
	db *gorm.DB,
	storage *ArchiveStore,
) ProcessFunc {
	return func(
		ctx context.Context,
		job models.GTFSImportJob,
	) (importer.NetworkImportResult, error) {
		var result importer.NetworkImportResult

		archivePath, err := storage.Path(job.ID)
		if err != nil {
			return result, err
		}

		extractedDir, err := gtfs.ExtractArchive(
			ctx,
			archivePath,
			filepath.Dir(archivePath),
		)
		if err != nil {
			return result, err
		}

		defer func() {
			if err := os.RemoveAll(extractedDir); err != nil {
				log.Printf(
					"GTFS temporary cleanup failed: job=%s: %v",
					job.ID,
					err,
				)
			}
		}()

		if err := ctx.Err(); err != nil {
			return result, err
		}

		return importer.ImportNetwork(
			ctx,
			db,
			job.NetworkID,
			extractedDir,
		)
	}
}
