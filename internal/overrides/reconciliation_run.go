package overrides

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"

	"errors"

	"gorm.io/gorm/clause"
)

// CreateReconciliationRun persiste un instantané
// de l'analyse des corrections d'un réseau.
//
// Cette opération ne modifie ni les données officielles,
// ni les corrections manuelles, ni la version active.

const MaxReconciliationItems = 10000

var ErrReconciliationTooLarge = errors.New(
	"reconciliation_too_large",
)

func (r *Repository) CreateReconciliationRun(
	ctx context.Context,
	networkID string,
	targetVersionID string,
	requestedBy string,
) (*models.GTFSReconciliationRun, error) {
	if strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(targetVersionID) == "" ||
		strings.TrimSpace(requestedBy) == "" {
		return nil, ErrInvalidReconciliation
	}

	var run models.GTFSReconciliationRun

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			if err := LockNetworkForUpdate(
				ctx,
				tx,
				networkID,
			); err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrReconciliationVersionNotFound
				}

				return err
			}

			var version models.FeedVersionProvenance

			err := tx.Select("id", "active", "kind").Clauses(clause.Locking{
				Strength: "SHARE",
			}).Where(
				"network_id = ? AND id = ?",
				networkID,
				targetVersionID,
			).Take(&version).Error

			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReconciliationVersionNotFound
			}

			if err != nil {
				return err
			}

			if version.Active {
				return ErrReconciliationTargetActive
			}
			if !version.CanEditDraft() {
				return models.ErrFeedVersionReadOnly
			}

			var correctionCount int64

			if err := tx.Model(&models.ManualOverride{}).
				Where(`
					network_id = ?
					AND entity_kind = 'stop'
					AND field = 'position'
				`, networkID).
				Distinct("entity_id").
				Count(&correctionCount).Error; err != nil {
				return err
			}

			if correctionCount > MaxReconciliationItems {
				return ErrReconciliationTooLarge
			}

			repository := NewRepository(tx)

			report, err := repository.PreviewStopPositions(
				ctx,
				networkID,
				targetVersionID,
			)

			if err != nil {
				return err
			}

			run = models.GTFSReconciliationRun{
				ID:              id.New(),
				NetworkID:       networkID,
				TargetVersionID: targetVersionID,
				RequestedBy:     requestedBy,
			}

			if err := tx.Create(&run).Error; err != nil {
				return err
			}

			items := make(
				[]models.GTFSReconciliationItem,
				0,
				report.Total,
			)

			for _, entry := range report.Items {
				baseJSON, err := json.Marshal(entry.Base)
				if err != nil {
					return err
				}

				desiredJSON, err := json.Marshal(entry.Desired)
				if err != nil {
					return err
				}

				incomingJSON, err := encodeOptionalPosition(
					entry.Incoming,
				)
				if err != nil {
					return err
				}

				effectiveJSON, err := encodeOptionalPosition(
					entry.Decision.Effective,
				)
				if err != nil {
					return err
				}

				items = append(
					items,
					models.GTFSReconciliationItem{
						ID:               id.New(),
						RunID:            run.ID,
						NetworkID:        networkID,
						OverrideID:       entry.OverrideID,
						OverrideRevision: entry.Revision,
						EntityID:         entry.StopID,
						BaseValue:        string(baseJSON),
						DesiredValue:     string(desiredJSON),
						IncomingValue:    incomingJSON,
						EffectiveValue:   effectiveJSON,
						Status:           string(entry.Decision.Status),
					},
				)
			}

			if len(items) == 0 {
				return nil
			}

			return tx.CreateInBatches(&items, 100).Error
		},
	)

	if err != nil {
		return nil, err
	}

	return &run, nil
}

func encodeOptionalPosition(
	position *Position,
) (*string, error) {
	if position == nil {
		return nil, nil
	}

	data, err := json.Marshal(position)

	if err != nil {
		return nil, err
	}

	value := string(data)

	return &value, nil
}
