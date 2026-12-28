package networks

import (
	"context"
	"encoding/json"
	"errors"

	guidancedto "github.com/ptijjo/optiligne_back/internal/guidance/dto"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrCircuitNotFound = errors.New("circuit_not_found")
	ErrInvalidCircuit  = errors.New("invalid_circuit")
	ErrVersionActive   = errors.New("version_active")
)

type CircuitStop struct {
	StopID       string  `json:"stopId"`
	Name         string  `json:"name"`
	Sequence     int     `json:"sequence"`
	Lat          float64 `json:"lat"`
	Lng          float64 `json:"lng"`
	OfficialLat  float64 `json:"officialLat"`
	OfficialLng  float64 `json:"officialLng"`
	ArrivalSec   *int    `json:"arrivalSec,omitempty"`
	DepartureSec *int    `json:"departureSec,omitempty"`
	Revision     int64   `json:"revision"`
	CanEdit      bool    `json:"canEdit"`
	NeedsRebase  bool    `json:"needsRebase"`
}

type VersionCircuit struct {
	RouteID          string                 `json:"routeId"`
	ShortName        string                 `json:"shortName"`
	LongName         string                 `json:"longName"`
	TripID           string                 `json:"tripId"`
	ShapeID          string                 `json:"shapeId"`
	FeedVersion      string                 `json:"feedVersion"`
	Active           bool                   `json:"active"`
	Kind             models.FeedVersionKind `json:"kind"`
	HasOfficialShape bool                   `json:"hasOfficialShape"`
	Shape            guidancedto.LineString `json:"shape" gorm:"-"`
	Stops            []CircuitStop          `json:"stops" gorm:"-"`
}

func (r *VersionCatalog) LoadCircuit(
	ctx context.Context,
	networkID string,
	versionID string,
	routeID string,
	tripID string,
) (*VersionCircuit, error) {
	if routeID == "" || tripID == "" {
		return nil, ErrInvalidCatalog
	}

	if err := r.requireVersion(
		ctx, networkID, versionID,
	); err != nil {
		return nil, err
	}

	var out VersionCircuit

	err := r.db.WithContext(ctx).Raw(`
		SELECT
			r.route_id,
			COALESCE(r.short_name, '') AS short_name,
			COALESCE(r.long_name, '') AS long_name,
			t.trip_id,
			COALESCE(t.shape_id, '') AS shape_id,
			COALESCE(f.feed_version, '') AS feed_version,
			f.active,
			f.kind
		FROM routes r
		JOIN trips t
			ON t.route_id = r.route_id
			AND t.feed_version_id = r.feed_version_id
		JOIN feed_versions f
			ON f.id = r.feed_version_id
		WHERE f.network_id = ?
			AND f.id = ?
			AND r.route_id = ?
			AND t.trip_id = ?
	`,
		networkID,
		versionID,
		routeID,
		tripID,
	).Scan(&out).Error

	if err != nil {
		return nil, err
	}

	if out.TripID == "" {
		return nil, ErrCircuitNotFound
	}

	out.Shape = guidancedto.LineString{
		Type:        "LineString",
		Coordinates: make([][]float64, 0),
	}

	if out.ShapeID != "" {
		var raw string

		err := r.db.WithContext(ctx).Raw(`
			SELECT COALESCE(ST_AsGeoJSON(geom), '')
			FROM shapes
			WHERE feed_version_id = ?
				AND shape_id = ?
		`,
			versionID,
			out.ShapeID,
		).Scan(&raw).Error

		if err != nil {
			return nil, err
		}

		if raw != "" {
			if err := json.Unmarshal(
				[]byte(raw),
				&out.Shape,
			); err != nil {
				return nil, err
			}

			if out.Shape.Type != "LineString" {
				return nil, ErrInvalidCircuit
			}

			out.HasOfficialShape =
				len(out.Shape.Coordinates) >= 2
		}
	}

	if !out.HasOfficialShape {
		out.Shape.Coordinates = make([][]float64, 0)
	}

	type stopRow struct {
		StopID         string
		StopRowID      string
		Name           string
		StopSequence   int
		Lat            float64
		Lon            float64
		ArrivalSec     *int
		DepartureSec   *int
		LatestRevision int64 `gorm:"column:latest_revision"`
		Revision       int64 `gorm:"column:revision"`
		DesiredValue   string
	}

	// Effective snapshots must never consult the live draft corrections.
	useDraftCorrections := out.Kind == models.FeedVersionOfficial
	var rows []stopRow

	err = r.db.WithContext(ctx).Raw(`
    SELECT
        st.stop_id,
        COALESCE(s.id, '') AS stop_row_id,
        COALESCE(s.name, '') AS name,
        st.stop_sequence,
        s.lat,
        s.lon,
        st.arrival_sec,
        st.departure_sec,
        COALESCE(latest.revision, 0) AS latest_revision,
        COALESCE(historical.revision, 0) AS revision,
        COALESCE(historical.desired_value::text, '') AS desired_value
    FROM stop_times st
    LEFT JOIN stops s
        ON s.stop_id = st.stop_id
        AND s.feed_version_id = st.feed_version_id
    LEFT JOIN LATERAL (
        SELECT revision
        FROM manual_overrides
        WHERE ? AND network_id = ?
            AND entity_kind = 'stop'
            AND entity_id = st.stop_id
            AND field = 'position'
        ORDER BY revision DESC
        LIMIT 1
    ) latest ON TRUE
    LEFT JOIN LATERAL (
        SELECT revision, desired_value
        FROM manual_overrides
        WHERE ? AND network_id = ?
            AND entity_kind = 'stop'
            AND entity_id = st.stop_id
            AND field = 'position'
            AND base_version_id = st.feed_version_id
        ORDER BY revision DESC
        LIMIT 1
    ) historical ON TRUE
    WHERE st.feed_version_id = ?
        AND st.trip_id = ?
    ORDER BY st.stop_sequence
`,
		useDraftCorrections, networkID,
		useDraftCorrections, networkID,
		versionID,
		tripID,
	).Scan(&rows).Error

	if err != nil {
		return nil, err
	}

	out.Stops = make([]CircuitStop, 0, len(rows))

	for _, row := range rows {
		if row.StopRowID == "" {
			return nil, ErrInvalidCircuit
		}

		position := overrides.Position{
			Lat: row.Lat,
			Lon: row.Lon,
		}

		if !position.Valid() {
			return nil, ErrInvalidCircuit
		}

		stop := CircuitStop{
			StopID:       row.StopID,
			Name:         row.Name,
			Sequence:     row.StopSequence,
			Lat:          row.Lat,
			Lng:          row.Lon,
			OfficialLat:  row.Lat,
			OfficialLng:  row.Lon,
			ArrivalSec:   row.ArrivalSec,
			DepartureSec: row.DepartureSec,
			Revision:     row.Revision,
			CanEdit:      useDraftCorrections && !out.Active && row.LatestRevision == row.Revision,
			NeedsRebase:  useDraftCorrections && row.LatestRevision > row.Revision,
		}

		if row.Revision > 0 {
			var desired struct {
				Lat *float64 `json:"lat"`
				Lon *float64 `json:"lon"`
			}

			if err := json.Unmarshal(
				[]byte(row.DesiredValue),
				&desired,
			); err != nil {
				return nil, err
			}

			if desired.Lat == nil || desired.Lon == nil {
				return nil, ErrInvalidCircuit
			}

			corrected := overrides.Position{
				Lat: *desired.Lat,
				Lon: *desired.Lon,
			}

			if !corrected.Valid() {
				return nil, ErrInvalidCircuit
			}

			stop.Lat = corrected.Lat
			stop.Lng = corrected.Lon
		}

		out.Stops = append(out.Stops, stop)
	}

	return &out, nil
}

