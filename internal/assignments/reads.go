package assignments

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
)

const assignmentHistoryPageSize = 50

type AssignmentEvent struct {
	Revision    int64     `json:"revision"`
	Action      string    `json:"action"`
	RequestedBy string    `json:"requestedBy"`
	Reason      *string   `json:"reason"`
	CreatedAt   time.Time `json:"createdAt"`
}

type AssignmentHistoryPage struct {
	Items   []AssignmentEvent `json:"items"`
	Offset  int               `json:"offset"`
	HasMore bool              `json:"hasMore"`
}

type AssignmentOption struct {
	OperatorID   string `json:"operatorId"`
	OperatorCode string `json:"operatorCode"`
	OperatorName string `json:"operatorName"`
	DepotID      string `json:"depotId"`
	DepotCode    string `json:"depotCode"`
	DepotName    string `json:"depotName"`
}

type AssignmentOptionsPage struct {
	Items   []AssignmentOption `json:"items"`
	Offset  int                `json:"offset"`
	HasMore bool               `json:"hasMore"`
}

func (r *Repository) ListHistory(
	ctx context.Context,
	networkID string,
	assignmentID string,
	offset int,
) (*AssignmentHistoryPage, error) {
	if !validIdentifier(networkID, 32) ||
		!validIdentifier(assignmentID, 32) ||
		offset < 0 ||
		offset > 10000 {
		return nil, ErrInvalidAssignment
	}

	page := &AssignmentHistoryPage{
		Items:  make([]AssignmentEvent, 0),
		Offset: offset,
	}

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			var assignment models.NetworkRouteAssignment

			err := tx.
				Select("id").
				Where(
					"network_id = ? AND id = ?",
					networkID,
					assignmentID,
				).
				Take(&assignment).Error

			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrAssignmentNotFound
			}

			if err != nil {
				return err
			}

			if err := tx.Raw(`
				SELECT
					revision,
					action,
					requested_by,
					reason,
					created_at
				FROM network_route_assignment_events
				WHERE network_id = ?
					AND assignment_id = ?
				ORDER BY revision DESC
				LIMIT ? OFFSET ?
			`,
				networkID,
				assignmentID,
				assignmentHistoryPageSize+1,
				offset,
			).Scan(&page.Items).Error; err != nil {
				return err
			}

			if len(page.Items) > assignmentHistoryPageSize {
				page.HasMore = true
				page.Items = page.Items[:assignmentHistoryPageSize]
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

	return page, nil
}

func (r *Repository) ListOptions(
	ctx context.Context,
	networkID string,
	offset int,
) (*AssignmentOptionsPage, error) {
	if !validIdentifier(networkID, 32) ||
		offset < 0 ||
		offset > 10000 {
		return nil, ErrInvalidAssignment
	}

	page := &AssignmentOptionsPage{
		Items:  make([]AssignmentOption, 0),
		Offset: offset,
	}

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			var network models.Network

			err := tx.
				Select("id").
				Where("id = ?", networkID).
				Take(&network).Error

			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNetworkNotFound
			}

			if err != nil {
				return err
			}

			if err := tx.Raw(`
				SELECT
					o.id AS operator_id,
					o.code AS operator_code,
					o.name AS operator_name,
					d.id AS depot_id,
					d.code AS depot_code,
					d.name AS depot_name
				FROM operators o
				JOIN depots d
					ON d.operator_id = o.id
				ORDER BY
					o.name,
					o.id,
					d.name,
					d.id
				LIMIT ? OFFSET ?
			`,
				assignmentPageSize+1,
				offset,
			).Scan(&page.Items).Error; err != nil {
				return err
			}

			if len(page.Items) > assignmentPageSize {
				page.HasMore = true
				page.Items = page.Items[:assignmentPageSize]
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

	return page, nil
}
