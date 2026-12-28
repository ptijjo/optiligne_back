package admin

import (
	"context"

	"github.com/ptijjo/optiligne_back/internal/admin/dto"
	"github.com/ptijjo/optiligne_back/internal/catalog"
	"github.com/ptijjo/optiligne_back/internal/gtfs"
	guidancedto "github.com/ptijjo/optiligne_back/internal/guidance/dto"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/scope"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/gorm"
)

type draftRow struct {
	RouteID     string
	ShortName   string
	LongName    string
	RouteType   int
	TripID      string
	ShapeID     string
	FeedID      string
	FeedVersion string
}

// Store lit / écrit le brouillon éditeur.
type Store interface {
	// CheckLegacySuperadmin verifies the live account and explicit global grant.
	CheckLegacySuperadmin(ctx context.Context, actor string) error
	// WithLegacyEdit verrouille le feed legacy pendant toute la modification.
	WithLegacyEdit(ctx context.Context, edit func(Store) error) error
	LoadDraft(ctx context.Context, operatorCode, depotCode, routeID, tripID string) (*dto.Draft, error)
	SearchStops(ctx context.Context, query string, limit int) ([]dto.StopHit, error)
	UpdateStop(ctx context.Context, feedID, stopID string, lat, lng float64) error
	UpdateRouteType(ctx context.Context, feedID, routeID string, routeType int) error
	UpsertStop(ctx context.Context, feedID string, stop dto.EditorStop) error
	UpdateShape(ctx context.Context, feedID, shapeID string, pts []gtfs.ShapePoint) error
	ListSiblingShapeIDs(ctx context.Context, feedID, routeID, tripID string) ([]string, error)
	ListSiblingTripIDs(ctx context.Context, feedID, routeID, tripID string) ([]string, error)
	ListTripStopTimes(ctx context.Context, feedID, tripID string) ([]dto.TimedStop, error)
	ReplaceTripStopTimes(ctx context.Context, feedID, tripID string, stops []dto.TimedStop) error
	RebuildFracsForTrips(ctx context.Context, feedID string, tripIDs []string) error
	RecomputeFracs(ctx context.Context, feedID string, shapeIDs []string) error
	ResolveScope(ctx context.Context, operatorCode, depotCode string) (*ScopeInfo, error)
	CreateRoute(ctx context.Context, in CreateRouteInput) error
}

// ScopeInfo est le contexte feed + affectation pour créer une ligne.
type ScopeInfo struct {
	FeedID      string
	FeedVersion string
	OperatorID  string
	DepotID     string
	AgencyID    string
	ServiceID   string
}

// CreateRouteInput est le bundle PostGIS pour une nouvelle ligne.
type CreateRouteInput struct {
	FeedID      string
	OperatorID  string
	DepotID     string
	AgencyID    string
	RouteID     string
	ShortName   string
	LongName    string
	RouteType   int
	ShapeID     string
	Stops       []dto.EditorStop
	ShapePoints []gtfs.ShapePoint
	Calendar    CalendarInput
	Trips       []TripInput
}

// CalendarInput est un calendrier GTFS à créer.
type CalendarInput struct {
	ServiceID string
	Monday    bool
	Tuesday   bool
	Wednesday bool
	Thursday  bool
	Friday    bool
	Saturday  bool
	Sunday    bool
	StartDate string
	EndDate   string
}

// TripInput est une course avec horaires.
type TripInput struct {
	TripID   string
	Headsign string
	Timed    []dto.TimedStop
}

