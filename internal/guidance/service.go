package guidance

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/ptijjo/optiligne_back/internal/catalog"
	"github.com/ptijjo/optiligne_back/internal/geo"
	"github.com/ptijjo/optiligne_back/internal/guidance/dto"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/scope"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/gorm"
)

// SessionIdleTTL : sans position / WS, la session ne bloque plus l’admin.
const SessionIdleTTL = 10 * time.Minute

// Session est une session de guidage en mémoire.
type Session struct {
	ID              string
	TripID          string
	FeedVersionID   string
	ShapeID         string
	PrevFrac        float64
	progressStarted bool
	pendingFrac     *float64
	ServiceMidnight time.Time
	Stops           []StopProg
	ShapeLengthM    float64
	LastSeen        time.Time
}

// Service orchestre périmètre + snap + Evaluate.
type Service struct {
	db       *gorm.DB
	clock    Clock
	offRoute float64
	lockOp   string
	mu       sync.Mutex
	sessions map[string]*Session
}

func NewService(db *gorm.DB, clock Clock, offRoute float64, lockOp string) *Service {
	if clock == nil {
		clock = SystemClock{}
	}
	if offRoute <= 0 {
		offRoute = 80
	}
	return &Service{db: db, clock: clock, offRoute: offRoute, lockOp: lockOp, sessions: map[string]*Session{}}
}

