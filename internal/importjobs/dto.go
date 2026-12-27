package importjobs

import (
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
)

type JobResponse struct {
	ID           string                  `json:"id"`
	NetworkID    string                  `json:"network_id"`
	RequestedBy  string                  `json:"requested_by"`
	ArchiveName  string                  `json:"archive_name"`
	ArchiveBytes int64                   `json:"archive_bytes"`
	Status       models.GTFSImportStatus `json:"status"`

	VersionID  *string `json:"version_id"`
	CreatedNew *bool   `json:"created_new"`
	ErrorCode  string  `json:"error_code"`

	Attempts int `json:"attempts"`

	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

func toJobResponse(job models.GTFSImportJob) JobResponse {
	return JobResponse{
		ID:           job.ID,
		NetworkID:    job.NetworkID,
		RequestedBy:  job.RequestedBy,
		ArchiveName:  job.ArchiveName,
		ArchiveBytes: job.ArchiveBytes,
		Status:       job.Status,
		VersionID:    job.VersionID,
		CreatedNew:   job.CreatedNew,
		ErrorCode:    job.ErrorCode,
		Attempts:     job.Attempts,
		CreatedAt:    job.CreatedAt,
		StartedAt:    job.StartedAt,
		FinishedAt:   job.FinishedAt,
	}
}