// Repository GORM + PostGIS.
type Repository struct {
	db           *gorm.DB
	legacyFeedID string // renseigné uniquement dans la transaction de modification
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) LoadDraft(ctx context.Context, operatorCode, depotCode, routeID, tripID string) (*dto.Draft, error) {
	feedID, err := r.activeLegacyID(ctx)
	if err != nil {
		return nil, err
	}
	depots := scope.DepotCodes(depotCode)
	if len(depots) == 0 {
		return nil, catalog.ErrScopeRequired
	}
	var row draftRow
	err = r.db.WithContext(ctx).Raw(`
		SELECT r.route_id, r.short_name, r.long_name, r.route_type, t.trip_id, t.shape_id,
		       fv.id AS feed_id, fv.feed_version
		FROM routes r
		JOIN route_assignments a ON a.route_id = r.route_id AND a.feed_version_id = r.feed_version_id
		JOIN operators o ON o.id = a.operator_id
		JOIN depots d ON d.id = a.depot_id AND d.operator_id = a.operator_id
		JOIN feed_versions fv ON fv.id = r.feed_version_id AND fv.active = true AND fv.network_id IS NULL
		JOIN trips t ON t.route_id = r.route_id AND t.feed_version_id = r.feed_version_id
		WHERE fv.id = ? AND o.code = ? AND d.code IN ? AND r.route_id = ?
		  AND (? = '' OR t.trip_id = ?)
		ORDER BY t.trip_id
		LIMIT 1
	`, feedID, operatorCode, depots, routeID, tripID, tripID).Scan(&row).Error
	if err != nil {
		return nil, err
	}
	if row.TripID == "" {
		return nil, catalog.ErrRouteNotFound
	}

	var raw string
	_ = r.db.WithContext(ctx).Raw(
		`SELECT ST_AsGeoJSON(geom) FROM shapes WHERE feed_version_id = ? AND shape_id = ?`,
		row.FeedID, row.ShapeID,
	).Scan(&raw).Error

	type stopRow struct {
		StopID       string
		Name         string
		StopSequence int
		Lat          float64
		Lon          float64
		ArrivalSec   int
		DepartureSec int
	}
	var stops []stopRow
	if err = r.db.WithContext(ctx).Raw(`
		SELECT st.stop_id, s.name, st.stop_sequence, s.lat, s.lon,
			st.arrival_sec AS arrival_sec, st.departure_sec AS departure_sec
		FROM stop_times st
		JOIN stops s ON s.stop_id = st.stop_id AND s.feed_version_id = st.feed_version_id
		WHERE st.feed_version_id = ? AND st.trip_id = ?
		ORDER BY st.stop_sequence ASC
	`, row.FeedID, row.TripID).Scan(&stops).Error; err != nil {
		return nil, err
	}
	outStops := make([]dto.EditorStop, 0, len(stops))
	for _, s := range stops {
		outStops = append(outStops, dto.EditorStop{
			StopID: s.StopID, Name: s.Name, Sequence: s.StopSequence, Lat: s.Lat, Lng: s.Lon,
			ArrivalSec: s.ArrivalSec, DepartureSec: s.DepartureSec,
		})
	}
	shape := guidancedto.DecodeLineString(raw)
	if len(shape.Coordinates) < 2 {
		shape = shapeFromStops(outStops)
	}
	return &dto.Draft{
		RouteID: row.RouteID, ShortName: row.ShortName, LongName: row.LongName, RouteType: row.RouteType,
		TripID: row.TripID, ShapeID: row.ShapeID, FeedID: row.FeedID, FeedVersion: row.FeedVersion,
		Shape: shape, Stops: outStops,
	}, nil
}

func shapeFromStops(stops []dto.EditorStop) guidancedto.LineString {
	coords := make([][]float64, 0, len(stops))
	for _, s := range stops {
		coords = append(coords, []float64{s.Lng, s.Lat})
	}
	if len(coords) < 2 {
		// Placeholder WGS84 pour passer le contrat front (évite un crash Zod).
		coords = [][]float64{{6.9, 49.1}, {6.91, 49.12}}
	}
	return guidancedto.LineString{Type: "LineString", Coordinates: coords}
}

