package overrides

import (
	"context"
	"errors"
	"strings"

	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrReconciliationRunNotFound = errors.New(
		"reconciliation_run_not_found",
	)

	ErrReconciliationStale = errors.New(
		"reconciliation_stale",
	)

	ErrReconciliationTargetActive = errors.New(
		"reconciliation_target_active",
	)
)

type validatedReconciliation struct {
	Run   models.GTFSReconciliationRun
	Items []models.GTFSReconciliationItem
}

// ValidateReconciliationRun vérifie qu'un rapport est
// encore compatible avec l'état actuel des données.
//
// Cette vérification seule ne constitue pas une autorisation
// de modifier ultérieurement les données.
func (r *Repository) ValidateReconciliationRun(
	ctx context.Context,
	networkID string,
	runID string,
) error {
	return r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			_, err := validateReconciliationRunTx(
				ctx,
				tx,
				networkID,
				runID,
			)

			return err
		},
	)
}

// Cette fonction sera réutilisée directement dans la future
// transaction de résolution des conflits.
func validateReconciliationRunTx(
	ctx context.Context,
	tx *gorm.DB,
	networkID string,
	runID string,
) (*validatedReconciliation, error) {
	if strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(runID) == "" {
		return nil, ErrInvalidReconciliation
	}

	if err := LockNetworkForUpdate(
		ctx,
		tx,
		networkID,
	); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrReconciliationRunNotFound
		}

		return nil, err
	}

	var run models.GTFSReconciliationRun

	err := tx.WithContext(ctx).
		Where(
			"network_id = ? AND id = ?",
			networkID,
			runID,
		).
		Take(&run).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrReconciliationRunNotFound
	}

	if err != nil {
		return nil, err
	}

	var version models.FeedVersionProvenance

	var applicationCount int64

	err = tx.WithContext(ctx).
		Model(&models.GTFSReconciliationApplication{}).
		Where(
			"network_id = ? AND run_id = ?",
			networkID,
			run.ID,
		).
		Count(&applicationCount).Error

	if err != nil {
		return nil, err
	}

	if applicationCount > 0 {
		return nil, ErrReconciliationAlreadyApplied
	}

	err = tx.WithContext(ctx).
		Select("id", "active", "kind").
		Clauses(clause.Locking{
			Strength: "SHARE",
		}).
		Where(
			"network_id = ? AND id = ?",
			networkID,
			run.TargetVersionID,
		).
		Take(&version).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrReconciliationVersionNotFound
	}

	if err != nil {
		return nil, err
	}

	if version.Active {
		return nil, ErrReconciliationTargetActive
	}
	if !version.CanEditDraft() {
		return nil, models.ErrFeedVersionReadOnly
	}

	var items []models.GTFSReconciliationItem

	err = tx.WithContext(ctx).
		Where(
			"network_id = ? AND run_id = ?",
			networkID,
			run.ID,
		).
		Find(&items).Error

	if err != nil {
		return nil, err
	}

	current, err := NewRepository(tx).PreviewStopPositions(
		ctx,
		networkID,
		run.TargetVersionID,
	)

	if err != nil {
		return nil, err
	}

	// Détecte notamment l'apparition de nouvelles corrections.
	if len(items) != current.Total {
		return nil, ErrReconciliationStale
	}

	snapshot := make(
		map[string]models.GTFSReconciliationItem,
		len(items),
	)

	for _, item := range items {
		snapshot[item.EntityID] = item
	}

	for _, entry := range current.Items {
		previous, found := snapshot[entry.StopID]

		if !found ||
			previous.OverrideID != entry.OverrideID ||
			previous.OverrideRevision != entry.Revision ||
			previous.Status != string(entry.Decision.Status) {
			return nil, ErrReconciliationStale
		}

		checks := []struct {
			stored  *string
			current *Position
		}{
			{&previous.BaseValue, &entry.Base},
			{&previous.DesiredValue, &entry.Desired},
			{previous.IncomingValue, entry.Incoming},
			{
				previous.EffectiveValue,
				entry.Decision.Effective,
			},
		}

		for _, check := range checks {
			same, err := sameStoredPosition(
				check.stored,
				check.current,
			)

			if err != nil {
				return nil, err
			}

			if !same {
				return nil, ErrReconciliationStale
			}
		}
	}

	return &validatedReconciliation{
		Run:   run,
		Items: items,
	}, nil
}

func sameStoredPosition(
	stored *string,
	current *Position,
) (bool, error) {
	if stored == nil || current == nil {
		return stored == nil && current == nil, nil
	}

	position, err := decodeStoredPosition(*stored)

	if err != nil {
		return false, err
	}

	return position == *current, nil
}
