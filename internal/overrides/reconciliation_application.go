package overrides

import (
	"context"
	"errors"
	"strings"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
)

var (
	ErrReconciliationAlreadyApplied = errors.New(
		"reconciliation_already_applied",
	)

	ErrReconciliationIncomplete = errors.New(
		"reconciliation_incomplete",
	)
)

// ApplyReconciliationRun applique toutes les corrections
// d'un rapport dans une unique transaction.
//
// expectedDecisions contient les révisions des décisions
// que l'exploitant a effectivement confirmées.
func (r *Repository) ApplyReconciliationRun(
	ctx context.Context,
	networkID string,
	runID string,
	requestedBy string,
	expectedDecisions map[string]int64,
) (*models.GTFSReconciliationApplication, error) {
	if strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(runID) == "" ||
		strings.TrimSpace(requestedBy) == "" {
		return nil, ErrInvalidReconciliation
	}

	var application models.GTFSReconciliationApplication

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			validated, err := validateReconciliationRunTx(
				ctx,
				tx,
				networkID,
				runID,
			)
			if err != nil {
				return err
			}

			decisions, err := loadLatestReconciliationDecisions(
				tx,
				networkID,
				runID,
			)
			if err != nil {
				return err
			}

			corrections := make(
				[]models.ManualOverride,
				0,
				len(validated.Items),
			)

			appliedItems := make(
				[]models.GTFSReconciliationApplicationItem,
				0,
				len(validated.Items),
			)

			requiredDecisions := 0

			for _, item := range validated.Items {
				applied := models.GTFSReconciliationApplicationItem{
					ItemID:    item.ID,
					NetworkID: networkID,
					RunID:     runID,
				}

				var effective *Position

				switch ReconciliationStatus(item.Status) {
				case ReconciliationConflict,
					ReconciliationOrphaned:

					requiredDecisions++

					decision, found := decisions[item.ID]
					if !found {
						return ErrReconciliationIncomplete
					}

					expected, found := expectedDecisions[item.ID]
					if !found {
						return ErrReconciliationIncomplete
					}

					if expected != decision.Revision {
						return ErrDecisionRevisionConflict
					}

					effective, err = resolveStoredDecision(
						item,
						decision,
					)
					if err != nil {
						return err
					}

					decisionID := decision.ID
					applied.DecisionID = &decisionID

				case ReconciliationPreserved,
					ReconciliationIntegrated,
					ReconciliationNoCorrection:

					if item.EffectiveValue == nil {
						return ErrInvalidReconciliation
					}

					position, err := decodeStoredPosition(
						*item.EffectiveValue,
					)
					if err != nil {
						return err
					}

					effective = &position

				default:
					return ErrInvalidReconciliation
				}

				// Un arrêt supprimé reste absent du nouveau GTFS.
				// La correction historique n'est pas détruite.
				if item.Status == string(ReconciliationOrphaned) {
					if effective != nil ||
						item.IncomingValue != nil {
						return ErrInvalidReconciliation
					}

					appliedItems = append(
						appliedItems,
						applied,
					)
					continue
				}

				if item.IncomingValue == nil || effective == nil {
					return ErrInvalidReconciliation
				}

				base, err := decodeStoredPosition(
					*item.IncomingValue,
				)
				if err != nil {
					return err
				}

				baseValue, err := encodeOptionalPosition(&base)
				if err != nil {
					return err
				}

				desiredValue, err := encodeOptionalPosition(
					effective,
				)
				if err != nil {
					return err
				}

				correction := models.ManualOverride{
					ID:            id.New(),
					NetworkID:     networkID,
					EntityKind:    "stop",
					EntityID:      item.EntityID,
					Field:         "position",
					Revision:      item.OverrideRevision + 1,
					BaseVersionID: validated.Run.TargetVersionID,
					BaseValue:     *baseValue,
					DesiredValue:  *desiredValue,
					RequestedBy:   requestedBy,
				}

				corrections = append(
					corrections,
					correction,
				)

				correctionID := correction.ID
				applied.NewOverrideID = &correctionID

				appliedItems = append(
					appliedItems,
					applied,
				)
			}

			// Refuse les décisions étrangères au rapport
			// ou associées à des résultats automatiques.
			if len(expectedDecisions) != requiredDecisions {
				return ErrInvalidDecision
			}

			application = models.GTFSReconciliationApplication{
				RunID:       runID,
				NetworkID:   networkID,
				RequestedBy: requestedBy,
			}

			if err := tx.Create(&application).Error; err != nil {
				return err
			}

			if len(corrections) > 0 {
				if err := tx.CreateInBatches(
					&corrections,
					100,
				).Error; err != nil {
					return err
				}
			}

			if len(appliedItems) > 0 {
				if err := tx.CreateInBatches(
					&appliedItems,
					100,
				).Error; err != nil {
					return err
				}
			}

			return nil
		},
	)

	if err != nil {
		return nil, err
	}

	return &application, nil
}

func loadLatestReconciliationDecisions(
	tx *gorm.DB,
	networkID string,
	runID string,
) (map[string]models.GTFSReconciliationDecision, error) {
	var rows []models.GTFSReconciliationDecision

	err := tx.Raw(`
        SELECT DISTINCT ON (item_id) *
        FROM gtfs_reconciliation_decisions
        WHERE network_id = ?
            AND run_id = ?
        ORDER BY item_id, revision DESC
    `,
		networkID,
		runID,
	).Scan(&rows).Error

	if err != nil {
		return nil, err
	}

	result := make(
		map[string]models.GTFSReconciliationDecision,
		len(rows),
	)

	for _, decision := range rows {
		result[decision.ItemID] = decision
	}

	return result, nil
}

// Vérifie que la décision persistée correspond encore
// à une décision autorisée par les règles métier.
func resolveStoredDecision(
	item models.GTFSReconciliationItem,
	decision models.GTFSReconciliationDecision,
) (*Position, error) {
	choice := ReconciliationChoice(decision.Action)

	var custom *Position

	if choice == ChoiceCustomPosition {
		if decision.SelectedValue == nil {
			return nil, ErrInvalidDecision
		}

		position, err := decodeStoredPosition(
			*decision.SelectedValue,
		)
		if err != nil {
			return nil, err
		}

		custom = &position
	}

	resolved, err := resolveReconciliationChoice(
		item,
		choice,
		custom,
	)
	if err != nil {
		return nil, err
	}

	same, err := sameStoredPosition(
		decision.SelectedValue,
		resolved,
	)
	if err != nil {
		return nil, err
	}

	if !same {
		return nil, ErrInvalidDecision
	}

	return resolved, nil
}
