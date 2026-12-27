package overrides

import (
	"context"
	"database/sql"
	"strings"

	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
)

const (
	ReconciliationRunPageSize  = 20
	ReconciliationItemPageSize = 50
	maxReconciliationOffset    = 10000
)

const reconciliationSummarySQL = `
    SELECT
        r.id,
        r.network_id,
        r.target_version_id,
        r.requested_by,
        r.created_at,
        a.created_at AS applied_at,
        a.requested_by AS applied_by,
        stats.*
    FROM gtfs_reconciliation_runs r
    LEFT JOIN gtfs_reconciliation_applications a
        ON a.network_id = r.network_id
        AND a.run_id = r.id
    CROSS JOIN LATERAL (
        SELECT
            COUNT(*) AS total,
            COUNT(*) FILTER (
                WHERE i.status = 'preserved'
            ) AS preserved,
            COUNT(*) FILTER (
                WHERE i.status = 'integrated'
            ) AS integrated,
            COUNT(*) FILTER (
                WHERE i.status = 'conflict'
            ) AS conflicts,
            COUNT(*) FILTER (
                WHERE i.status = 'orphaned'
            ) AS orphaned,
            COUNT(*) FILTER (
                WHERE i.status = 'no_correction'
            ) AS no_correction,
            COUNT(*) FILTER (
                WHERE i.status IN ('conflict', 'orphaned')
                  AND NOT EXISTS (
                      SELECT 1
                      FROM gtfs_reconciliation_decisions d
                      WHERE d.network_id = i.network_id
                        AND d.run_id = i.run_id
                        AND d.item_id = i.id
                  )
            ) AS unresolved
        FROM gtfs_reconciliation_items i
        WHERE i.run_id = r.id
          AND i.network_id = r.network_id
    ) stats
`

func (r *Repository) ListReconciliationRuns(
	ctx context.Context,
	networkID string,
	targetVersionID string,
	offset int,
) (*ReconciliationRunPage, error) {
	if strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(targetVersionID) == "" ||
		offset < 0 ||
		offset > maxReconciliationOffset {
		return nil, ErrInvalidReconciliation
	}

	var count int64

	err := r.db.WithContext(ctx).
		Model(&models.FeedVersion{}).
		Where(
			"network_id = ? AND id = ?",
			networkID,
			targetVersionID,
		).
		Count(&count).Error

	if err != nil {
		return nil, err
	}

	if count == 0 {
		return nil, ErrReconciliationVersionNotFound
	}

	items := make([]ReconciliationRunSummary, 0)

	err = r.db.WithContext(ctx).Raw(
		reconciliationSummarySQL+`
            WHERE r.network_id = ?
              AND r.target_version_id = ?
            ORDER BY r.created_at DESC, r.id DESC
            LIMIT ? OFFSET ?
        `,
		networkID,
		targetVersionID,
		ReconciliationRunPageSize+1,
		offset,
	).Scan(&items).Error

	if err != nil {
		return nil, err
	}

	hasMore := len(items) > ReconciliationRunPageSize

	if hasMore {
		items = items[:ReconciliationRunPageSize]
	}

	return &ReconciliationRunPage{
		Items:   items,
		Offset:  offset,
		HasMore: hasMore,
	}, nil
}

type reconciliationItemRow struct {
	models.GTFSReconciliationItem `gorm:"embedded"`

	StopName      string
	BaseVersionID string

	LatestDecisionID            string
	LatestDecisionRevision      int64
	LatestDecisionAction        string
	LatestDecisionSelectedValue *string
	LatestDecisionRequestedBy   string

	NewOverrideID *string
}

