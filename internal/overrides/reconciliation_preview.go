package overrides

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var ErrReconciliationVersionNotFound = errors.New(
	"reconciliation_version_not_found",
)

type StopReconciliationItem struct {
	OverrideID    string
	StopID        string
	Revision      int64
	BaseVersionID string

	Base     Position
	Desired  Position
	Incoming *Position

	Decision PositionReconciliation
}

type ReconciliationPreview struct {
	NetworkID       string
	TargetVersionID string

	Total  int
	Counts map[ReconciliationStatus]int
	Items  []StopReconciliationItem
}

// Projection SQL interne, indépendante du résultat métier.
type reconciliationPreviewRow struct {
	OverrideID    *string
	StopID        string
	Revision      int64
	BaseVersionID string
	BaseValue     string
	DesiredValue  string

	IncomingStopRowID *string
	IncomingLat       *float64
	IncomingLon       *float64
}

// PreviewStopPositions analyse les dernières corrections
// de position d'un réseau par rapport à une version cible.
//
// Cette opération est exclusivement en lecture seule.
func (r *Repository) PreviewStopPositions(
	ctx context.Context,
	networkID string,
	targetVersionID string,
) (*ReconciliationPreview, error) {
	if strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(targetVersionID) == "" {
		return nil, ErrInvalidReconciliation
	}

	var rows []reconciliationPreviewRow

	err := r.db.WithContext(ctx).Raw(`
		WITH target AS (
			SELECT id, network_id
			FROM feed_versions
			WHERE network_id = ?
			  AND id = ?
		),
		latest AS (
			SELECT DISTINCT ON (m.entity_id)
				m.id,
				m.entity_id,
				m.revision,
				m.base_version_id,
				m.base_value,
				m.desired_value
			FROM manual_overrides m
			JOIN target t
			  ON t.network_id = m.network_id
			WHERE m.entity_kind = 'stop'
			  AND m.field = 'position'
			ORDER BY m.entity_id, m.revision DESC
		)
		SELECT
			l.id AS override_id,
			l.entity_id AS stop_id,
			l.revision,
			l.base_version_id,
			l.base_value,
			l.desired_value,
			s.id AS incoming_stop_row_id,
			s.lat AS incoming_lat,
			s.lon AS incoming_lon
		FROM target t
		LEFT JOIN latest l
		  ON TRUE
		LEFT JOIN stops s
		  ON s.feed_version_id = t.id
		 AND s.stop_id = l.entity_id
		ORDER BY l.entity_id
	`, networkID, targetVersionID).Scan(&rows).Error

	if err != nil {
		return nil, err
	}

	// Aucune ligne signifie que la version cible n'existe pas
	// ou qu'elle appartient à un autre réseau.
	if len(rows) == 0 {
		return nil, ErrReconciliationVersionNotFound
	}

	report := &ReconciliationPreview{
		NetworkID:       networkID,
		TargetVersionID: targetVersionID,
		Counts: map[ReconciliationStatus]int{
			ReconciliationPreserved:    0,
			ReconciliationIntegrated:   0,
			ReconciliationConflict:     0,
			ReconciliationOrphaned:     0,
			ReconciliationNoCorrection: 0,
		},
		Items: make([]StopReconciliationItem, 0, len(rows)),
	}

	for _, row := range rows {
		// Le LEFT JOIN conserve la version cible même lorsque
		// le réseau ne possède aucune correction.
		if row.OverrideID == nil {
			continue
		}

		base, err := decodeStoredPosition(row.BaseValue)

		if err != nil {
			return nil, fmt.Errorf(
				"correction %s: invalid base: %w",
				*row.OverrideID,
				err,
			)
		}

		desired, err := decodeStoredPosition(row.DesiredValue)

		if err != nil {
			return nil, fmt.Errorf(
				"correction %s: invalid desired value: %w",
				*row.OverrideID,
				err,
			)
		}

		var incoming *Position

		if row.IncomingStopRowID != nil {
			if row.IncomingLat == nil ||
				row.IncomingLon == nil {
				return nil, ErrInvalidReconciliation
			}

			incoming = &Position{
				Lat: *row.IncomingLat,
				Lon: *row.IncomingLon,
			}
		}

		decision, err := ReconcileStopPosition(
			base,
			desired,
			incoming,
		)

		if err != nil {
			return nil, err
		}

		report.Items = append(
			report.Items,
			StopReconciliationItem{
				OverrideID:    *row.OverrideID,
				StopID:        row.StopID,
				Revision:      row.Revision,
				BaseVersionID: row.BaseVersionID,
				Base:          base,
				Desired:       desired,
				Incoming:      incoming,
				Decision:      decision,
			},
		)

		report.Counts[decision.Status]++
	}

	report.Total = len(report.Items)

	return report, nil
}

func decodeStoredPosition(value string) (Position, error) {
	var raw struct {
		Lat *float64 `json:"lat"`
		Lon *float64 `json:"lon"`
	}

	if err := json.Unmarshal([]byte(value), &raw); err != nil {
		return Position{}, ErrInvalidReconciliation
	}

	if raw.Lat == nil || raw.Lon == nil {
		return Position{}, ErrInvalidReconciliation
	}

	position := Position{
		Lat: *raw.Lat,
		Lon: *raw.Lon,
	}

	if !position.Valid() {
		return Position{}, ErrInvalidReconciliation
	}

	return position, nil
}
