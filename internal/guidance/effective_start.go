package guidance

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/ptijjo/optiligne_back/internal/catalog"
	"github.com/ptijjo/optiligne_back/internal/gtfs"
	"github.com/ptijjo/optiligne_back/internal/guidance/dto"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/scope"
	"gorm.io/gorm"
)

var ErrInvalidGuidanceData = errors.New("invalid operational guidance data")

func checkEffectiveServiceDate(ctx context.Context, tx *gorm.DB, trip *scope.ActiveTrip, date string) error {
	day, err := time.Parse("2006-01-02", date)
	if err != nil {
		return catalog.ErrTripNotFound
	}
	if trip.ServiceID == "" {
		return ErrInvalidGuidanceData
	}
	var calendars []models.Calendar
	if err := tx.WithContext(ctx).Where(
		"feed_version_id = ? AND service_id = ?", trip.FeedVersionID, trip.ServiceID,
	).Find(&calendars).Error; err != nil {
		return err
	}
	var exceptions []models.CalendarDate
	if err := tx.WithContext(ctx).Where(
		"feed_version_id = ? AND service_id = ?", trip.FeedVersionID, trip.ServiceID,
	).Find(&exceptions).Error; err != nil {
		return err
	}
	cals := make([]gtfs.Calendar, 0, len(calendars))
	for _, c := range calendars {
		cals = append(cals, gtfs.Calendar{
			ServiceID: c.ServiceID, Monday: c.Monday, Tuesday: c.Tuesday,
			Wednesday: c.Wednesday, Thursday: c.Thursday, Friday: c.Friday,
			Saturday: c.Saturday, Sunday: c.Sunday,
			StartDate: c.StartDate, EndDate: c.EndDate,
		})
	}
	dates := make([]gtfs.CalendarDate, 0, len(exceptions))
	for _, d := range exceptions {
		dates = append(dates, gtfs.CalendarDate{
			ServiceID: d.ServiceID, Date: d.Date, ExceptionType: d.ExceptionType,
		})
	}
	if !gtfs.ServiceActive(cals, dates, trip.ServiceID, day) {
		return catalog.ErrTripNotFound
	}
	return nil
}

func loadEffectiveShape(ctx context.Context, tx *gorm.DB, feedID, shapeID string) (dto.LineString, float64, error) {
	if shapeID == "" {
		return dto.EmptyLineString(), 0, fmt.Errorf("%w: missing shape identifier", ErrInvalidGuidanceData)
	}
	var row struct {
		GeometryJSON *string
		LengthM      *float64
	}
	result := tx.WithContext(ctx).Raw(`
		SELECT ST_AsGeoJSON(geom) AS geometry_json,
			CASE
				WHEN geom IS NOT NULL AND ST_SRID(geom) = 4326
				  AND NOT ST_IsEmpty(geom) AND ST_IsValid(geom)
				  AND ST_NPoints(geom) >= 2
				  AND ST_Length(geom) > 0
				  AND ST_Length(geom) < 'Infinity'::double precision
				  AND ST_XMin(geom) >= -180 AND ST_XMax(geom) <= 180
				  AND ST_YMin(geom) >= -90 AND ST_YMax(geom) <= 90
				THEN ST_Length(geom::geography)
				ELSE NULL
			END AS length_m
		FROM shapes
		WHERE feed_version_id = ? AND shape_id = ?
	`, feedID, shapeID).Scan(&row)
	if result.Error != nil {
		return dto.EmptyLineString(), 0, result.Error
	}
	if result.RowsAffected != 1 || row.GeometryJSON == nil || *row.GeometryJSON == "" ||
		row.LengthM == nil || !(*row.LengthM > 0) || math.IsInf(*row.LengthM, 0) {
		return dto.EmptyLineString(), 0, fmt.Errorf("%w: invalid shape", ErrInvalidGuidanceData)
	}
	return dto.DecodeLineString(*row.GeometryJSON), *row.LengthM, nil
}