func (r *Repository) GetReconciliationRun(
	ctx context.Context,
	networkID string,
	runID string,
	offset int,
) (*ReconciliationRunDetails, error) {
	if strings.TrimSpace(networkID) == "" ||
		strings.TrimSpace(runID) == "" ||
		offset < 0 ||
		offset > maxReconciliationOffset {
		return nil, ErrInvalidReconciliation
	}

	out := ReconciliationRunDetails{
		Items:  make([]ReconciliationItemView, 0),
		Offset: offset,
	}

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			result := tx.Raw(
				reconciliationSummarySQL+`
                    WHERE r.network_id = ?
                      AND r.id = ?
                `,
				networkID,
				runID,
			).Scan(&out.Run)

			if result.Error != nil {
				return result.Error
			}

			if result.RowsAffected == 0 {
				return ErrReconciliationRunNotFound
			}

			var rows []reconciliationItemRow

			err := tx.Raw(`
                SELECT
                    i.*,
                    source.base_version_id,
                    COALESCE(
                        incoming.name,
                        base.name,
                        i.entity_id
                    ) AS stop_name,
                    COALESCE(
                        d.id, ''
                    ) AS latest_decision_id,
                    COALESCE(
                        d.revision, 0
                    ) AS latest_decision_revision,
                    COALESCE(
                        d.action, ''
                    ) AS latest_decision_action,
                    d.selected_value::text
                        AS latest_decision_selected_value,
                    COALESCE(
                        d.requested_by, ''
                    ) AS latest_decision_requested_by,
                    applied.new_override_id
                FROM gtfs_reconciliation_items i
                JOIN gtfs_reconciliation_runs r
                    ON r.id = i.run_id
                    AND r.network_id = i.network_id
                JOIN manual_overrides source
                    ON source.id = i.override_id
                    AND source.network_id = i.network_id
                LEFT JOIN stops incoming
                    ON incoming.feed_version_id = r.target_version_id
                    AND incoming.stop_id = i.entity_id
                LEFT JOIN stops base
                    ON base.feed_version_id = source.base_version_id
                    AND base.stop_id = i.entity_id
                LEFT JOIN LATERAL (
                    SELECT
                        id,
                        revision,
                        action,
                        selected_value,
                        requested_by
                    FROM gtfs_reconciliation_decisions
                    WHERE network_id = i.network_id
                        AND run_id = i.run_id
                        AND item_id = i.id
                    ORDER BY revision DESC
                    LIMIT 1
                ) d ON TRUE
                LEFT JOIN gtfs_reconciliation_application_items applied
                    ON applied.network_id = i.network_id
                    AND applied.run_id = i.run_id
                    AND applied.item_id = i.id
                WHERE i.network_id = ?
                    AND i.run_id = ?
                ORDER BY i.entity_id, i.id
                LIMIT ? OFFSET ?
            `,
				networkID,
				runID,
				ReconciliationItemPageSize+1,
				offset,
			).Scan(&rows).Error

			if err != nil {
				return err
			}

			out.HasMore = len(rows) > ReconciliationItemPageSize

			if out.HasMore {
				rows = rows[:ReconciliationItemPageSize]
			}

			for _, row := range rows {
				item, err := toReconciliationItemView(row)
				if err != nil {
					return err
				}

				out.Items = append(out.Items, item)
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

	return &out, nil
}

func toReconciliationItemView(
	row reconciliationItemRow,
) (ReconciliationItemView, error) {
	base, err := decodeStoredPosition(row.BaseValue)
	if err != nil {
		return ReconciliationItemView{}, err
	}

	desired, err := decodeStoredPosition(row.DesiredValue)
	if err != nil {
		return ReconciliationItemView{}, err
	}

	incoming, err := decodeReportOptionalPosition(
		row.IncomingValue,
	)
	if err != nil {
		return ReconciliationItemView{}, err
	}

	effective, err := decodeReportOptionalPosition(
		row.EffectiveValue,
	)
	if err != nil {
		return ReconciliationItemView{}, err
	}

	out := ReconciliationItemView{
		ID:               row.ID,
		StopID:           row.EntityID,
		StopName:         row.StopName,
		BaseVersionID:    row.BaseVersionID,
		OverrideRevision: row.OverrideRevision,
		Status:           ReconciliationStatus(row.Status),
		Base:             base,
		Desired:          desired,
		Incoming:         incoming,
		Effective:        effective,
		NewOverrideID:    row.NewOverrideID,
	}

	if row.LatestDecisionID != "" {
		selected, err := decodeReportOptionalPosition(
			row.LatestDecisionSelectedValue,
		)
		if err != nil {
			return ReconciliationItemView{}, err
		}

		out.Decision = &ReconciliationDecisionView{
			ID:            row.LatestDecisionID,
			Revision:      row.LatestDecisionRevision,
			Action:        ReconciliationChoice(row.LatestDecisionAction),
			SelectedValue: selected,
			RequestedBy:   row.LatestDecisionRequestedBy,
		}
	}

	return out, nil
}

func decodeReportOptionalPosition(
	value *string,
) (*Position, error) {
	if value == nil {
		return nil, nil
	}

	position, err := decodeStoredPosition(*value)
	if err != nil {
		return nil, err
	}

	return &position, nil
}
