package publications

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/gorm"
)

const PublicationPageSize = 50
const MaxPublicationOffset = 10000

var (
	ErrInvalidPublicationRead       = errors.New("invalid publication read")
	ErrPublicationStateInconsistent = errors.New("inconsistent publication state")
)

// Public projections deliberately exclude the raw manifest and transaction ID.
type PublicationEventView struct {
	ID                      string    `json:"id"`
	NetworkID               string    `json:"networkId"`
	Revision                int64     `json:"revision"`
	Action                  string    `json:"action"`
	PreviousVersionID       *string   `json:"previousVersionId"`
	EffectiveVersionID      string    `json:"effectiveVersionId"`
	Fingerprint             string    `json:"fingerprint"`
	RetiredLegacyVersionID  *string   `json:"retiredLegacyVersionId"`
	RestoredLegacyVersionID *string   `json:"restoredLegacyVersionId"`
	ResumedLegacyVersionID  *string   `json:"resumedLegacyVersionId"`
	RequestedBy             string    `json:"requestedBy"`
	Reason                  string    `json:"reason"`
	CreatedAt               time.Time `json:"createdAt"`
}

type PublicationState struct {
	NetworkID                   string                `json:"networkId"`
	Enabled                     bool                  `json:"enabled"`
	Timezone                    string                `json:"timezone"`
	Status                      string                `json:"status"`
	Revision                    int64                 `json:"revision"`
	ActiveEffectiveVersionID    *string               `json:"activeEffectiveVersionId"`
	GlobalActiveLegacyVersionID *string               `json:"globalActiveLegacyVersionId"`
	GlobalActiveLegacyRetired   bool                  `json:"globalActiveLegacyRetired"`
	LatestEvent                 *PublicationEventView `json:"latestEvent" gorm:"-"`
}

type PublicationBuildView struct {
	EffectiveVersionID string    `json:"effectiveVersionId"`
	NetworkID          string    `json:"networkId"`
	SourceVersionID    string    `json:"sourceVersionId"`
	Fingerprint        string    `json:"fingerprint"`
	RequestedBy        string    `json:"requestedBy"`
	CreatedAt          time.Time `json:"createdAt"`
	Active             bool      `json:"active"`
	EverPublished      bool      `json:"everPublished"`
}

type PublicationSourceView struct {
	NetworkID    string                        `json:"networkId"`
	VersionID    string                        `json:"versionId"`
	Checksum     string                        `json:"checksum"`
	FeedVersion  string                        `json:"feedVersion"`
	Publisher    string                        `json:"publisher"`
	StartDate    string                        `json:"startDate"`
	EndDate      string                        `json:"endDate"`
	CreatedAt    time.Time                     `json:"createdAt"`
	ReviewStatus models.FeedSourceReviewStatus `json:"reviewStatus"`
	ReviewedBy   *string                       `json:"reviewedBy"`
	ReviewReason *string                       `json:"reviewReason"`
	ReviewedAt   *time.Time                    `json:"reviewedAt"`
}

type PublicationPage[T any] struct {
	Items   []T  `json:"items"`
	Offset  int  `json:"offset"`
	HasMore bool `json:"hasMore"`
}

const eventProjection = `id,network_id,revision,action,previous_version_id,
	effective_version_id,fingerprint,retired_legacy_version_id,
	restored_legacy_version_id,resumed_legacy_version_id,requested_by,reason,created_at`

func publicationReadTransaction(db *gorm.DB, ctx context.Context, fn func(*gorm.DB) error) error {
	return db.WithContext(ctx).Transaction(fn, &sql.TxOptions{
		Isolation: sql.LevelRepeatableRead,
		ReadOnly:  true,
	})
}

