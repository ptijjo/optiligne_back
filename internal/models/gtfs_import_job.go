package models

import "time"

type GTFSImportStatus string

const (
	ImportPending   GTFSImportStatus = "pending"
	ImportRunning   GTFSImportStatus = "running"
	ImportSucceeded GTFSImportStatus = "succeeded"
	ImportFailed    GTFSImportStatus = "failed"
)

// GTFSImportJob représente une demande d'import GTFS persistante.
type GTFSImportJob struct {
	ID string `gorm:"primaryKey;size:32"`

	NetworkID string   `gorm:"size:32;not null;index;uniqueIndex:ux_gtfs_import_jobs_network_open,where:status = 'pending' OR status = 'running'"`
	Network   *Network `gorm:"foreignKey:NetworkID;references:ID;constraint:OnDelete:RESTRICT"`

	RequestedBy string `gorm:"size:32;not null"`

	ArchiveName  string `gorm:"size:255;not null"`
	ArchiveBytes int64  `gorm:"not null"`

	Status GTFSImportStatus `gorm:"size:16;not null;index:idx_gtfs_import_jobs_claim,priority:1;check:ck_gtfs_import_jobs_status,status IN ('pending','running','succeeded','failed')"`

	VersionID *string      `gorm:"size:32"`
	Version   *FeedVersion `gorm:"foreignKey:VersionID;references:ID;constraint:OnDelete:RESTRICT"`

	CreatedNew *bool

	ErrorCode string `gorm:"size:64;not null;default:''"`

	Attempts int `gorm:"not null;default:0"`

	LeaseToken *string `gorm:"size:32"`
	LeaseUntil *time.Time

	StartedAt  *time.Time
	FinishedAt *time.Time

	CreatedAt time.Time `gorm:"not null;autoCreateTime;index:idx_gtfs_import_jobs_claim,priority:2"`
	UpdatedAt time.Time `gorm:"not null;autoUpdateTime"`
}

func (GTFSImportJob) TableName() string {
	return "gtfs_import_jobs"
}
