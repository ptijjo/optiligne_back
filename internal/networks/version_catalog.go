package networks

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"
)

const catalogPageSize = 50

var (
	ErrVersionNotFound = errors.New("version_not_found")
	ErrRouteNotFound   = errors.New("route_not_found")
	ErrInvalidCatalog  = errors.New("invalid_catalog_request")
)

type VersionRoute struct {
	RouteID   string `json:"route_id"`
	ShortName string `json:"short_name"`
	LongName  string `json:"long_name"`
	RouteType int    `json:"route_type"`
	TripCount int64  `json:"trip_count"`
}

type VersionTrip struct {
	TripID    string `json:"trip_id"`
	Headsign  string `json:"headsign"`
	ShapeID   string `json:"shape_id"`
	ServiceID string `json:"service_id"`
}

type CatalogPage[T any] struct {
	Items   []T  `json:"items"`
	HasMore bool `json:"has_more"`
}

type VersionCatalog struct {
	db *gorm.DB
}

func NewVersionCatalog(db *gorm.DB) *VersionCatalog {
	return &VersionCatalog{db: db}
}

func (r *VersionCatalog) requireVersion(
	ctx context.Context,
	networkID string,
	versionID string,
) error {
	var count int64

	err := r.db.WithContext(ctx).
		Table("feed_versions").
		Where(
			"network_id = ? AND id = ?",
			networkID,
			versionID,
		).
		Count(&count).Error

	if err != nil {
		return err
	}

	if count == 0 {
		return ErrVersionNotFound
	}

	return nil
}

func (r *VersionCatalog) ListRoutes(
	ctx context.Context,
	networkID string,
	versionID string,
	query string,
	offset int,
) (CatalogPage[VersionRoute], error) {
	out := CatalogPage[VersionRoute]{
		Items: make([]VersionRoute, 0),
	}

	query = strings.TrimSpace(query)

	if offset < 0 || offset > 100000 || len(query) > 200 {
		return out, ErrInvalidCatalog
	}

	if err := r.requireVersion(
		ctx, networkID, versionID,
	); err != nil {
		return out, err
	}

	q := r.db.WithContext(ctx).
		Table("routes AS r").
		Select(`
			r.route_id,
			COALESCE(r.short_name, '') AS short_name,
			COALESCE(r.long_name, '') AS long_name,
			COALESCE(r.route_type, 0) AS route_type,
			(
				SELECT COUNT(*)
				FROM trips t
				WHERE t.feed_version_id = r.feed_version_id
				  AND t.route_id = r.route_id
			) AS trip_count
		`).
		Where("r.feed_version_id = ?", versionID)

	if query != "" {
		pattern := "%" + query + "%"

		q = q.Where(
			`(r.short_name ILIKE ?
			  OR r.long_name ILIKE ?
			  OR r.route_id ILIKE ?)`,
			pattern,
			pattern,
			pattern,
		)
	}

	err := q.
		Order("r.short_name, r.route_id").
		Offset(offset).
		Limit(catalogPageSize + 1).
		Scan(&out.Items).Error

	if err != nil {
		return out, err
	}

	if len(out.Items) > catalogPageSize {
		out.HasMore = true
		out.Items = out.Items[:catalogPageSize]
	}

	return out, nil
}

func (r *VersionCatalog) ListTrips(
	ctx context.Context,
	networkID string,
	versionID string,
	routeID string,
	offset int,
) (CatalogPage[VersionTrip], error) {
	out := CatalogPage[VersionTrip]{
		Items: make([]VersionTrip, 0),
	}

	if strings.TrimSpace(routeID) == "" ||
		offset < 0 ||
		offset > 100000 {
		return out, ErrInvalidCatalog
	}

	if err := r.requireVersion(
		ctx, networkID, versionID,
	); err != nil {
		return out, err
	}

	var count int64

	err := r.db.WithContext(ctx).
		Table("routes").
		Where(
			"feed_version_id = ? AND route_id = ?",
			versionID,
			routeID,
		).
		Count(&count).Error

	if err != nil {
		return out, err
	}

	if count == 0 {
		return out, ErrRouteNotFound
	}

	err = r.db.WithContext(ctx).
		Table("trips").
		Select(`
			trip_id,
			COALESCE(headsign, '') AS headsign,
			COALESCE(shape_id, '') AS shape_id,
			COALESCE(service_id, '') AS service_id
		`).
		Where(
			"feed_version_id = ? AND route_id = ?",
			versionID,
			routeID,
		).
		Order("trip_id").
		Offset(offset).
		Limit(catalogPageSize + 1).
		Scan(&out.Items).Error

	if err != nil {
		return out, err
	}

	if len(out.Items) > catalogPageSize {
		out.HasMore = true
		out.Items = out.Items[:catalogPageSize]
	}

	return out, nil
}
