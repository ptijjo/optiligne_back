package publications

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ptijjo/optiligne_back/internal/geo"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/gorm"
)

var (
	ErrInvalidBuild              = errors.New("invalid publication build")
	ErrPreparationBlocked        = errors.New("publication preparation blocked")
	ErrPreparationStale          = errors.New("publication preparation fingerprint changed")
	ErrSourceNotSealed           = errors.New("publication source is not sealed")
	ErrEffectiveValidationFailed = errors.New("effective publication validation failed")
)

type BuildInput struct {
	NetworkID           string
	SourceVersionID     string
	ExpectedFingerprint string
	RequestedBy         string
}

func (in BuildInput) valid() bool {
	if !validIdentifier(in.NetworkID, 32) ||
		!validIdentifier(in.SourceVersionID, 32) ||
		!validIdentifier(in.RequestedBy, 32) ||
		len(in.ExpectedFingerprint) != 64 ||
		strings.ToLower(in.ExpectedFingerprint) != in.ExpectedFingerprint {
		return false
	}
	_, err := hex.DecodeString(in.ExpectedFingerprint)
	return err == nil
}

// BuildPublication materializes a reviewed snapshot. It never activates a feed.
func (r *Repository) BuildPublication(ctx context.Context, in BuildInput, policy DistancePolicy) (*models.NetworkPublicationBuild, error) {
	if !in.valid() {
		return nil, ErrInvalidBuild
	}
	if !policy.valid() {
		return nil, ErrInvalidDistancePolicy
	}

	var result *models.NetworkPublicationBuild

	// Acquire the shared network lock before inspecting the current snapshot.
	// READ COMMITTED is intentional: a transaction waiting for the lock must
	// observe corrections and assignments committed by the previous holder.
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockNetwork(tx, in.NetworkID); err != nil {
			return err
		}

		report, err := NewRepository(tx).PreflightWithPolicy(
			ctx, in.NetworkID, in.SourceVersionID, policy,
		)
		if err != nil {
			return err
		}
		if !report.ReadyForPreparation {
			return fmt.Errorf("%w: %v", ErrPreparationBlocked, report.Blockers)
		}

		var sealed bool
		if err := tx.Raw(`
			SELECT sealed_at IS NOT NULL
			FROM feed_versions
			WHERE id = ? AND network_id = ?
			  AND kind = 'official' AND NOT active
		`, in.SourceVersionID, in.NetworkID).Scan(&sealed).Error; err != nil {
			return err
		}
		if !sealed {
			return ErrSourceNotSealed
		}
		if report.PreparationFingerprint != in.ExpectedFingerprint {
			return ErrPreparationStale
		}
		manifest := report.PreparationManifest
		if manifest == nil ||
			manifest.NetworkID != in.NetworkID ||
			manifest.SourceVersionID != in.SourceVersionID {
			return ErrPreparationSnapshotMismatch
		}
		fingerprint, err := manifest.Fingerprint()
		if err != nil {
			return err
		}
		if fingerprint != in.ExpectedFingerprint {
			return ErrPreparationSnapshotMismatch
		}

		// Revalidate before idempotent reuse: an old fingerprint must not
		// bypass a more recent correction or assignment revision.
		var existing models.NetworkPublicationBuild
		found := tx.Raw(`
			SELECT *
			FROM network_publication_builds
			WHERE network_id = ? AND source_version_id = ? AND fingerprint = ?
		`, in.NetworkID, in.SourceVersionID, fingerprint).Scan(&existing)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected == 1 {
			if err := verifySealedBuild(tx, &existing); err != nil {
				return err
			}
			result = &existing
			return nil
		}
		if found.RowsAffected != 0 {
			return ErrPreparationSnapshotMismatch
		}

		effectiveID := id.New()
		insert := tx.Exec(`
			INSERT INTO feed_versions (
				id, network_id, checksum, publisher, feed_version,
				start_date, end_date, active, created_at, updated_at,
				source_version_id
			)
			SELECT ?, network_id, ?, publisher, feed_version,
				start_date, end_date, false, now(), now(), id
			FROM feed_versions
			WHERE network_id = ? AND id = ?
			  AND kind = 'official' AND NOT active AND sealed_at IS NOT NULL
		`, effectiveID, "effective:"+fingerprint, in.NetworkID, in.SourceVersionID)
		if insert.Error != nil {
			return insert.Error
		}
		if insert.RowsAffected != 1 {
			return ErrSourceNotSealed
		}

		if err := copyOfficialData(tx, in.SourceVersionID, effectiveID); err != nil {
			return err
		}
		if err := materializeCorrections(tx, effectiveID, manifest); err != nil {
			return err
		}
		if err := materializeAssignments(tx, effectiveID, manifest); err != nil {
			return err
		}
		if err := recomputeEffectiveProjections(tx, effectiveID, policy.BlockingAboveM); err != nil {
			return err
		}
		if err := validateEffectiveData(tx, effectiveID, report); err != nil {
			return err
		}

		encoded, err := json.Marshal(manifest)
		if err != nil {
			return err
		}

		build := models.NetworkPublicationBuild{
			EffectiveVersionID: effectiveID,
			NetworkID:          in.NetworkID,
			SourceVersionID:    in.SourceVersionID,
			Fingerprint:        fingerprint,
			Manifest:           string(encoded),
			RequestedBy:        in.RequestedBy,
		}

		// The INSERT trigger seals the effective version as part of this
		// transaction. Any failure rolls back every copied row.
		if err := tx.Create(&build).Error; err != nil {
			return err
		}
		// Return the persisted receipt, including PostgreSQL's timestamp
		// precision. Creation and idempotent reuse expose the same values.
		var persisted models.NetworkPublicationBuild
		stored := tx.Raw(`SELECT * FROM network_publication_builds
			WHERE network_id=? AND effective_version_id=?`,
			in.NetworkID, effectiveID).Scan(&persisted)
		if stored.Error != nil {
			return stored.Error
		}
		if stored.RowsAffected != 1 || persisted.Fingerprint != fingerprint {
			return ErrPreparationSnapshotMismatch
		}
		if err := verifySealedBuild(tx, &persisted); err != nil {
			return err
		}
		result = &persisted
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})

	if err != nil {
		return nil, err
	}
	return result, nil
}

