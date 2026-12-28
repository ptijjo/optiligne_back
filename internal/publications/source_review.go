package publications

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/gorm"
)

type SourceReviewInput struct {
	NetworkID        string
	VersionID        string
	ExpectedChecksum string
	Status           models.FeedSourceReviewStatus
	ReviewedBy       string
	Reason           string
}

type SourceView struct {
	NetworkID    string                        `json:"networkId"`
	VersionID    string                        `json:"versionId"`
	Checksum     string                        `json:"checksum"`
	Kind         models.FeedVersionKind        `json:"kind"`
	Active       bool                          `json:"active"`
	ReviewStatus models.FeedSourceReviewStatus `json:"reviewStatus"`
	ReviewedBy   *string                       `json:"reviewedBy"`
	ReviewReason *string                       `json:"reviewReason"`
	ReviewedAt   *time.Time                    `json:"reviewedAt"`
}

func (in SourceReviewInput) valid() bool {
	reason := strings.TrimSpace(in.Reason)

	return validIdentifier(in.NetworkID, 32) &&
		validIdentifier(in.VersionID, 32) &&
		validIdentifier(in.ExpectedChecksum, 128) &&
		validIdentifier(in.ReviewedBy, 32) &&
		(in.Status == models.FeedSourceApproved ||
			in.Status == models.FeedSourceTest) &&
		reason != "" &&
		utf8.ValidString(reason) &&
		!strings.ContainsRune(reason, 0) &&
		utf8.RuneCountInString(reason) <= 500
}

func loadSource(
	db *gorm.DB,
	networkID, versionID string,
	lock bool,
) (*SourceView, error) {
	query := `
        SELECT
            f.network_id,
            f.id AS version_id,
            f.checksum,
            f.kind,
            f.active,
            COALESCE(r.status, 'unverified') AS review_status,
            r.reviewed_by,
            r.reason AS review_reason,
            r.reviewed_at
        FROM feed_versions f
        LEFT JOIN network_feed_source_reviews r
            ON r.network_id = f.network_id
            AND r.feed_version_id = f.id
        WHERE f.network_id = ?
            AND f.id = ?
    `

	if lock {
		query += " FOR SHARE OF f"
	}

	var source SourceView

	result := db.Raw(
		query,
		networkID,
		versionID,
	).Scan(&source)

	if result.Error != nil {
		return nil, result.Error
	}

	if result.RowsAffected != 1 {
		return nil, ErrSourceNotFound
	}

	if source.Kind != models.FeedVersionOfficial {
		return nil, ErrNotOfficialSource
	}

	return &source, nil
}

func (r *Repository) GetSource(
	ctx context.Context,
	networkID, versionID string,
) (*SourceView, error) {
	if !validIdentifier(networkID, 32) ||
		!validIdentifier(versionID, 32) {
		return nil, ErrInvalidSourceReview
	}

	return loadSource(
		r.db.WithContext(ctx),
		networkID,
		versionID,
		false,
	)
}

func (r *Repository) ReviewSource(
	ctx context.Context,
	in SourceReviewInput,
) (*SourceView, error) {
	if !in.valid() {
		return nil, ErrInvalidSourceReview
	}

	in.Reason = strings.TrimSpace(in.Reason)

	var result *SourceView

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			if err := lockNetwork(tx, in.NetworkID); err != nil {
				return err
			}

			source, err := loadSource(
				tx,
				in.NetworkID,
				in.VersionID,
				true,
			)

			if err != nil {
				return err
			}

			if source.Active {
				return ErrActiveSource
			}

			if source.Checksum != in.ExpectedChecksum {
				return ErrChecksumConflict
			}

			if source.ReviewStatus != models.FeedSourceUnverified {
				return ErrSourceAlreadyReviewed
			}

			insert := tx.Exec(`
                INSERT INTO network_feed_source_reviews (
                    network_id,
                    feed_version_id,
                    status,
                    reviewed_by,
                    reason
                )
                VALUES (?, ?, ?, ?, ?)
                ON CONFLICT (network_id, feed_version_id)
                DO NOTHING
            `,
				in.NetworkID,
				in.VersionID,
				in.Status,
				in.ReviewedBy,
				in.Reason,
			)

			if insert.Error != nil {
				return insert.Error
			}

			if insert.RowsAffected != 1 {
				return ErrSourceAlreadyReviewed
			}

			result, err = loadSource(
				tx,
				in.NetworkID,
				in.VersionID,
				false,
			)

			return err
		},
	)

	if err != nil {
		return nil, err
	}

	return result, nil
}
