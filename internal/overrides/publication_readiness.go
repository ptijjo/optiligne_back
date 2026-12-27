package overrides

import (
	"context"
	"database/sql"
	"strings"

	"gorm.io/gorm"
)

type PublicationCorrectionRevision struct {
	OverrideID        string  `json:"overrideId"`
	EntityKind        string  `json:"entityKind"`
	EntityID          string  `json:"entityId"`
	Field             string  `json:"field"`
	Revision          int64   `json:"revision"`
	BaseVersionID     string  `json:"baseVersionId"`
	BaseValue         string  `json:"baseValue"`
	DesiredValue      string  `json:"desiredValue"`
	Disposition       string  `json:"disposition"`
	IgnoredDecisionID *string `json:"ignoredDecisionId,omitempty"`
}

type PublicationCorrectionReadiness struct {
	Revisions      []PublicationCorrectionRevision `json:"-"`
	Total          int64                           `json:"total"`
	Ready          int64                           `json:"ready"`
	IgnoredMissing int64                           `json:"ignoredMissing"`
	Pending        int64                           `json:"pending"`
	Invalid        int64                           `json:"invalid"`
	Unsupported    int64                           `json:"unsupported"`
}

func (r PublicationCorrectionReadiness) Passed() bool {
	return r.Pending == 0 &&
		r.Invalid == 0 &&
		r.Unsupported == 0 &&
		r.Total == r.Ready+r.IgnoredMissing
}

type publicationCorrectionRow struct {
	ID                string
	EntityKind        string
	EntityID          string
	Field             string
	Revision          int64
	BaseVersionID     string
	BaseValue         string
	DesiredValue      string
	StopRowID         string
	Lat               *float64
	Lon               *float64
	IgnoredDecisionID *string
}

func (r *Repository) PublicationCorrections(
	ctx context.Context,
	networkID, versionID string,
) (*PublicationCorrectionReadiness, error) {
	if strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(versionID) == "" {
		return nil, ErrInvalidReconciliation
	}

	var report PublicationCorrectionReadiness

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			var id string

			result := tx.Raw(`
                SELECT id
                FROM feed_versions
                WHERE network_id = ?
                  AND id = ?
            `, networkID, versionID).Scan(&id)

			if result.Error != nil {
				return result.Error
			}

			if result.RowsAffected != 1 {
				return ErrReconciliationVersionNotFound
			}

			var rows []publicationCorrectionRow

			if err := tx.Raw(
				publicationCorrectionsSQL,
				networkID,
				versionID,
			).Scan(&rows).Error; err != nil {
				return err
			}

			report.Total = int64(len(rows))

			for _, row := range rows {
				if row.EntityKind != "stop" ||
					row.Field != "position" {
					report.Unsupported++
					continue
				}

				base, err := decodeStoredPosition(row.BaseValue)

				if err != nil {
					report.Invalid++
					continue
				}

				if _, err := decodeStoredPosition(
					row.DesiredValue,
				); err != nil {
					report.Invalid++
					continue
				}

				snapshot := PublicationCorrectionRevision{
					OverrideID:    row.ID,
					EntityKind:    row.EntityKind,
					EntityID:      row.EntityID,
					Field:         row.Field,
					Revision:      row.Revision,
					BaseVersionID: row.BaseVersionID,
					BaseValue:     row.BaseValue,
					DesiredValue:  row.DesiredValue,
				}

				if row.StopRowID == "" {
					if row.IgnoredDecisionID != nil {
						snapshot.Disposition = "ignore_missing"
						snapshot.IgnoredDecisionID = row.IgnoredDecisionID
						report.Revisions = append(report.Revisions, snapshot)
						report.IgnoredMissing++
					} else {
						report.Pending++
					}

					continue
				}

				if row.BaseVersionID != versionID {
					report.Pending++
					continue
				}

				if row.Lat == nil || row.Lon == nil {
					report.Invalid++
					continue
				}

				official := Position{
					Lat: *row.Lat,
					Lon: *row.Lon,
				}

				if !official.Valid() || official != base {
					report.Invalid++
					continue
				}

				snapshot.Disposition = "apply"
				report.Revisions = append(report.Revisions, snapshot)
				report.Ready++
			}

			return nil
		},
		&sql.TxOptions{
			Isolation: sql.LevelRepeatableRead,
			ReadOnly:  true,
		},
	)

	if err != nil {
		return nil, err
	}

	return &report, nil
}

const publicationCorrectionsSQL = `
WITH target AS (
    SELECT
        CAST(? AS text) AS network_id,
        CAST(? AS text) AS version_id
),
latest AS (
    SELECT DISTINCT ON (
        o.entity_kind, o.entity_id, o.field
    )
        o.*
    FROM manual_overrides o
    JOIN target p ON p.network_id = o.network_id
    ORDER BY
        o.entity_kind,
        o.entity_id,
        o.field,
        o.revision DESC
)
SELECT
    o.id,
    o.entity_kind,
    o.entity_id,
    o.field,
    o.revision,
    o.base_version_id,
    o.base_value::text AS base_value,
    o.desired_value::text AS desired_value,
    COALESCE(s.id, '') AS stop_row_id,
    s.lat,
    s.lon,
    (
        SELECT d.id
        FROM gtfs_reconciliation_runs r
        JOIN gtfs_reconciliation_items i
          ON i.network_id = r.network_id
         AND i.run_id = r.id
        JOIN gtfs_reconciliation_applications a
          ON a.network_id = r.network_id
         AND a.run_id = r.id
        JOIN gtfs_reconciliation_application_items ai
          ON ai.network_id = a.network_id
         AND ai.run_id = a.run_id
         AND ai.item_id = i.id
        JOIN gtfs_reconciliation_decisions d
          ON d.network_id = ai.network_id
         AND d.run_id = ai.run_id
         AND d.item_id = ai.item_id
         AND d.id = ai.decision_id
        WHERE r.network_id = p.network_id
          AND r.target_version_id = p.version_id
          AND i.override_id = o.id
          AND i.override_revision = o.revision
          AND i.entity_id = o.entity_id
          AND i.base_value = o.base_value
          AND i.desired_value = o.desired_value
          AND i.status = 'orphaned'
          AND i.incoming_value IS NULL
          AND i.effective_value IS NULL
          AND ai.new_override_id IS NULL
          AND d.action = 'ignore_missing'
          AND d.selected_value IS NULL
        ORDER BY r.id, d.id
        LIMIT 1
    ) AS ignored_decision_id
FROM latest o
CROSS JOIN target p
LEFT JOIN stops s
  ON s.feed_version_id = p.version_id
 AND s.stop_id = o.entity_id
 AND o.entity_kind = 'stop'
 AND o.field = 'position'
`
