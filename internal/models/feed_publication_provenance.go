package models

import (
	"errors"
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/migrations"

	"gorm.io/gorm"
)

type FeedVersionKind string

const (
	FeedVersionLegacy    FeedVersionKind = "legacy"
	FeedVersionOfficial  FeedVersionKind = "official"
	FeedVersionEffective FeedVersionKind = "effective"
)

type FeedSourceReviewStatus string

const (
	FeedSourceUnverified FeedSourceReviewStatus = "unverified"
	FeedSourceApproved   FeedSourceReviewStatus = "approved"
	FeedSourceTest       FeedSourceReviewStatus = "test"
)

// ErrFeedVersionReadOnly identifies a version that cannot be used for draft writes.
var ErrFeedVersionReadOnly = errors.New("feed version is read-only")

// FeedVersionProvenance is a read-only projection of feed_versions.
type FeedVersionProvenance struct {
	ID              string
	NetworkID       *string
	Kind            FeedVersionKind
	Active          bool
	SourceVersionID *string
}

func (FeedVersionProvenance) TableName() string {
	return "feed_versions"
}

// CanEditDraft deliberately fails closed for unknown or non-official kinds.
func (v FeedVersionProvenance) CanEditDraft() bool {
	return v.Kind == FeedVersionOfficial && !v.Active
}

// NetworkFeedSourceReview records an immutable source classification.
// An absent review means that the source remains unverified.
type NetworkFeedSourceReview struct {
	NetworkID     string                 `gorm:"primaryKey;size:32"`
	FeedVersionID string                 `gorm:"primaryKey;size:32"`
	Status        FeedSourceReviewStatus `gorm:"size:16"`
	ReviewedBy    string                 `gorm:"size:32"`
	Reason        string                 `gorm:"size:500"`
	ReviewedAt    time.Time
}

func (NetworkFeedSourceReview) TableName() string {
	return "network_feed_source_reviews"
}

func MigrateFeedPublicationProvenance(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		statements := strings.Split(
			migrations.FeedPublicationProvenanceSQL,
			"-- statement",
		)

		for _, statement := range statements {
			statement = strings.TrimSpace(statement)

			if statement == "" {
				continue
			}

			if err := tx.Exec(statement).Error; err != nil {
				return err
			}
		}

		return nil
	})
}