func (r *Repository) UpdateRouteType(ctx context.Context, feedID, routeID string, routeType int) error {
	return r.withLegacyWrite(ctx, feedID, func(tx *gorm.DB) error {
		res := tx.Exec(
			`UPDATE routes SET route_type = ? WHERE feed_version_id = ? AND route_id = ?`,
			routeType, feedID, routeID,
		)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return catalog.ErrRouteNotFound
		}
		return nil
	})
}

func (r *Repository) SearchStops(ctx context.Context, query string, limit int) ([]dto.StopHit, error) {
	feedID, err := r.activeLegacyID(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 20 {
		limit = 20
	}
	q := "%" + query + "%"
	var rows []dto.StopHit
	err = r.db.WithContext(ctx).Raw(`
		SELECT s.stop_id, s.name, s.lat, s.lon AS lng
		FROM stops s
		JOIN feed_versions fv ON fv.id = s.feed_version_id AND fv.active = true AND fv.network_id IS NULL
		WHERE fv.id = ? AND s.name ILIKE ?
		ORDER BY s.name ASC
		LIMIT ?
	`, feedID, q, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []dto.StopHit{}
	}
	return rows, nil
}

func (r *Repository) UpdateStop(ctx context.Context, feedID, stopID string, lat, lng float64) error {
	return r.withLegacyWrite(ctx, feedID, func(tx *gorm.DB) error {
		res := tx.Exec(
			`UPDATE stops SET lat = ?, lon = ? WHERE feed_version_id = ? AND stop_id = ?`,
			lat, lng, feedID, stopID,
		)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return catalog.ErrRouteNotFound
		}
		return nil
	})
}

func (r *Repository) UpsertStop(ctx context.Context, feedID string, stop dto.EditorStop) error {
	return r.withLegacyWrite(ctx, feedID, func(tx *gorm.DB) error {
		res := tx.Exec(
			`UPDATE stops SET lat = ?, lon = ?, name = ? WHERE feed_version_id = ? AND stop_id = ?`,
			stop.Lat, stop.Lng, stop.Name, feedID, stop.StopID,
		)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected > 0 {
			return nil
		}
		return tx.Create(&models.Stop{
			ID: id.New(), FeedVersionID: feedID, StopID: stop.StopID,
			Name: stop.Name, Lat: stop.Lat, Lon: stop.Lng,
		}).Error
	})
}

func (r *Repository) UpdateShape(ctx context.Context, feedID, shapeID string, pts []gtfs.ShapePoint) error {
	return r.withLegacyWrite(ctx, feedID, func(tx *gorm.DB) error {
		if len(pts) < 2 {
			return ErrShapeTooShort
		}
		wkt := gtfs.LineStringWKT(pts)
		return tx.Exec(
			`UPDATE shapes SET geom = ST_SetSRID(ST_GeomFromText(?), 4326) WHERE feed_version_id = ? AND shape_id = ?`,
			wkt, feedID, shapeID,
		).Error
	})
}

func (r *Repository) ListSiblingShapeIDs(ctx context.Context, feedID, routeID, tripID string) ([]string, error) {
	if err := r.requireLegacyID(ctx, feedID); err != nil {
		return nil, err
	}
	var ids []string
	err := r.db.WithContext(ctx).Raw(`
		WITH pattern AS (
			SELECT string_agg(stop_id, ',' ORDER BY stop_sequence) AS seq
			FROM stop_times
			WHERE feed_version_id = ? AND trip_id = ?
		),
		siblings AS (
			SELECT st.trip_id
			FROM stop_times st
			JOIN trips t ON t.trip_id = st.trip_id AND t.feed_version_id = st.feed_version_id
			WHERE st.feed_version_id = ? AND t.route_id = ?
			GROUP BY st.trip_id
			HAVING string_agg(st.stop_id, ',' ORDER BY st.stop_sequence) = (SELECT seq FROM pattern)
		)
		SELECT DISTINCT t.shape_id
		FROM trips t
		JOIN siblings s ON s.trip_id = t.trip_id
		WHERE t.feed_version_id = ?
		  AND t.shape_id IS NOT NULL AND t.shape_id <> ''
		ORDER BY t.shape_id
	`, feedID, tripID, feedID, routeID, feedID).Scan(&ids).Error
	return ids, err
}

