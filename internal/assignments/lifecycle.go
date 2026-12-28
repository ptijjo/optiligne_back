package assignments

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func recordAssignmentEvent(
	tx *gorm.DB,
	assignment models.NetworkRouteAssignment,
	action string,
	actor string,
	reason *string,
) error {
	return tx.Exec(`
		INSERT INTO network_route_assignment_events (
			network_id,
			assignment_id,
			revision,
			action,
			requested_by,
			reason
		)
		VALUES (?, ?, ?, ?, ?, ?)
	`,
		assignment.NetworkID,
		assignment.ID,
		assignment.Revision,
		action,
		actor,
		reason,
	).Error
}

func (r *Repository) Revoke(
	ctx context.Context,
	networkID, assignmentID, actor, reason string,
	expectedRevision int64,
) (*models.NetworkRouteAssignment, error) {
	return r.changeState(
		ctx,
		networkID,
		"",
		assignmentID,
		actor,
		reason,
		expectedRevision,
		false,
	)
}

func (r *Repository) Restore(
	ctx context.Context,
	networkID, versionID, assignmentID, actor, reason string,
	expectedRevision int64,
) (*models.NetworkRouteAssignment, error) {
	if !validIdentifier(versionID, 32) {
		return nil, ErrInvalidAssignment
	}

	return r.changeState(
		ctx,
		networkID,
		versionID,
		assignmentID,
		actor,
		reason,
		expectedRevision,
		true,
	)
}

func (r *Repository) changeState(
	ctx context.Context,
	networkID string,
	versionID string,
	assignmentID string,
	actor string,
	reason string,
	expectedRevision int64,
	restore bool,
) (*models.NetworkRouteAssignment, error) {
	reason = strings.TrimSpace(reason)

	if !validIdentifier(networkID, 32) ||
		!validIdentifier(assignmentID, 32) ||
		!validIdentifier(actor, 32) ||
		reason == "" ||
		!utf8.ValidString(reason) ||
		utf8.RuneCountInString(reason) > 500 ||
		strings.IndexByte(reason, 0) >= 0 ||
		expectedRevision < 1 {
		return nil, ErrInvalidAssignment
	}

	var assignment models.NetworkRouteAssignment

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			if err := lockNetwork(tx, networkID); err != nil {
				return err
			}

			err := tx.
				Clauses(clause.Locking{
					Strength: "UPDATE",
				}).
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

			if assignment.Revision != expectedRevision {
				return ErrRevisionConflict
			}

			now := time.Now().UTC()

			updates := map[string]any{
				"revision":   assignment.Revision + 1,
				"updated_at": now,
			}

			action := "revoked"

			if restore {
				if assignment.RevokedAt == nil {
					return ErrAssignmentState
				}

				version, err := findVersion(
					tx,
					networkID,
					versionID,
				)
				if err != nil {
					return err
				}

				if version.Active {
					return ErrActiveVersion
				}
				if !version.CanEditDraft() {
					return models.ErrFeedVersionReadOnly
				}

				var count int64

				if err := tx.Model(&models.Route{}).
					Where(
						"feed_version_id = ? AND route_id = ?",
						versionID,
						assignment.RouteID,
					).
					Count(&count).Error; err != nil {
					return err
				}

				if count != 1 {
					return ErrRouteNotFound
				}

				updates["revoked_at"] = nil
				updates["revoked_by"] = nil
				action = "restored"
			} else {
				if assignment.RevokedAt != nil {
					return ErrAssignmentState
				}

				updates["revoked_at"] = now
				updates["revoked_by"] = actor
			}

			result := tx.
				Model(&models.NetworkRouteAssignment{}).
				Where(
					"network_id = ? AND id = ? AND revision = ?",
					networkID,
					assignmentID,
					expectedRevision,
				).
				Updates(updates)

			if result.Error != nil {
				return result.Error
			}

			if result.RowsAffected != 1 {
				return ErrRevisionConflict
			}

			var refreshed models.NetworkRouteAssignment

			if err := tx.
				Where(
					"network_id = ? AND id = ?",
					networkID,
					assignmentID,
				).
				Take(&refreshed).Error; err != nil {
				return err
			}

			assignment = refreshed

			return recordAssignmentEvent(
				tx,
				assignment,
				action,
				actor,
				&reason,
			)
		},
	)

	if err != nil {
		return nil, err
	}

	return &assignment, nil
}

func lockNetwork(tx *gorm.DB, networkID string) error {
	var network models.Network

	err := tx.
		Select("id").
		Clauses(clause.Locking{
			Strength: "UPDATE",
		}).
		Where("id = ?", networkID).
		Take(&network).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNetworkNotFound
	}

	return err
}