// State reads the audit head and the actual active flags from one snapshot.
// An emergency event's effective version ID is the failed build, NOT the
// restored legacy feed. Never derive the actual active feed from that ID.
func (r *Repository) GetPublicationState(ctx context.Context, networkID string) (*PublicationState, error) {
	if !validIdentifier(networkID, 32) {
		return nil, ErrInvalidPublicationRead
	}
	var out PublicationState
	err := publicationReadTransaction(r.db, ctx, func(tx *gorm.DB) error {
		found := tx.Raw("SELECT id AS network_id,enabled,timezone FROM networks WHERE id=?", networkID).Scan(&out)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 1 {
			return ErrNetworkNotFound
		}

		var active []struct {
			ID     string
			Kind   string
			Sealed bool
		}
		if err := tx.Raw(`SELECT id,kind,sealed_at IS NOT NULL AS sealed
			FROM feed_versions WHERE network_id=? AND active ORDER BY id LIMIT 2`,
			networkID).Scan(&active).Error; err != nil {
			return err
		}
		if len(active) > 1 || (len(active) == 1 && (active[0].Kind != "effective" || !active[0].Sealed)) {
			return ErrPublicationStateInconsistent
		}
		if len(active) == 1 {
			out.ActiveEffectiveVersionID = &active[0].ID
		}

		var legacy []struct {
			ID      string
			Retired bool
		}
		if err := tx.Raw(`SELECT id,legacy_retired_at IS NOT NULL AS retired
			FROM feed_versions WHERE network_id IS NULL AND active ORDER BY id LIMIT 2`).Scan(&legacy).Error; err != nil {
			return err
		}
		if len(legacy) > 1 || (len(legacy) == 1 && legacy[0].Retired && len(active) != 0) {
			return ErrPublicationStateInconsistent
		}
		if len(legacy) == 1 {
			out.GlobalActiveLegacyVersionID = &legacy[0].ID
			out.GlobalActiveLegacyRetired = legacy[0].Retired
		}
		var event PublicationEventView
		found = tx.Raw("SELECT "+eventProjection+` FROM network_publication_events
			WHERE network_id=? ORDER BY revision DESC LIMIT 1`, networkID).Scan(&event)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected == 0 {
			if out.ActiveEffectiveVersionID != nil {
				return ErrPublicationStateInconsistent
			}
			out.Status = "unpublished"
			return nil
		}
		out.LatestEvent = &event
		out.Revision = event.Revision
		switch event.Action {
		case "legacy_restored":
			if out.ActiveEffectiveVersionID != nil || event.RestoredLegacyVersionID == nil ||
				!sameOptionalID(out.GlobalActiveLegacyVersionID, event.RestoredLegacyVersionID) ||
				!out.GlobalActiveLegacyRetired {
				return ErrPublicationStateInconsistent
			}
			out.Status = "legacy_recovery"
		case "activated", "rolled_back":
			if !sameOptionalID(out.ActiveEffectiveVersionID, &event.EffectiveVersionID) ||
				(out.GlobalActiveLegacyVersionID != nil && (event.RetiredLegacyVersionID != nil || event.ResumedLegacyVersionID != nil)) {
				return ErrPublicationStateInconsistent
			}
			out.Status = "active"
		default:
			return ErrPublicationStateInconsistent
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func readPublicationPage[T any](db *gorm.DB, ctx context.Context, networkID string, offset int, query string) (*PublicationPage[T], error) {
	if !validIdentifier(networkID, 32) || offset < 0 || offset > MaxPublicationOffset {
		return nil, ErrInvalidPublicationRead
	}
	out := &PublicationPage[T]{Items: make([]T, 0), Offset: offset}
	err := publicationReadTransaction(db, ctx, func(tx *gorm.DB) error {
		var exists bool
		if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM networks WHERE id=?)", networkID).Scan(&exists).Error; err != nil {
			return err
		}
		if !exists {
			return ErrNetworkNotFound
		}
		if err := tx.Raw(query, networkID, PublicationPageSize+1, offset).Scan(&out.Items).Error; err != nil {
			return err
		}
		if len(out.Items) > PublicationPageSize {
			out.HasMore = true
			out.Items = out.Items[:PublicationPageSize]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Repository) ListPublicationHistory(ctx context.Context, networkID string, offset int) (*PublicationPage[PublicationEventView], error) {
	return readPublicationPage[PublicationEventView](r.db, ctx, networkID, offset,
		"SELECT "+eventProjection+` FROM network_publication_events
		WHERE network_id=? ORDER BY revision DESC LIMIT ? OFFSET ?`)
}

func (r *Repository) ListPublicationBuilds(ctx context.Context, networkID string, offset int) (*PublicationPage[PublicationBuildView], error) {
	return readPublicationPage[PublicationBuildView](r.db, ctx, networkID, offset, `
		SELECT b.effective_version_id,b.network_id,b.source_version_id,b.fingerprint,b.requested_by,b.created_at,
			f.active,EXISTS (SELECT 1 FROM network_publication_events e
				WHERE e.network_id=b.network_id AND e.effective_version_id=b.effective_version_id
				AND e.action IN ('activated','rolled_back')) AS ever_published
		FROM network_publication_builds b
		JOIN feed_versions f ON f.id=b.effective_version_id AND f.network_id=b.network_id
		WHERE b.network_id=?
		ORDER BY b.created_at DESC,b.effective_version_id DESC LIMIT ? OFFSET ?`)
}

func (r *Repository) ListPublicationSources(ctx context.Context, networkID string, offset int) (*PublicationPage[PublicationSourceView], error) {
	return readPublicationPage[PublicationSourceView](r.db, ctx, networkID, offset, `
		SELECT f.network_id,f.id AS version_id,f.checksum,
			COALESCE(f.feed_version,'') AS feed_version,COALESCE(f.publisher,'') AS publisher,
			COALESCE(f.start_date,'') AS start_date,COALESCE(f.end_date,'') AS end_date,f.created_at,
			COALESCE(r.status,'unverified') AS review_status,r.reviewed_by,r.reason AS review_reason,r.reviewed_at
		FROM feed_versions f LEFT JOIN network_feed_source_reviews r
			ON r.network_id=f.network_id AND r.feed_version_id=f.id
		WHERE f.network_id=? AND f.kind='official'
		ORDER BY f.created_at DESC,f.id DESC LIMIT ? OFFSET ?`)
}