// Start only opens sessions for an authorized operational feed. All data for
// a new session is loaded from the same read snapshot, before registration.
func (s *Service) Start(ctx context.Context, operatorCode, depotCode, tripID, date string) (*dto.StartResponse, error) {
	if s.lockOp != "" {
		operatorCode = s.lockOp
	}
	if operatorCode == "" || depotCode == "" || tripID == "" || date == "" {
		return nil, catalog.ErrScopeRequired
	}
	depots := scope.DepotCodes(depotCode)
	if len(depots) == 0 {
		return nil, catalog.ErrScopeRequired
	}
	midnight, err := ServiceMidnightParis(date)
	if err != nil {
		return nil, catalog.ErrTripNotFound
	}

	var sess *Session
	var shape dto.LineString
	var mapStops []dto.StopPoint

	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		trip, err := scope.ResolveActiveTrip(ctx, tx, operatorCode, depots, tripID)
		if errors.Is(err, scope.ErrActiveEntityNotFound) || errors.Is(err, scope.ErrActiveEntityAmbiguous) {
			return catalog.ErrTripNotFound
		}
		if err != nil {
			return err
		}

		var stops []StopProg
		var shapeLen float64

		switch trip.FeedKind {
		case models.FeedVersionEffective:
			// Effective feeds have passed publication preflight. Never use
			// approximate linear fractions or partial data if that invariant
			// is not satisfied at guidance startup.
			if err := checkEffectiveServiceDate(ctx, tx, trip, date); err != nil {
				return err
			}
			shape, shapeLen, err = loadEffectiveShape(ctx, tx, trip.FeedVersionID, trip.ShapeID)
			if err != nil {
				return err
			}
			mapStops, stops, err = loadEffectiveStopProgress(ctx, tx, trip.FeedVersionID, trip.TripID)
			if err != nil {
				return err
			}
		case models.FeedVersionLegacy:
			// Keep legacy fallback during transition. A dedicated reader
			// binds old helper methods to the transaction without copying mu.
			reader := &Service{db: tx}
			mapStops = reader.loadStopPoints(ctx, trip.FeedVersionID, trip.TripID)
			stops = reader.buildStopProg(ctx, trip.FeedVersionID, trip.TripID, mapStops)
			shapeLen = geo.ShapeLengthM(ctx, tx, trip.FeedVersionID, trip.ShapeID)
			shape = reader.loadShape(ctx, trip.FeedVersionID, trip.ShapeID)
		default:
			return catalog.ErrTripNotFound
		}

		sess = &Session{
			ID:              id.New(),
			TripID:          trip.TripID,
			FeedVersionID:   trip.FeedVersionID,
			ShapeID:         trip.ShapeID,
			ServiceMidnight: midnight,
			Stops:           stops,
			ShapeLengthM:    shapeLen,
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	sess.LastSeen = s.clock.Now()
	s.pruneLocked(sess.LastSeen)
	s.sessions[sess.ID] = sess
	s.mu.Unlock()

	return &dto.StartResponse{
		SessionID: sess.ID,
		TripID:    sess.TripID,
		Shape:     shape,
		Stops:     mapStops,
	}, nil
}

func (s *Service) buildStopProg(ctx context.Context, feedVersionID, tripID string, mapStops []dto.StopPoint) []StopProg {
	var fracs []models.StopFrac
	_ = s.db.WithContext(ctx).Where("feed_version_id = ? AND trip_id = ?", feedVersionID, tripID).
		Order("stop_sequence").Find(&fracs).Error

	coordsBySeq := map[int]dto.StopPoint{}
	for _, m := range mapStops {
		coordsBySeq[m.Sequence] = m
	}

	if len(fracs) > 0 {
		out := make([]StopProg, 0, len(fracs))
		for _, f := range fracs {
			sp := StopProg{
				Name: f.StopName, Frac: f.Frac, ArrivalSec: f.ArrivalSec, Sequence: f.StopSequence,
			}
			if c, ok := coordsBySeq[f.StopSequence]; ok {
				sp.Lon, sp.Lat = c.Lon, c.Lat
				if sp.Name == "" {
					sp.Name = c.Name
				}
			}
			out = append(out, sp)
		}
		return out
	}

	// Fallback : pas de fracs → progression linéaire par index.
	out := make([]StopProg, 0, len(mapStops))
	n := len(mapStops)
	for i, m := range mapStops {
		frac := 0.0
		if n > 1 {
			frac = float64(i) / float64(n-1)
		}
		out = append(out, StopProg{
			Name: m.Name, Frac: frac, ArrivalSec: m.ArrivalSec, Sequence: m.Sequence,
			Lon: m.Lon, Lat: m.Lat,
		})
	}
	return out
}

func (s *Service) loadShape(ctx context.Context, feedVersionID, shapeID string) dto.LineString {
	if shapeID == "" {
		return dto.EmptyLineString()
	}
	var raw string
	err := s.db.WithContext(ctx).Raw(
		`SELECT ST_AsGeoJSON(geom) FROM shapes WHERE feed_version_id = ? AND shape_id = ?`,
		feedVersionID, shapeID,
	).Scan(&raw).Error
	if err != nil || raw == "" {
		return dto.EmptyLineString()
	}
	return dto.DecodeLineString(raw)
}

func (s *Service) loadStopPoints(ctx context.Context, feedVersionID, tripID string) []dto.StopPoint {
	type row struct {
		Name       string
		Lon        float64
		Lat        float64
		ArrivalSec int
		Sequence   int
		Frac       float64
	}
	var rows []row
	// 1. Préférer stop_fracs (même ordre que le guidage).
	_ = s.db.WithContext(ctx).Raw(`
                SELECT COALESCE(NULLIF(sf.stop_name, ''), s.name) AS name, s.lon, s.lat,
                        sf.arrival_sec AS arrival_sec, sf.stop_sequence AS sequence, sf.frac AS frac
                FROM stop_fracs sf
                JOIN stops s ON s.stop_id = sf.stop_id AND s.feed_version_id = sf.feed_version_id
                WHERE sf.feed_version_id = ? AND sf.trip_id = ?
                ORDER BY sf.stop_sequence
        `, feedVersionID, tripID).Scan(&rows).Error
	if len(rows) == 0 {
		// 2. Fallback stop_times si les fractions manquent.
		_ = s.db.WithContext(ctx).Raw(`
                        SELECT s.name, s.lon, s.lat,
                                st.arrival_sec AS arrival_sec, st.stop_sequence AS sequence, 0::float8 AS frac
                        FROM stop_times st
                        JOIN stops s ON s.stop_id = st.stop_id AND s.feed_version_id = st.feed_version_id
                        WHERE st.feed_version_id = ? AND st.trip_id = ?
                        ORDER BY st.stop_sequence
                `, feedVersionID, tripID).Scan(&rows).Error
		n := len(rows)
		for i := range rows {
			if n > 1 {
				rows[i].Frac = float64(i) / float64(n-1)
			}
		}
	}
	out := make([]dto.StopPoint, 0, len(rows))
	for _, r := range rows {
		if r.Lat == 0 && r.Lon == 0 {
			continue
		}
		out = append(out, dto.StopPoint{
			Name: r.Name, Lon: r.Lon, Lat: r.Lat,
			ArrivalSec: r.ArrivalSec, Sequence: r.Sequence, Frac: r.Frac,
		})
	}
	return out
}

func remainingMeters(sess *Session, target *StopProg, offRoute bool, lon, lat float64) float64 {
	if offRoute {
		if target.Lat == 0 && target.Lon == 0 {
			return 0
		}
		return geo.DistanceMeters(lon, lat, target.Lon, target.Lat)
	}
	return (target.Frac - sess.PrevFrac) * sess.ShapeLengthM
}

// Update uses the session's immutable feed ID, never the currently active feed.
func (s *Service) Update(ctx context.Context, sessionID string, lat, lon float64) (*dto.Guidance, error) {
	if !(lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180) {
		return nil, ErrInvalidPosition
	}
	s.mu.Lock()
	s.pruneLocked(s.clock.Now())
	sess := s.sessions[sessionID]
	if sess == nil {
		s.mu.Unlock()
		return nil, catalog.ErrTripNotFound
	}
	feedID, shapeID := sess.FeedVersionID, sess.ShapeID
	s.mu.Unlock()

	frac, offset, err := geo.Snap(ctx, s.db, feedID, shapeID, lon, lat)
	if err != nil {
		return nil, err
	}
	return s.applySessionPosition(sessionID, sess, frac, offset, lon, lat)
}

// Serialize session state changes, but never hold the global mutex over
// a database query. Recheck identity after the snap, in case End or TTL
// removed the session in the meantime.
func (s *Service) applySessionPosition(sessionID string, expected *Session, frac, offset, lon, lat float64) (*dto.Guidance, error) {
	if !(frac >= 0 && frac <= 1 && offset >= 0) || math.IsInf(offset, 0) {
		return nil, ErrInvalidGuidanceData
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	s.pruneLocked(now)
	sess := s.sessions[sessionID]
	if sess == nil || sess != expected {
		return nil, catalog.ErrTripNotFound
	}

	// 1. Evaluate the raw projection without selecting a stop or computing an ETA.
	out := Evaluate(Input{
		Frac: frac, OffsetM: offset, PrevFrac: sess.PrevFrac, OffRouteM: s.offRoute,
	})
	sess.LastSeen = now

	// 2. Confirm progress using the existing M3.1 rules.
	sess.confirmProgress(frac, offset, s.offRoute)

	// 3. Use the same confirmed occurrence for the response and both time values.
	target := nextOccurrence(sess.Stops, sess.PrevFrac)
	var sequence *int
	if target != nil {
		out.NextStop = target.Name
		sequence = &target.Sequence
		if out.State == dto.StateArrived {
			out.State = dto.StateOnRoute
		}
		out.TravelS = TravelSeconds(remainingMeters(sess, target, out.State == dto.StateOffRoute, lon, lat))
		arrival := sess.ServiceMidnight.Add(time.Duration(target.ArrivalSec) * time.Second)
		out.DelayS = int(now.Add(time.Duration(out.TravelS) * time.Second).Sub(arrival).Seconds())
	} else if out.State == dto.StateArrived && len(sess.Stops) > 0 {
		out.NextStop = sess.Stops[len(sess.Stops)-1].Name
	}
	return &dto.Guidance{
		Frac: sess.PrevFrac, OffsetM: out.OffsetM, NextStop: out.NextStop,
		NextStopSequence: sequence,
		DelayS:           out.DelayS, TravelS: out.TravelS, State: out.State,
	}, nil
}

// End termine une session (quitter le guidage / déconnexion WS).
func (s *Service) End(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, sessionID)
}

// SessionExists indique si la session est connue.
func (s *Service) SessionExists(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.clock.Now())
	_, ok := s.sessions[sessionID]
	return ok
}

// HasActiveTrip est vrai si une session de guidage utilise cette course.
func (s *Service) HasActiveTrip(tripID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.clock.Now())
	for _, sess := range s.sessions {
		if sess.TripID == tripID {
			return true
		}
	}
	return false
}

func (s *Service) pruneLocked(now time.Time) {
	for id, sess := range s.sessions {
		if now.Sub(sess.LastSeen) > SessionIdleTTL {
			delete(s.sessions, id)
		}
	}
}

// PutSessionForTest injecte une session (tests uniquement).
func (s *Service) PutSessionForTest(sess *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sess.ID] = sess
}
