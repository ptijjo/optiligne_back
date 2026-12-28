package assignments

import (
	"context"
	"errors"
	"fmt"

	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type LegacyMigrationInput struct {
	NetworkID           string
	LegacyVersionID     string
	TargetVersionID     string
	RequestedBy         string
	ExpectedCount       int
	ApprovedTypeChanges []string
}

type LegacyMigrationResult struct {
	Total    int
	Created  int
	Existing int
	Revoked  int
}

type legacyAssignmentRow struct {
	OperatorID   string
	DepotID      string
	OldRouteID   string
	NewRouteID   string
	OldPresent   bool
	NewPresent   bool
	NamesMatch   bool
	OldRouteType int
	NewRouteType int
}

func (r *Repository) MigrateLegacyRGE(
	ctx context.Context,
	in LegacyMigrationInput,
) (*LegacyMigrationResult, error) {
	if !validIdentifier(in.NetworkID, 32) ||
		!validIdentifier(in.LegacyVersionID, 32) ||
		!validIdentifier(in.TargetVersionID, 32) ||
		!validIdentifier(in.RequestedBy, 32) ||
		in.LegacyVersionID == in.TargetVersionID ||
		in.ExpectedCount < 1 ||
		in.ExpectedCount > 10000 {
		return nil, ErrInvalidMigration
	}

	approved := make(map[string]bool)

	for _, routeID := range in.ApprovedTypeChanges {
		if !validIdentifier(routeID, 64) || approved[routeID] {
			return nil, ErrInvalidMigration
		}

		approved[routeID] = true
	}

	result := &LegacyMigrationResult{}

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			if err := lockNetwork(tx, in.NetworkID); err != nil {
				return err
			}

			var network models.Network

			if err := tx.
				Where("id = ?", in.NetworkID).
				Take(&network).Error; err != nil {
				return err
			}

			// Migration volontairement réservée au RGE.
			if network.Code != "rge" {
				return ErrInvalidMigration
			}

			var legacy models.FeedVersion

			err := tx.
				Clauses(clause.Locking{
					Strength: "UPDATE",
				}).
				Where(
					"id = ? AND network_id IS NULL AND active = true",
					in.LegacyVersionID,
				).
				Take(&legacy).Error

			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrInvalidMigration
			}

			if err != nil {
				return err
			}

			target, err := findVersion(
				tx,
				in.NetworkID,
				in.TargetVersionID,
			)
			if err != nil {
				return err
			}

			if target.Active {
				return ErrActiveVersion
			}
			if !target.CanEditDraft() {
				return models.ErrFeedVersionReadOnly
			}

			var rows []legacyAssignmentRow

			if err := tx.Raw(`
				SELECT
					a.operator_id,
					a.depot_id,
					a.route_id AS old_route_id,
					COALESCE(new.route_id, '') AS new_route_id,
					(old.id IS NOT NULL) AS old_present,
					(new.id IS NOT NULL) AS new_present,
					(
						old.short_name IS NOT DISTINCT FROM new.short_name
						AND old.long_name IS NOT DISTINCT FROM new.long_name
					) AS names_match,
					COALESCE(old.route_type, -1) AS old_route_type,
					COALESCE(new.route_type, -1) AS new_route_type
				FROM route_assignments a
				LEFT JOIN routes old
					ON old.feed_version_id = a.feed_version_id
					AND old.route_id = a.route_id
				LEFT JOIN routes new
					ON new.feed_version_id = ?
					AND new.route_id = 'rge:' || a.route_id
				WHERE a.feed_version_id = ?
				ORDER BY a.route_id, a.depot_id, a.id
				LIMIT 10001
			`,
				in.TargetVersionID,
				in.LegacyVersionID,
			).Scan(&rows).Error; err != nil {
				return err
			}

			if len(rows) != in.ExpectedCount {
				return ErrInvalidMigration
			}

			result.Total = len(rows)

			usedApprovals := make(map[string]bool)

			// Valide toutes les correspondances avant
			// d'effectuer la moindre création.
			for _, row := range rows {
				if !row.OldPresent ||
					!row.NewPresent ||
					!row.NamesMatch ||
					row.OldRouteType < 0 ||
					row.NewRouteType < 0 {
					return fmt.Errorf(
						"%w: %s",
						ErrMigrationReviewRequired,
						row.OldRouteID,
					)
				}

				if row.OldRouteType != row.NewRouteType {
					schoolTypeChange :=
						row.OldRouteType == 712 &&
							row.NewRouteType == 713

					if !schoolTypeChange ||
						!approved[row.NewRouteID] {
						return fmt.Errorf(
							"%w: %s",
							ErrMigrationReviewRequired,
							row.OldRouteID,
						)
					}

					usedApprovals[row.NewRouteID] = true
				}
			}

			if len(usedApprovals) != len(approved) {
				return ErrInvalidMigration
			}

			repo := NewRepository(tx)

			for _, row := range rows {
				_, err := repo.Create(ctx, CreateInput{
					NetworkID:  in.NetworkID,
					VersionID:  in.TargetVersionID,
					RouteID:    row.NewRouteID,
					OperatorID: row.OperatorID,
					DepotID:    row.DepotID,
					CreatedBy:  in.RequestedBy,
				})

				if err == nil {
					result.Created++
					continue
				}

				if !errors.Is(err, ErrAlreadyAssigned) {
					return err
				}

				var existing models.NetworkRouteAssignment

				if err := tx.
					Where(`
						network_id = ?
						AND route_id = ?
						AND operator_id = ?
						AND depot_id = ?
					`,
						in.NetworkID,
						row.NewRouteID,
						row.OperatorID,
						row.DepotID,
					).
					Take(&existing).Error; err != nil {
					return err
				}

				if existing.RevokedAt != nil {
					result.Revoked++
				} else {
					result.Existing++
				}
			}

			return nil
		},
	)

	if err != nil {
		return nil, err
	}

	return result, nil
}
