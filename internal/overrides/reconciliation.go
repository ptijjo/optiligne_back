package overrides

import "errors"

var ErrInvalidReconciliation = errors.New(
	"invalid_position_reconciliation",
)

type ReconciliationStatus string

const (
	ReconciliationPreserved    ReconciliationStatus = "preserved"
	ReconciliationIntegrated   ReconciliationStatus = "integrated"
	ReconciliationConflict     ReconciliationStatus = "conflict"
	ReconciliationOrphaned     ReconciliationStatus = "orphaned"
	ReconciliationNoCorrection ReconciliationStatus = "no_correction"
)

type PositionReconciliation struct {
	Status    ReconciliationStatus
	Effective *Position
}

// ReconcileStopPosition compare trois positions sans modifier
// les données officielles ni les corrections existantes.
//
// Une position incoming nil représente un arrêt absent
// de la nouvelle version GTFS.
//
// En cas de conflit ou d'arrêt absent, aucune position
// effective n'est sélectionnée automatiquement.
func ReconcileStopPosition(
	base Position,
	desired Position,
	incoming *Position,
) (PositionReconciliation, error) {
	if !base.Valid() || !desired.Valid() {
		return PositionReconciliation{}, ErrInvalidReconciliation
	}

	if incoming == nil {
		return PositionReconciliation{
			Status: ReconciliationOrphaned,
		}, nil
	}

	if !incoming.Valid() {
		return PositionReconciliation{}, ErrInvalidReconciliation
	}

	official := *incoming

	// La dernière correction ne modifie plus la position officielle.
	if desired == base {
		return PositionReconciliation{
			Status:    ReconciliationNoCorrection,
			Effective: &official,
		}, nil
	}

	// L'organisateur a intégré notre correction.
	if official == desired {
		return PositionReconciliation{
			Status:    ReconciliationIntegrated,
			Effective: &official,
		}, nil
	}

	// L'organisateur n'a pas modifié cet arrêt.
	// Notre correction reste applicable.
	if official == base {
		return PositionReconciliation{
			Status:    ReconciliationPreserved,
			Effective: &desired,
		}, nil
	}

	// Les deux parties ont modifié la position différemment.
	return PositionReconciliation{
		Status: ReconciliationConflict,
	}, nil
}