func (r *Repository) ListSiblingTripIDs(ctx context.Context, feedID, routeID, tripID string) ([]string, error) {
	if err := r.requireLegacyID(ctx, feedID); err != nil {
		return nil, err
	}
	var ids []string
	err := r.db.WithContext(ctx).Raw(`
		WITH pattern AS (
			SELECT string_agg(stop_id, ',' ORDER BY stop_sequence) AS seq
			FROM stop_times
			WHERE feed_version_id = ? AND trip_id = ?
		)
		SELECT st.trip_id
		FROM stop_times st
		JOIN trips t ON t.trip_id = st.trip_id AND t.feed_version_id = st.feed_version_id
		WHERE st.feed_version_id = ? AND t.route_id = ?
		GROUP BY st.trip_id
		HAVING string_agg(st.stop_id, ',' ORDER BY st.stop_sequence) = (SELECT seq FROM pattern)
		ORDER BY st.trip_id
	`, feedID, tripID, feedID, routeID).Scan(&ids).Error
	return ids, err
}

func (r *Repository) ListTripStopTimes(ctx context.Context, feedID, tripID string) ([]dto.TimedStop, error) {
	if err := r.requireLegacyID(ctx, feedID); err != nil {
		return nil, err
	}
	var rows []dto.TimedStop
	err := r.db.WithContext(ctx).Raw(`
		SELECT st.stop_id, st.stop_sequence, st.arrival_sec, st.departure_sec,
		       COALESCE(s.name, '') AS name, COALESCE(s.lat, 0) AS lat, COALESCE(s.lon, 0) AS lng
		FROM stop_times st
		LEFT JOIN stops s ON s.stop_id = st.stop_id AND s.feed_version_id = st.feed_version_id
		WHERE st.feed_version_id = ? AND st.trip_id = ?
		ORDER BY st.stop_sequence ASC
	`, feedID, tripID).Scan(&rows).Error
	return rows, err
}

