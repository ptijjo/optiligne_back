package overrides

import (
	"context"
	"errors"
	"strings"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrInvalidDecision = errors.New(
		"invalid_reconciliation_decision",
	)

	ErrDecisionRevisionConflict = errors.New(
		"decision_revision_conflict",
	)

	ErrReconciliationItemNotFound = errors.New(
		"reconciliation_item_not_found",
	)
)

type ReconciliationChoice string

const (
	ChoiceKeepManual     ReconciliationChoice = "keep_manual"
	ChoiceUseOfficial    ReconciliationChoice = "use_official"
	ChoiceCustomPosition ReconciliationChoice = "custom_position"
	ChoiceIgnoreMissing  ReconciliationChoice = "ignore_missing"
)

func resolveReconciliationChoice(
	item models.GTFSReconciliationItem,
	choice ReconciliationChoice,
	custom *Position,
) (*Position, error) {
	if choice != ChoiceCustomPosition && custom != nil {
		return nil, ErrInvalidDecision
	}

	// Un arrêt absent ne peut pas être déplacé ni réintroduit
	// automatiquement dans la version cible.
	if item.Status == string(ReconciliationOrphaned) {
		if choice != ChoiceIgnoreMissing {
			return nil, ErrInvalidDecision
		}

		return nil, nil
	}

	// Les résultats automatiques n'ont pas besoin de décision.
	if item.Status != string(ReconciliationConflict) {
		return nil, ErrInvalidDecision
	}

	switch choice {
	case ChoiceKeepManual:
		position, err := decodeStoredPosition(item.DesiredValue)

		if err != nil {
			return nil, err
		}

		return &position, nil

	case ChoiceUseOfficial:
		if item.IncomingValue == nil {
			return nil, ErrInvalidDecision
		}

		position, err := decodeStoredPosition(
			*item.IncomingValue,
		)

		if err != nil {
			return nil, err
		}

		return &position, nil

	case ChoiceCustomPosition:
		if custom == nil || !custom.Valid() {
			return nil, ErrInvalidDecision
		}

		position := *custom

		return &position, nil

	default:
		return nil, ErrInvalidDecision
	}
}

// RecordReconciliationDecision conserve la décision d'un
// administrateur sans appliquer la correction.
func (r *Repository) RecordReconciliationDecision(
	ctx context.Context,
	networkID string,
	runID string,
	itemID string,
	requestedBy string,
	expectedRevision int64,
	choice ReconciliationChoice,
	custom *Position,
) (*models.GTFSReconciliationDecision, error) {
	if strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(runID) == "" ||
		strings.TrimSpace(itemID) == "" ||
		strings.TrimSpace(requestedBy) == "" ||
		expectedRevision < 0 {
		return nil, ErrInvalidDecision
	}

	var decision models.GTFSReconciliationDecision

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			// Le verrou du réseau est conservé pendant
			// la validation et l'enregistrement.
			validated, err := validateReconciliationRunTx(
				ctx,
				tx,
				networkID,
				runID,
			)

			if err != nil {
				return err
			}

			var item *models.GTFSReconciliationItem

			for i := range validated.Items {
				if validated.Items[i].ID == itemID {
					item = &validated.Items[i]
					break
				}
			}

			if item == nil {
				return ErrReconciliationItemNotFound
			}

			position, err := resolveReconciliationChoice(
				*item,
				choice,
				custom,
			)

			if err != nil {
				return err
			}

			var latest models.GTFSReconciliationDecision

			err = tx.
				Where(
					"network_id = ? AND run_id = ? AND item_id = ?",
					networkID,
					runID,
					itemID,
				).
				Order("revision DESC").
				Take(&latest).Error

			var currentRevision int64

			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				currentRevision = 0

			case err != nil:
				return err

			default:
				currentRevision = latest.Revision
			}

			if currentRevision != expectedRevision {
				return ErrDecisionRevisionConflict
			}

			selectedValue, err := encodeOptionalPosition(
				position,
			)

			if err != nil {
				return err
			}

			decision = models.GTFSReconciliationDecision{
				ID:            id.New(),
				NetworkID:     networkID,
				RunID:         runID,
				ItemID:        itemID,
				Revision:      currentRevision + 1,
				Action:        string(choice),
				SelectedValue: selectedValue,
				RequestedBy:   requestedBy,
			}

			result := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{
					{Name: "item_id"},
					{Name: "revision"},
				},
				DoNothing: true,
			}).Create(&decision)

			if result.Error != nil {
				return result.Error
			}

			if result.RowsAffected != 1 {
				return ErrDecisionRevisionConflict
			}

			return nil
		},
	)

	if err != nil {
		return nil, err
	}

	return &decision, nil
}
