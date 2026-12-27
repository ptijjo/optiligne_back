package catalog

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"

	"github.com/ptijjo/optiligne_back/internal/catalog/dto"
	"github.com/ptijjo/optiligne_back/internal/gtfs"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/scope"
	"gorm.io/gorm"
)

// Repository lit le catalogue en base.
type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) SchoolRoutes(ctx context.Context, operatorCode string, depotCodes []string) ([]dto.Route, error) {
	rows, err := scope.ListActiveRoutes(ctx, r.db, operatorCode, depotCodes)
	if err != nil {
		return nil, err
	}
	out := make([]dto.Route, 0, len(rows))
	for _, row := range rows {
		out = append(out, dto.Route{
			ID:        row.RouteID,
			ShortName: row.ShortName,
			LongName:  row.LongName,
			RouteType: row.RouteType,
		})
	}
	return out, nil
}

func (r *Repository) TripsOnDate(ctx context.Context, operatorCode string, depotCodes []string, routeID string, day time.Time) ([]dto.Trip, error) {
	out := make([]dto.Trip, 0)

	// Authorization and all timetable reads share one consistent snapshot.
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		route, err := scope.ResolveActiveRoute(ctx, tx, operatorCode, depotCodes, routeID)
		if errors.Is(err, scope.ErrActiveEntityNotFound) || errors.Is(err, scope.ErrActiveEntityAmbiguous) {
			return ErrRouteNotFound
		}
		if err != nil {
			return err
		}
		feedID := route.FeedVersionID

		var trips []models.Trip
		if err := tx.Where("feed_version_id = ? AND route_id = ?", feedID, routeID).Find(&trips).Error; err != nil {
			return err
		}
		var cals []models.Calendar
		if err := tx.Where("feed_version_id = ?", feedID).Find(&cals).Error; err != nil {
			return err
		}
		var dates []models.CalendarDate
		if err := tx.Where("feed_version_id = ?", feedID).Find(&dates).Error; err != nil {
			return err
		}
		deps, err := NewRepository(tx).firstDepartures(ctx, feedID, routeID)
		if err != nil {
			return err
		}

		gc := toGTFSCalendars(cals)
		gd := toGTFSDates(dates)
		for _, tr := range trips {
			if gtfs.ServiceActive(gc, gd, tr.ServiceID, day) {
				out = append(out, dto.Trip{
					ID:           tr.TripID,
					Headsign:     tr.Headsign,
					RouteID:      tr.RouteID,
					DepartureSec: deps[tr.TripID],
				})
			}
		}
		tripIDs := make([]string, 0, len(out))
		for _, trip := range out {
			tripIDs = append(tripIDs, trip.ID)
		}
		if err := scope.VerifyActiveTripIDs(ctx, tx, operatorCode, depotCodes, tripIDs); err != nil {
			if errors.Is(err, scope.ErrActiveEntityAmbiguous) || errors.Is(err, scope.ErrActiveEntityNotFound) {
				return ErrTripNotFound
			}
			return err
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].DepartureSec == out[j].DepartureSec {
			return out[i].ID < out[j].ID
		}
		return out[i].DepartureSec < out[j].DepartureSec
	})
	return out, nil
}

func (r *Repository) TripStops(ctx context.Context, operatorCode string, depotCodes []string, tripID string) ([]dto.Stop, error) {
	out := make([]dto.Stop, 0)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		trip, err := scope.ResolveActiveTrip(ctx, tx, operatorCode, depotCodes, tripID)
		if errors.Is(err, scope.ErrActiveEntityNotFound) || errors.Is(err, scope.ErrActiveEntityAmbiguous) {
			return ErrTripNotFound
		}
		if err != nil {
			return err
		}

		type row struct {
			StopID       string
			Name         string
			StopSequence int
			ArrivalSec   int
			DepartureSec int
		}
		var rows []row
		// Read only the authorized version, never every active version with
		// a matching trip ID. The version stays pinned within the transaction.
		err = tx.Raw(`
			SELECT st.stop_id, s.name, st.stop_sequence, st.arrival_sec, st.departure_sec
			FROM stop_times st
			JOIN stops s ON s.stop_id = st.stop_id AND s.feed_version_id = st.feed_version_id
			WHERE st.feed_version_id = ? AND st.trip_id = ?
			ORDER BY st.stop_sequence ASC
		`, trip.FeedVersionID, trip.TripID).Scan(&rows).Error
		if err != nil {
			return err
		}
		for _, row := range rows {
			out = append(out, dto.Stop{
				StopID:       row.StopID,
				Name:         row.Name,
				Sequence:     row.StopSequence,
				ArrivalSec:   row.ArrivalSec,
				DepartureSec: row.DepartureSec,
			})
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Repository) firstDepartures(ctx context.Context, feedVersionID, routeID string) (map[string]int, error) {
	type row struct {
		TripID       string
		DepartureSec int
	}
	var rows []row
	err := r.db.WithContext(ctx).Raw(`
                SELECT DISTINCT ON (st.trip_id) st.trip_id, st.departure_sec
                FROM stop_times st
                JOIN trips t ON t.trip_id = st.trip_id AND t.feed_version_id = st.feed_version_id
                WHERE st.feed_version_id = ? AND t.route_id = ?
                ORDER BY st.trip_id, st.stop_sequence ASC
        `, feedVersionID, routeID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, row := range rows {
		out[row.TripID] = row.DepartureSec
	}
	return out, nil
}

func toGTFSCalendars(in []models.Calendar) []gtfs.Calendar {
	out := make([]gtfs.Calendar, 0, len(in))
	for _, c := range in {
		out = append(out, gtfs.Calendar{
			ServiceID: c.ServiceID, Monday: c.Monday, Tuesday: c.Tuesday,
			Wednesday: c.Wednesday, Thursday: c.Thursday, Friday: c.Friday,
			Saturday: c.Saturday, Sunday: c.Sunday,
			StartDate: c.StartDate, EndDate: c.EndDate,
		})
	}
	return out
}

func toGTFSDates(in []models.CalendarDate) []gtfs.CalendarDate {
	out := make([]gtfs.CalendarDate, 0, len(in))
	for _, d := range in {
		out = append(out, gtfs.CalendarDate{ServiceID: d.ServiceID, Date: d.Date, ExceptionType: d.ExceptionType})
	}
	return out
}
