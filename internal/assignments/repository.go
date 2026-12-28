package assignments

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const assignmentPageSize = 100

type Repository struct {
	db *gorm.DB
}

type CreateInput struct {
	NetworkID  string
	VersionID  string
	RouteID    string
	OperatorID string
	DepotID    string
	CreatedBy  string
}

type AssignmentView struct {
	models.NetworkRouteAssignment `gorm:"embedded"`

	RoutePresent   bool
	RouteShortName string
	RouteLongName  string
	OperatorCode   string
	OperatorName   string
	DepotCode      string
	DepotName      string
}

type AssignmentPage struct {
	Items   []AssignmentView
	Offset  int
	HasMore bool
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func validIdentifier(value string, maxLength int) bool {
	return value != "" &&
		utf8.ValidString(value) &&
		strings.TrimSpace(value) == value &&
		strings.IndexByte(value, 0) < 0 &&
		utf8.RuneCountInString(value) <= maxLength
}

func (in CreateInput) Valid() bool {
	return validIdentifier(in.NetworkID, 32) &&
		validIdentifier(in.VersionID, 32) &&
		validIdentifier(in.RouteID, 64) &&
		validIdentifier(in.OperatorID, 32) &&
		validIdentifier(in.DepotID, 32) &&
		validIdentifier(in.CreatedBy, 32)
}

func (r *Repository) Create(
	ctx context.Context,
	in CreateInput,
) (*models.NetworkRouteAssignment, error) {
	if !in.Valid() {
		return nil, ErrInvalidAssignment
	}

	var assignment models.NetworkRouteAssignment

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			// Même verrou réseau que le moteur
			// de corrections et de réconciliation.
			var network models.Network

			err := tx.
				Select("id").
				Clauses(clause.Locking{
					Strength: "UPDATE",
				}).
				Where("id = ?", in.NetworkID).
				Take(&network).Error

			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNetworkNotFound
			}

			if err != nil {
				return err
			}

			version, err := findVersion(
				tx,
				in.NetworkID,
				in.VersionID,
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

			var routeCount int64

			if err := tx.Model(&models.Route{}).
				Where(
					"feed_version_id = ? AND route_id = ?",
					in.VersionID,
					in.RouteID,
				).
				Count(&routeCount).Error; err != nil {
				return err
			}

			if routeCount != 1 {
				return ErrRouteNotFound
			}

			var depotCount int64

			if err := tx.Raw(`
				SELECT COUNT(*)
				FROM depots d
				JOIN operators o
					ON o.id = d.operator_id
				WHERE d.id = ?
					AND o.id = ?
			`,
				in.DepotID,
				in.OperatorID,
			).Scan(&depotCount).Error; err != nil {
				return err
			}

			if depotCount != 1 {
				return ErrInvalidDepot
			}

			assignment = models.NetworkRouteAssignment{
				ID:         id.New(),
				NetworkID:  in.NetworkID,
				RouteID:    in.RouteID,
				OperatorID: in.OperatorID,
				DepotID:    in.DepotID,
				CreatedBy:  in.CreatedBy,
				Revision:   1,
			}

			result := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{
					{Name: "network_id"},
					{Name: "route_id"},
					{Name: "operator_id"},
					{Name: "depot_id"},
				},
				DoNothing: true,
			}).Create(&assignment)

			if result.Error != nil {
				return result.Error
			}

			if result.RowsAffected == 0 {
				return ErrAlreadyAssigned
			}

			return recordAssignmentEvent(
				tx,
				assignment,
				"created",
				in.CreatedBy,
				nil,
			)
		},
	)

	if err != nil {
		return nil, err
	}

	return &assignment, nil
}

func findVersion(
	tx *gorm.DB,
	networkID string,
	versionID string,
) (*models.FeedVersionProvenance, error) {
	var version models.FeedVersionProvenance

	err := tx.
		Select("id", "active", "kind").
		Where(
			"id = ? AND network_id = ?",
			versionID,
			networkID,
		).
		Take(&version).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrVersionNotFound
	}

	if err != nil {
		return nil, err
	}

	return &version, nil
}

func (r *Repository) ListForVersion(
	ctx context.Context,
	networkID string,
	versionID string,
	offset int,
) (*AssignmentPage, error) {
	if !validIdentifier(networkID, 32) ||
		!validIdentifier(versionID, 32) ||
		offset < 0 ||
		offset > 10000 {
		return nil, ErrInvalidAssignment
	}

	page := &AssignmentPage{
		Items:  make([]AssignmentView, 0),
		Offset: offset,
	}

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			if _, err := findVersion(
				tx,
				networkID,
				versionID,
			); err != nil {
				return err
			}

			if err := tx.Raw(`
    SELECT
        a.*,
        (r.id IS NOT NULL) AS route_present,
        COALESCE(r.short_name, '') AS route_short_name,
        COALESCE(r.long_name, '') AS route_long_name,
        COALESCE(o.code, '') AS operator_code,
        COALESCE(o.name, '') AS operator_name,
        COALESCE(d.code, '') AS depot_code,
        COALESCE(d.name, '') AS depot_name
    FROM network_route_assignments a

    LEFT JOIN routes r
        ON r.feed_version_id = ?
        AND r.route_id = a.route_id

    JOIN operators o
        ON o.id = a.operator_id

    JOIN depots d
        ON d.id = a.depot_id
        AND d.operator_id = a.operator_id

    WHERE a.network_id = ?

    ORDER BY
        a.route_id,
        a.operator_id,
        a.depot_id,
        a.id

    LIMIT ? OFFSET ?
`,
				versionID,
				networkID,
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
