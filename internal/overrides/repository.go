package overrides

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrInvalidCorrection  = errors.New("invalid_correction")
	ErrRevisionConflict   = errors.New("revision_conflict")
	ErrBaseVersionChanged = errors.New("base_version_changed")
	ErrStopNotFound       = errors.New("stop_not_found")
)

type Position struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

func (p Position) Valid() bool {
	return !math.IsNaN(p.Lat) &&
		!math.IsNaN(p.Lon) &&
		!math.IsInf(p.Lat, 0) &&
		!math.IsInf(p.Lon, 0) &&
		p.Lat >= -90 &&
		p.Lat <= 90 &&
		p.Lon >= -180 &&
		p.Lon <= 180
}

type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) SaveStopPosition(
	ctx context.Context,
	networkID string,
	baseVersionID string,
	stopID string,
	requestedBy string,
	expectedRevision int64,
	desired Position,
) (*models.ManualOverride, error) {
	if strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(baseVersionID) == "" ||
		strings.TrimSpace(stopID) == "" ||
		strings.TrimSpace(requestedBy) == "" ||
		expectedRevision < 0 ||
		!desired.Valid() {
		return nil, ErrInvalidCorrection
	}

	desiredJSON, err := json.Marshal(desired)
	if err != nil {
		return nil, err
	}

	var correction models.ManualOverride

	err = r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			if err := LockNetworkForUpdate(
				ctx,
				tx,
				networkID,
			); err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrStopNotFound
				}

				return err
			}

			var version models.FeedVersionProvenance
			if err := tx.
				Select("id", "active", "kind").
				Clauses(clause.Locking{Strength: "SHARE"}).
				Where("network_id = ? AND id = ?", networkID, baseVersionID).
				Take(&version).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrStopNotFound
				}
				return err
			}
			if !version.CanEditDraft() {
				return models.ErrFeedVersionReadOnly
			}

			var latest models.ManualOverride

			err := tx.
				Where(
					`network_id = ?
					 AND entity_kind = ?
					 AND entity_id = ?
					 AND field = ?`,
					networkID,
					"stop",
					stopID,
					"position",
				).
				Order("revision DESC").
				First(&latest).Error

			var baseValue string
			var revision int64

			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				if expectedRevision != 0 {
					return ErrRevisionConflict
				}

				var base Position

				err := tx.Table("stops AS s").
					Select("s.lat, s.lon").
					Joins(`
						JOIN feed_versions f
						  ON f.id = s.feed_version_id
					`).
					Where(
						`f.network_id = ?
						 AND f.id = ?
						 AND s.stop_id = ?`,
						networkID,
						baseVersionID,
						stopID,
					).
					Take(&base).Error

				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrStopNotFound
				}

				if err != nil {
					return err
				}

				if !base.Valid() {
					return ErrInvalidCorrection
				}

				data, err := json.Marshal(base)
				if err != nil {
					return err
				}

				baseValue = string(data)
				revision = 1

			case err != nil:
				return err

			default:
				if latest.Revision != expectedRevision {
					return ErrRevisionConflict
				}

				if latest.BaseVersionID != baseVersionID {
					return ErrBaseVersionChanged
				}

				baseValue = latest.BaseValue
				revision = latest.Revision + 1
			}

			correction = models.ManualOverride{
				ID:            id.New(),
				NetworkID:     networkID,
				EntityKind:    "stop",
				EntityID:      stopID,
				Field:         "position",
				Revision:      revision,
				BaseVersionID: baseVersionID,
				BaseValue:     baseValue,
				DesiredValue:  string(desiredJSON),
				RequestedBy:   requestedBy,
			}

			result := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{
					{Name: "network_id"},
					{Name: "entity_kind"},
					{Name: "entity_id"},
					{Name: "field"},
					{Name: "revision"},
				},
				DoNothing: true,
			}).Create(&correction)

			if result.Error != nil {
				return result.Error
			}

			if result.RowsAffected != 1 {
				return ErrRevisionConflict
			}

			return nil
		},
	)

	if err != nil {
		return nil, err
	}

	return &correction, nil
}