func (r *Repository) ReplaceTripStopTimes(ctx context.Context, feedID, tripID string, stops []dto.TimedStop) error {
	return r.withLegacyWrite(ctx, feedID, func(tx *gorm.DB) error {
		if err := tx.Exec(`DELETE FROM stop_times WHERE feed_version_id = ? AND trip_id = ?`, feedID, tripID).Error; err != nil {
			return err
		}
		if err := tx.Exec(`DELETE FROM stop_fracs WHERE feed_version_id = ? AND trip_id = ?`, feedID, tripID).Error; err != nil {
			return err
		}
		for _, st := range stops {
			row := models.StopTime{
				ID: id.New(), FeedVersionID: feedID, TripID: tripID,
				StopID: st.StopID, StopSequence: st.StopSequence,
				ArrivalSec: st.ArrivalSec, DepartureSec: st.DepartureSec,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			frac := models.StopFrac{
				ID: id.New(), FeedVersionID: feedID, TripID: tripID,
				StopID: st.StopID, StopSequence: st.StopSequence,
				Frac: 0, ArrivalSec: st.ArrivalSec, StopName: st.Name,
			}
			if err := tx.Create(&frac).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Repository) RebuildFracsForTrips(ctx context.Context, feedID string, tripIDs []string) error {
	return r.withLegacyWrite(ctx, feedID, func(tx *gorm.DB) error {
		if len(tripIDs) == 0 {
			return nil
		}
		// Sous-requête : PostgreSQL refuse de référencer la cible UPDATE (sf) dans un JOIN du FROM.
		return tx.Exec(`
			UPDATE stop_fracs AS sf
			SET
				frac = computed.frac,
				stop_name = computed.stop_name
			FROM (
				SELECT
					sf2.id AS id,
					COALESCE(
						ST_LineLocatePoint(sh.geom, ST_SetSRID(ST_MakePoint(s.lon, s.lat), 4326)),
						sf2.frac
					) AS frac,
					COALESCE(s.name, sf2.stop_name) AS stop_name
				FROM stop_fracs sf2
				JOIN trips t ON t.trip_id = sf2.trip_id AND t.feed_version_id = sf2.feed_version_id
				JOIN shapes sh ON sh.shape_id = t.shape_id AND sh.feed_version_id = t.feed_version_id
				JOIN stops s ON s.stop_id = sf2.stop_id AND s.feed_version_id = sf2.feed_version_id
				WHERE sf2.feed_version_id = ? AND sf2.trip_id IN ?
			) AS computed
			WHERE sf.id = computed.id
		`, feedID, tripIDs).Error
	})
}

func (r *Repository) RecomputeFracs(ctx context.Context, feedID string, shapeIDs []string) error {
	return r.withLegacyWrite(ctx, feedID, func(tx *gorm.DB) error {
		if len(shapeIDs) == 0 {
			return nil
		}
		return tx.Exec(`
			UPDATE stop_fracs AS sf
			SET frac = computed.frac
			FROM (
				SELECT
					sf2.id AS id,
					COALESCE(
						ST_LineLocatePoint(sh.geom, ST_SetSRID(ST_MakePoint(s.lon, s.lat), 4326)),
						sf2.frac
					) AS frac
				FROM stop_fracs sf2
				JOIN trips t ON t.trip_id = sf2.trip_id AND t.feed_version_id = sf2.feed_version_id
				JOIN shapes sh ON sh.shape_id = t.shape_id AND sh.feed_version_id = t.feed_version_id
				JOIN stops s ON s.stop_id = sf2.stop_id AND s.feed_version_id = sf2.feed_version_id
				WHERE sf2.feed_version_id = ? AND t.shape_id IN ?
			) AS computed
			WHERE sf.id = computed.id
		`, feedID, shapeIDs).Error
	})
}

func (r *Repository) ResolveScope(ctx context.Context, operatorCode, depotCode string) (*ScopeInfo, error) {
	feedID, err := r.activeLegacyID(ctx)
	if err != nil {
		return nil, err
	}
	var row struct {
		FeedID      string
		FeedVersion string
		OperatorID  string
		DepotID     string
		AgencyID    string
		ServiceID   string
	}
	err = r.db.WithContext(ctx).Raw(`
		SELECT fv.id AS feed_id, fv.feed_version, o.id AS operator_id, d.id AS depot_id,
		       COALESCE((
		         SELECT r.agency_id FROM routes r
		         WHERE r.feed_version_id = fv.id AND r.agency_id <> ''
		         LIMIT 1
		       ), '') AS agency_id,
		       COALESCE((
		         SELECT t.service_id FROM trips t
		         WHERE t.feed_version_id = fv.id AND t.service_id <> ''
		         LIMIT 1
		       ), 'ol-service') AS service_id
		FROM operators o
		JOIN depots d ON d.operator_id = o.id
		CROSS JOIN feed_versions fv
		WHERE o.code = ? AND d.code = ? AND fv.active = true AND fv.network_id IS NULL AND fv.id = ?
		LIMIT 1
	`, operatorCode, primaryDepot(depotCode), feedID).Scan(&row).Error
	if err != nil {
		return nil, err
	}
	if row.FeedID == "" || row.OperatorID == "" || row.DepotID == "" {
		return nil, catalog.ErrScopeRequired
	}
	if row.ServiceID == "" {
		row.ServiceID = "ol-service"
	}
	return &ScopeInfo{
		FeedID: row.FeedID, FeedVersion: row.FeedVersion,
		OperatorID: row.OperatorID, DepotID: row.DepotID,
		AgencyID: row.AgencyID, ServiceID: row.ServiceID,
	}, nil
}

func (r *Repository) CreateRoute(ctx context.Context, in CreateRouteInput) error {
	if len(in.ShapePoints) < 2 {
		return ErrShapeTooShort
	}
	if len(in.Trips) == 0 {
		return ErrInvalidSchedule
	}
	wkt := gtfs.LineStringWKT(in.ShapePoints)
	return r.withLegacyWrite(ctx, in.FeedID, func(tx *gorm.DB) error {
		route := models.Route{
			ID: id.New(), FeedVersionID: in.FeedID, RouteID: in.RouteID,
			AgencyID: in.AgencyID, ShortName: in.ShortName, LongName: in.LongName, RouteType: in.RouteType,
		}
		if err := tx.Create(&route).Error; err != nil {
			return err
		}
		assign := models.RouteAssignment{
			ID: id.New(), FeedVersionID: in.FeedID,
			OperatorID: in.OperatorID, DepotID: in.DepotID, RouteID: in.RouteID,
		}
		if err := tx.Create(&assign).Error; err != nil {
			return err
		}
		cal := models.Calendar{
			ID: id.New(), FeedVersionID: in.FeedID, ServiceID: in.Calendar.ServiceID,
			Monday: in.Calendar.Monday, Tuesday: in.Calendar.Tuesday, Wednesday: in.Calendar.Wednesday,
			Thursday: in.Calendar.Thursday, Friday: in.Calendar.Friday,
			Saturday: in.Calendar.Saturday, Sunday: in.Calendar.Sunday,
			StartDate: in.Calendar.StartDate, EndDate: in.Calendar.EndDate,
		}
		if err := tx.Create(&cal).Error; err != nil {
			return err
		}
		shape := models.Shape{ID: id.New(), FeedVersionID: in.FeedID, ShapeID: in.ShapeID}
		if err := tx.Create(&shape).Error; err != nil {
			return err
		}
		if err := tx.Exec(
			`UPDATE shapes SET geom = ST_SetSRID(ST_GeomFromText(?), 4326) WHERE feed_version_id = ? AND shape_id = ?`,
			wkt, in.FeedID, in.ShapeID,
		).Error; err != nil {
			return err
		}
		for _, st := range in.Stops {
			res := tx.Exec(
				`UPDATE stops SET lat = ?, lon = ?, name = ? WHERE feed_version_id = ? AND stop_id = ?`,
				st.Lat, st.Lng, st.Name, in.FeedID, st.StopID,
			)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				if err := tx.Create(&models.Stop{
					ID: id.New(), FeedVersionID: in.FeedID, StopID: st.StopID,
					Name: st.Name, Lat: st.Lat, Lon: st.Lng,
				}).Error; err != nil {
					return err
				}
			}
		}
		for _, tr := range in.Trips {
			trip := models.Trip{
				ID: id.New(), FeedVersionID: in.FeedID, TripID: tr.TripID,
				RouteID: in.RouteID, ServiceID: in.Calendar.ServiceID, ShapeID: in.ShapeID, Headsign: tr.Headsign,
			}
			if err := tx.Create(&trip).Error; err != nil {
				return err
			}
			for _, st := range tr.Timed {
				row := models.StopTime{
					ID: id.New(), FeedVersionID: in.FeedID, TripID: tr.TripID,
					StopID: st.StopID, StopSequence: st.StopSequence,
					ArrivalSec: st.ArrivalSec, DepartureSec: st.DepartureSec,
				}
				if err := tx.Create(&row).Error; err != nil {
					return err
				}
				frac := models.StopFrac{
					ID: id.New(), FeedVersionID: in.FeedID, TripID: tr.TripID,
					StopID: st.StopID, StopSequence: st.StopSequence,
					Frac: 0, ArrivalSec: st.ArrivalSec, StopName: st.Name,
				}
				if err := tx.Create(&frac).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func primaryDepot(depotCode string) string {
	codes := scope.DepotCodes(depotCode)
	if len(codes) == 0 {
		return depotCode
	}
	return codes[0]
}