func (r *VersionCatalog) SaveCircuitStopPosition(
	ctx context.Context,
	networkID string,
	versionID string,
	routeID string,
	tripID string,
	stopID string,
	author string,
	expectedRevision int64,
	position overrides.Position,
) (*models.ManualOverride, error) {
	var correction *models.ManualOverride

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			if err := overrides.LockNetworkForUpdate(
				ctx,
				tx,
				networkID,
			); err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrVersionNotFound
				}

				return err
			}

			var version models.FeedVersionProvenance

			err := tx.Select("id", "active", "kind").Clauses(clause.Locking{
				Strength: "SHARE",
			}).
				Where(
					"network_id = ? AND id = ?",
					networkID, versionID,
				).
				First(&version).Error

			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrVersionNotFound
			}

			if err != nil {
				return err
			}

			if version.Active {
				return ErrVersionActive
			}
			if !version.CanEditDraft() {
				return models.ErrFeedVersionReadOnly
			}

			var count int64

			err = tx.Table("stop_times AS st").
				Joins(`
					JOIN trips t
					ON t.trip_id = st.trip_id
					AND t.feed_version_id = st.feed_version_id
				`).
				Joins(`
					JOIN stops s
					ON s.stop_id = st.stop_id
					AND s.feed_version_id = st.feed_version_id
				`).
				Where(`
					st.feed_version_id = ?
					AND t.route_id = ?
					AND t.trip_id = ?
					AND st.stop_id = ?
				`,
					versionID,
					routeID,
					tripID,
					stopID,
				).
				Count(&count).Error

			if err != nil {
				return err
			}

			if count == 0 {
				return overrides.ErrStopNotFound
			}

			correction, err = overrides.
				NewRepository(tx).
				SaveStopPosition(
					ctx,
					networkID,
					versionID,
					stopID,
					author,
					expectedRevision,
					position,
				)

			return err
		},
	)

	if err != nil {
		return nil, err
	}

	return correction, nil
}