func verifySealedBuild(tx *gorm.DB, build *models.NetworkPublicationBuild) error {
	var manifest PreparationManifest
	if err := json.Unmarshal([]byte(build.Manifest), &manifest); err != nil {
		return err
	}
	digest, err := manifest.Fingerprint()
	if err != nil {
		return err
	}
	if digest != build.Fingerprint ||
		manifest.NetworkID != build.NetworkID ||
		manifest.SourceVersionID != build.SourceVersionID {
		return ErrPreparationSnapshotMismatch
	}

	var count int64
	if err := tx.Raw(`
		SELECT COUNT(*)
		FROM feed_versions f
		JOIN network_publication_builds b
		  ON b.effective_version_id = f.id AND b.network_id = f.network_id
		  AND b.source_version_id = f.source_version_id
		  AND b.created_at = f.sealed_at
		WHERE f.id = ? AND f.network_id = ? AND f.source_version_id = ?
		  AND f.kind = 'effective'
		  AND f.checksum = ?
	`, build.EffectiveVersionID, build.NetworkID, build.SourceVersionID,
		"effective:"+build.Fingerprint).Scan(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return ErrPreparationSnapshotMismatch
	}
	return nil
}

// Only fixed, internal SQL identifiers appear in the formatted query.
// All scoped identifiers supplied at runtime are bound parameters.
func copyOfficialData(tx *gorm.DB, sourceID, effectiveID string) error {
	tables := []struct{ name, columns string }{
		{"agencies", "agency_id, name, timezone"},
		{"routes", "route_id, agency_id, short_name, long_name, route_type"},
		{"trips", "trip_id, route_id, service_id, shape_id, headsign, direction_id"},
		{"stops", "stop_id, name, lat, lon"},
		{"stop_times", "trip_id, stop_id, stop_sequence, arrival_sec, departure_sec, shape_dist"},
		{"calendars", "service_id, monday, tuesday, wednesday, thursday, friday, saturday, sunday, start_date, end_date"},
		{"calendar_dates", "service_id, date, exception_type"},
		{"shapes", "shape_id, geom"},
	}
	for _, table := range tables {
		query := fmt.Sprintf(`
			INSERT INTO %s (id, feed_version_id, %s)
			SELECT replace(gen_random_uuid()::text, '-', ''), ?, %s
			FROM %s WHERE feed_version_id = ?
		`, table.name, table.columns, table.columns, table.name)
		if err := tx.Exec(query, effectiveID, sourceID).Error; err != nil {
			return fmt.Errorf("copy %s: %w", table.name, err)
		}
	}
	return nil
}