func loadEffectiveStopProgress(ctx context.Context, tx *gorm.DB, feedID, tripID string) ([]dto.StopPoint, []StopProg, error) {
	type row struct {
		StopID               *string
		StopRowID            *string
		ProjectedStopID      *string
		Name                 string
		Lat                  *float64
		Lon                  *float64
		Sequence             int
		ArrivalSec           *int
		DepartureSec         *int
		ProjectionArrivalSec *int
		Frac                 *float64
	}
	var rows []row
	if err := tx.WithContext(ctx).Raw(`
		SELECT st.stop_id, s.id AS stop_row_id, f.stop_id AS projected_stop_id,
			COALESCE(s.name,'') AS name, s.lat, s.lon,
			st.stop_sequence AS sequence,
			st.arrival_sec, st.departure_sec,
			f.arrival_sec AS projection_arrival_sec, f.frac
		FROM stop_times st
		LEFT JOIN stops s ON s.feed_version_id = st.feed_version_id
			AND s.stop_id = st.stop_id
		LEFT JOIN stop_fracs f ON f.feed_version_id = st.feed_version_id
			AND f.trip_id = st.trip_id AND f.stop_sequence = st.stop_sequence
		WHERE st.feed_version_id = ? AND st.trip_id = ?
		ORDER BY st.stop_sequence
	`, feedID, tripID).Scan(&rows).Error; err != nil {
		return nil, nil, err
	}

	var projectionCount int64
	if err := tx.WithContext(ctx).Raw(`
		SELECT COUNT(*) FROM stop_fracs
		WHERE feed_version_id = ? AND trip_id = ?
	`, feedID, tripID).Scan(&projectionCount).Error; err != nil {
		return nil, nil, err
	}

	if len(rows) < 2 || projectionCount != int64(len(rows)) {
		return nil, nil, fmt.Errorf("%w: incomplete stop projection set", ErrInvalidGuidanceData)
	}

	points := make([]dto.StopPoint, 0, len(rows))
	progress := make([]StopProg, 0, len(rows))
	for i, r := range rows {
		if r.StopID == nil || *r.StopID == "" || r.StopRowID == nil ||
			r.ProjectedStopID == nil || *r.ProjectedStopID != *r.StopID ||
			r.Lat == nil || r.Lon == nil ||
			!(*r.Lat >= -90 && *r.Lat <= 90 && *r.Lon >= -180 && *r.Lon <= 180) ||
			r.Sequence < 0 || r.ArrivalSec == nil || r.DepartureSec == nil ||
			*r.ArrivalSec < 0 || *r.DepartureSec < *r.ArrivalSec ||
			r.ProjectionArrivalSec == nil || *r.ProjectionArrivalSec != *r.ArrivalSec ||
			r.Frac == nil || !(*r.Frac >= 0 && *r.Frac <= 1) {
			return nil, nil, fmt.Errorf("%w: invalid stop at sequence %d", ErrInvalidGuidanceData, r.Sequence)
		}
		if i > 0 {
			previous := rows[i-1]
			if r.Sequence <= previous.Sequence ||
				*r.ArrivalSec < *previous.DepartureSec ||
				*r.Frac < *previous.Frac {
				return nil, nil, fmt.Errorf("%w: decreasing stop progression", ErrInvalidGuidanceData)
			}
		}

		points = append(points, dto.StopPoint{
			Name: r.Name, Lat: *r.Lat, Lon: *r.Lon, ArrivalSec: *r.ArrivalSec,
			Sequence: r.Sequence, Frac: *r.Frac,
		})
		progress = append(progress, StopProg{
			Name: r.Name, Lat: *r.Lat, Lon: *r.Lon, ArrivalSec: *r.ArrivalSec,
			Sequence: r.Sequence, Frac: *r.Frac,
		})
	}
	return points, progress, nil
}
