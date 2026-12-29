package scope

import (
	"context"
	"errors"

	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/gorm"
)

var (
	ErrActiveEntityNotFound  = errors.New("active entity not found in scope")
	ErrActiveEntityAmbiguous = errors.New("active entity is ambiguous in scope")
)

// Only the existing legacy feed and sealed effective publications may
// supply the operational catalogue. An official feed is not a publication.
const activeFeedPredicate = `
	fv.active = true
	AND (
		(fv.kind = 'legacy' AND fv.network_id IS NULL AND NOT EXISTS (
            SELECT 1 FROM feed_versions published
            JOIN networks n ON n.id = published.network_id
            WHERE published.active AND published.kind = 'effective'
              AND published.sealed_at IS NOT NULL
              AND (left(r.route_id, length(n.code) + 1) = n.code || ':'
                   OR (n.code = 'rge' AND r.route_id ~ '^[0-9]+$'))
        ))
		OR (
			fv.kind = 'effective'
			AND fv.network_id IS NOT NULL
			AND fv.sealed_at IS NOT NULL
		)
	)
`

// EXISTS avoids multiplying a line or trip when more than one selected depot
// serves that line. It uses the frozen, versioned assignments, not drafts.
const activeRouteAssignmentPredicate = `
	EXISTS (
		SELECT 1
		FROM route_assignments a
		JOIN operators o ON o.id = a.operator_id
		JOIN depots d ON d.id = a.depot_id
			AND d.operator_id = a.operator_id
		WHERE a.feed_version_id = r.feed_version_id
			AND a.route_id = r.route_id
			AND o.code = ?
			AND d.code IN ?
	)
`

const activeRoutesSQL = `
	SELECT r.*
	FROM routes r
	JOIN feed_versions fv ON fv.id = r.feed_version_id
	WHERE ` + activeFeedPredicate + ` AND ` + activeRouteAssignmentPredicate

// ListActiveRoutes returns the combined operational catalogue for a depot
// scope. IDs are still the external GTFS IDs, so duplicates across eligible
// active versions must fail closed instead of creating ambiguous links.
func ListActiveRoutes(ctx context.Context, db *gorm.DB, operatorCode string, depotCodes []string) ([]models.Route, error) {
	out := make([]models.Route, 0)
	if operatorCode == "" || len(depotCodes) == 0 {
		return out, nil
	}
	err := db.WithContext(ctx).Raw(
		activeRoutesSQL+" ORDER BY r.short_name, r.route_id, r.feed_version_id",
		operatorCode, depotCodes,
	).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(out))
	for _, route := range out {
		if seen[route.RouteID] {
			return nil, ErrActiveEntityAmbiguous
		}
		seen[route.RouteID] = true
	}
	return out, nil
}

// ResolveActiveRoute identifies precisely one authorized active version.
func ResolveActiveRoute(ctx context.Context, db *gorm.DB, operatorCode string, depotCodes []string, routeID string) (*models.Route, error) {
	if operatorCode == "" || len(depotCodes) == 0 || routeID == "" {
		return nil, ErrActiveEntityNotFound
	}
	var routes []models.Route
	err := db.WithContext(ctx).Raw(
		activeRoutesSQL+" AND r.route_id = ? ORDER BY r.feed_version_id LIMIT 2",
		operatorCode, depotCodes, routeID,
	).Scan(&routes).Error
	if err != nil {
		return nil, err
	}
	switch len(routes) {
	case 0:
		return nil, ErrActiveEntityNotFound
	case 1:
		return &routes[0], nil
	default:
		return nil, ErrActiveEntityAmbiguous
	}
}

type ActiveTrip struct {
	FeedKind      models.FeedVersionKind
	ServiceID     string
	FeedVersionID string
	TripID        string
	RouteID       string
	ShapeID       string
	RouteType     int
}

// VerifyActiveTripIDs rejects catalogue links whose external trip IDs would
// resolve to more than one active, authorized version.
func VerifyActiveTripIDs(ctx context.Context, db *gorm.DB, operatorCode string, depotCodes []string, tripIDs []string) error {
	if len(tripIDs) == 0 {
		return nil
	}
	if operatorCode == "" || len(depotCodes) == 0 {
		return ErrActiveEntityNotFound
	}
	for start := 0; start < len(tripIDs); start += 500 {
		end := start + 500
		if end > len(tripIDs) {
			end = len(tripIDs)
		}
		var duplicates []string
		err := db.WithContext(ctx).Raw(`
			SELECT t.trip_id
			FROM trips t
			JOIN routes r ON r.feed_version_id = t.feed_version_id
				AND r.route_id = t.route_id
			JOIN feed_versions fv ON fv.id = t.feed_version_id
			WHERE `+activeFeedPredicate+`
			AND `+activeRouteAssignmentPredicate+`
			AND t.trip_id IN ?
			GROUP BY t.trip_id
			HAVING COUNT(*) > 1
			LIMIT 1
		`, operatorCode, depotCodes, tripIDs[start:end]).Scan(&duplicates).Error
		if err != nil {
			return err
		}
		if len(duplicates) != 0 {
			return ErrActiveEntityAmbiguous
		}
	}
	return nil
}

// ResolveActiveTrip binds a trip to its authorized route and version in a
// single SQL statement. Subsequent reads must use the returned version ID.
func ResolveActiveTrip(ctx context.Context, db *gorm.DB, operatorCode string, depotCodes []string, tripID string) (*ActiveTrip, error) {
	if operatorCode == "" || len(depotCodes) == 0 || tripID == "" {
		return nil, ErrActiveEntityNotFound
	}
	var trips []ActiveTrip
	err := db.WithContext(ctx).Raw(`
		SELECT t.feed_version_id, t.trip_id, t.route_id, t.shape_id, r.route_type,
			fv.kind AS feed_kind, t.service_id
		FROM trips t
		JOIN routes r ON r.feed_version_id = t.feed_version_id
			AND r.route_id = t.route_id
		JOIN feed_versions fv ON fv.id = t.feed_version_id
		WHERE `+activeFeedPredicate+`
		AND `+activeRouteAssignmentPredicate+`
		AND t.trip_id = ?
		ORDER BY t.feed_version_id
		LIMIT 2
	`, operatorCode, depotCodes, tripID).Scan(&trips).Error
	if err != nil {
		return nil, err
	}
	switch len(trips) {
	case 0:
		return nil, ErrActiveEntityNotFound
	case 1:
		return &trips[0], nil
	default:
		return nil, ErrActiveEntityAmbiguous
	}
}