type buildStopPosition struct {
	StopID  string  `json:"stop_id"`
	BaseLat float64 `json:"base_lat"`
	BaseLon float64 `json:"base_lon"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
}

func decodeBuildPosition(value string) (overrides.Position, error) {
	var raw struct {
		Lat *float64 `json:"lat"`
		Lon *float64 `json:"lon"`
	}
	if err := json.Unmarshal([]byte(value), &raw); err != nil {
		return overrides.Position{}, err
	}
	if raw.Lat == nil || raw.Lon == nil {
		return overrides.Position{}, ErrPreparationSnapshotMismatch
	}
	position := overrides.Position{Lat: *raw.Lat, Lon: *raw.Lon}
	if !position.Valid() {
		return overrides.Position{}, ErrPreparationSnapshotMismatch
	}
	return position, nil
}

func materializeCorrections(tx *gorm.DB, effectiveID string, manifest *PreparationManifest) error {
	positions := make([]buildStopPosition, 0, len(manifest.Corrections))
	seen := make(map[string]bool)
	for _, correction := range manifest.Corrections {
		if correction.EntityKind != "stop" || correction.Field != "position" ||
			seen[correction.EntityID] {
			return ErrPreparationSnapshotMismatch
		}
		seen[correction.EntityID] = true

		switch correction.Disposition {
		case "ignore_missing":
			// Its applied decision is already verified by source preflight.
			continue
		case "apply":
			if correction.BaseVersionID != manifest.SourceVersionID {
				return ErrPreparationSnapshotMismatch
			}
		default:
			return ErrPreparationSnapshotMismatch
		}

		base, err := decodeBuildPosition(correction.BaseValue)
		if err != nil {
			return err
		}
		desired, err := decodeBuildPosition(correction.DesiredValue)
		if err != nil {
			return err
		}
		positions = append(positions, buildStopPosition{
			StopID:  correction.EntityID,
			BaseLat: base.Lat, BaseLon: base.Lon,
			Lat: desired.Lat, Lon: desired.Lon,
		})
	}
	if len(positions) == 0 {
		return nil
	}

	encoded, err := json.Marshal(positions)
	if err != nil {
		return err
	}
	result := tx.Exec(`
		UPDATE stops s
		SET lat = c.lat, lon = c.lon
		FROM jsonb_to_recordset(CAST(? AS jsonb)) AS c(
			stop_id text,
			base_lat double precision, base_lon double precision,
			lat double precision, lon double precision
		)
		WHERE s.feed_version_id = ? AND s.stop_id = c.stop_id
		  AND s.lat = c.base_lat AND s.lon = c.base_lon
	`, string(encoded), effectiveID)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(positions)) {
		return ErrPreparationSnapshotMismatch
	}
	return nil
}

func materializeAssignments(tx *gorm.DB, effectiveID string, manifest *PreparationManifest) error {
	rows := make([]models.RouteAssignment, 0, len(manifest.Assignments))
	for _, assignment := range manifest.Assignments {
		rows = append(rows, models.RouteAssignment{
			ID:            id.New(),
			FeedVersionID: effectiveID,
			RouteID:       assignment.RouteID,
			OperatorID:    assignment.OperatorID,
			DepotID:       assignment.DepotID,
		})
	}
	if len(rows) == 0 {
		return ErrPreparationSnapshotMismatch
	}
	result := tx.CreateInBatches(&rows, 500)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(rows)) {
		return ErrPreparationSnapshotMismatch
	}
	return nil
}

// Only operational trips receive projections. Never substitute fraction zero
// for a missing or invalid shape.
func recomputeEffectiveProjections(tx *gorm.DB, effectiveID string, maxDistanceM float64) error {
	type tripRow struct{ TripID, Geometry, Stops string }
	type stopRow struct {
		StopID            string
		Sequence, Arrival int
		Name              string
		Lon, Lat          float64
	}
	var trips []tripRow
	err := tx.Raw(`
        SELECT t.trip_id, ST_AsGeoJSON(sh.geom, 17) AS geometry,
            jsonb_agg(jsonb_build_object('StopID',st.stop_id,'Sequence',st.stop_sequence,
                'Arrival',st.arrival_sec,'Name',s.name,'Lon',s.lon,'Lat',s.lat)
                ORDER BY st.stop_sequence)::text AS stops
        FROM trips t
        JOIN stop_times st ON st.feed_version_id=t.feed_version_id AND st.trip_id=t.trip_id
        JOIN stops s ON s.feed_version_id=st.feed_version_id AND s.stop_id=st.stop_id
        JOIN shapes sh ON sh.feed_version_id=t.feed_version_id AND sh.shape_id=t.shape_id
        WHERE t.feed_version_id=? AND EXISTS (SELECT 1 FROM route_assignments a
            WHERE a.feed_version_id=t.feed_version_id AND a.route_id=t.route_id)
        GROUP BY t.trip_id, sh.geom ORDER BY t.trip_id`, effectiveID).Scan(&trips).Error
	if err != nil {
		return err
	}
	type projectionRow struct {
		ID, FeedVersionID, TripID, StopID string
		StopSequence                      int
		Frac                              float64
		ArrivalSec                        int
		StopName                          string
	}
	batch := make([]projectionRow, 0, 500)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := tx.Table("stop_fracs").Create(&batch).Error; err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}
	for _, trip := range trips {
		var geometry struct {
			Type        string
			Coordinates [][]float64
		}
		var stops []stopRow
		if err := json.Unmarshal([]byte(trip.Geometry), &geometry); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(trip.Stops), &stops); err != nil {
			return err
		}
		shape := make([]geo.ProjectionPoint, 0, len(geometry.Coordinates))
		if geometry.Type != "LineString" {
			return fmt.Errorf("%w: invalid_trip_shapes: %s", ErrEffectiveValidationFailed, trip.TripID)
		}
		for _, p := range geometry.Coordinates {
			if len(p) < 2 {
				return fmt.Errorf("%w: invalid_trip_shapes: %s", ErrEffectiveValidationFailed, trip.TripID)
			}
			shape = append(shape, geo.ProjectionPoint{Lon: p[0], Lat: p[1]})
		}
		points := make([]geo.ProjectionPoint, len(stops))
		for i, s := range stops {
			points[i] = geo.ProjectionPoint{Lon: s.Lon, Lat: s.Lat}
		}
		projections, err := geo.ProjectStops(shape, points, maxDistanceM)
		if err != nil {
			return fmt.Errorf("%w: decreasing_stop_projections or no admissible projection for trip %s: %v", ErrEffectiveValidationFailed, trip.TripID, err)
		}
		for i, s := range stops {
			batch = append(batch, projectionRow{id.New(), effectiveID, trip.TripID, s.StopID, s.Sequence, projections[i].Fraction, s.Arrival, s.Name})
			if len(batch) == cap(batch) {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	return flush()
}

// The network remains locked. These existing queries use live assignments,
// which are the same snapshot at build time. Activation must validate the
// frozen route_assignments instead, independently of later live edits.
func validateEffectiveData(tx *gorm.DB, effectiveID string, source *PreflightReport) error {
	networkID := source.Source.NetworkID
	report := &PreflightReport{
		Source:         source.Source,
		Blockers:       make([]PreflightIssue, 0),
		Warnings:       make([]PreflightIssue, 0),
		DistancePolicy: source.DistancePolicy,
	}
	if err := tx.Raw(operationalPreflightSQL, networkID, effectiveID).Scan(&report.Stats).Error; err != nil {
		return err
	}
	report.evaluateOperationalChecks()

	schedule, err := inspectSchedule(tx, networkID, effectiveID)
	if err != nil {
		return err
	}
	report.Schedule = *schedule
	report.evaluateScheduleChecks()

	distances, err := inspectDistancesWithSQL(tx, networkID, effectiveID, source.DistancePolicy, frozenStopDistanceSQL)
	if err != nil {
		return err
	}
	report.Distance = *distances
	report.DistanceEvaluated = true
	report.evaluateDistanceChecks()

	if report.Stats.Assignments != source.Stats.Assignments ||
		report.Stats.AssignedRoutes != source.Stats.AssignedRoutes ||
		report.Stats.AssignedTrips != source.Stats.AssignedTrips ||
		report.Stats.TotalRoutes != source.Stats.TotalRoutes ||
		report.Distance.CorrectedOccurrences != 0 {
		return ErrPreparationSnapshotMismatch
	}

	if !report.OperationalChecksPassed || !report.ScheduleChecksPassed || !report.DistanceChecksPassed {
		return fmt.Errorf("%w: %v", ErrEffectiveValidationFailed, report.Blockers)
	}
	return nil
}
