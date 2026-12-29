package publications

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"gorm.io/gorm"
)

var ErrInvalidPreflight = errors.New("invalid publication preflight")

type PreflightIssue struct {
	Code  string `json:"code"`
	Count int64  `json:"count"`
}

type PreflightStats struct {
	TotalRoutes                int64 `json:"totalRoutes"`
	Assignments                int64 `json:"assignments"`
	AssignedRoutes             int64 `json:"assignedRoutes"`
	AssignedTrips              int64 `json:"assignedTrips"`
	MissingAssignedRoutes      int64 `json:"missingAssignedRoutes"`
	AssignedRoutesWithoutTrips int64 `json:"assignedRoutesWithoutTrips"`
	InvalidTripShapes          int64 `json:"invalidTripShapes"`
	TripsWithInsufficientStops int64 `json:"tripsWithInsufficientStops"`
	MissingStops               int64 `json:"missingStops"`
	InvalidStopPositions       int64 `json:"invalidStopPositions"`
	InvalidStopProjections     int64 `json:"invalidStopProjections"`
	ExtraStopProjections       int64 `json:"extraStopProjections"`
	DecreasingStopProjections  int64 `json:"decreasingStopProjections"`
}

type PreflightReport struct {
	Source                  SourceView
	Stats                   PreflightStats
	Blockers                []PreflightIssue
	OperationalChecksPassed bool
	Corrections             overrides.PublicationCorrectionReadiness
	CorrectionChecksPassed  bool
	Schedule                ScheduleStats
	ScheduleChecksPassed    bool

	DistancePolicy       DistancePolicy
	Distance             DistanceStats
	DistanceEvaluated    bool
	DistanceChecksPassed bool
	Warnings             []PreflightIssue
	ReadyForPreparation  bool

	PreparationManifest    *PreparationManifest `json:"-"`
	PreparationFingerprint string               `json:"preparationFingerprint,omitempty"`
}

func (r *Repository) Preflight(
	ctx context.Context,
	networkID, versionID string,
) (*PreflightReport, error) {
	return r.PreflightWithPolicy(
		ctx, networkID, versionID, DefaultDistancePolicy(),
	)
}

func (r *Repository) PreflightWithPolicy(
	ctx context.Context,
	networkID, versionID string,
	policy DistancePolicy,
) (*PreflightReport, error) {
	if !policy.valid() {
		return nil, ErrInvalidDistancePolicy
	}
	if !validIdentifier(networkID, 32) ||
		!validIdentifier(versionID, 32) {
		return nil, ErrInvalidPreflight
	}

	var report *PreflightReport

	err := r.db.WithContext(ctx).Transaction(
		func(tx *gorm.DB) error {
			source, err := loadSource(
				tx, networkID, versionID, false,
			)

			if err != nil {
				return err
			}

			report = &PreflightReport{
				Source:   *source,
				Blockers: make([]PreflightIssue, 0),
				Warnings: make([]PreflightIssue, 0),
			}

			if err := tx.Raw(
				operationalPreflightSQL,
				networkID,
				versionID,
			).Scan(&report.Stats).Error; err != nil {
				return err
			}

			report.evaluateSourceOperationalChecks()

			corrections, err := overrides.NewRepository(tx).
				PublicationCorrections(ctx, networkID, versionID)

			if err != nil {
				return err
			}

			report.Corrections = *corrections
			report.CorrectionChecksPassed = corrections.Passed()

			schedule, err := inspectSchedule(tx, networkID, versionID)
			if err != nil {
				return err
			}

			report.Schedule = *schedule
			report.evaluateScheduleChecks()

			report.DistancePolicy = policy

			if report.CorrectionChecksPassed {
				distances, err := inspectDistances(
					tx, networkID, versionID, policy,
				)
				if err != nil {
					return err
				}

				report.Distance = *distances
				report.DistanceEvaluated = true
				report.evaluateDistanceChecks()
			} else {
				report.addBlocker("distance_checks_deferred", 1)
			}

			report.ReadyForPreparation =
				report.OperationalChecksPassed &&
					report.CorrectionChecksPassed &&
					report.ScheduleChecksPassed &&
					report.DistanceChecksPassed

			if report.ReadyForPreparation {
				if err := snapshotPreparation(tx, report); err != nil {
					return err
				}
			}

			report.addBlocker(
				"corrections_need_reconciliation",
				corrections.Pending,
			)
			report.addBlocker(
				"invalid_manual_corrections",
				corrections.Invalid,
			)
			report.addBlocker(
				"unsupported_manual_corrections",
				corrections.Unsupported,
			)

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

	return report, nil
}

func (r *PreflightReport) addBlocker(code string, count int64) {
	if count > 0 {
		r.Blockers = append(r.Blockers, PreflightIssue{
			Code:  code,
			Count: count,
		})
	}
}

func (r *PreflightReport) evaluateSourceOperationalChecks() {
	r.evaluateOperationalChecks()
	for i, issue := range r.Blockers {
		if issue.Code == "decreasing_stop_projections" {
			r.Warnings = append(r.Warnings, issue)
			r.Blockers = append(r.Blockers[:i], r.Blockers[i+1:]...)
			break
		}
	}
	r.OperationalChecksPassed = len(r.Blockers) == 0
}

func (r *PreflightReport) evaluateOperationalChecks() {
	if r.Source.Active {
		r.addBlocker("source_active", 1)
	}

	switch r.Source.ReviewStatus {
	case models.FeedSourceApproved:
	case models.FeedSourceTest:
		r.addBlocker("source_is_test", 1)
	default:
		r.addBlocker("source_unverified", 1)
	}

	r.evaluateOperationalDataChecks()
}

func (r *PreflightReport) evaluateOperationalDataChecks() {
	s := r.Stats

	if s.Assignments == 0 {
		r.addBlocker("no_assignments", 1)
	}

	r.addBlocker("assigned_routes_missing", s.MissingAssignedRoutes)
	r.addBlocker("assigned_routes_without_trips", s.AssignedRoutesWithoutTrips)
	r.addBlocker("invalid_trip_shapes", s.InvalidTripShapes)
	r.addBlocker("trips_with_insufficient_stops", s.TripsWithInsufficientStops)
	r.addBlocker("missing_stops", s.MissingStops)
	r.addBlocker("invalid_stop_positions", s.InvalidStopPositions)
	r.addBlocker("invalid_stop_projections", s.InvalidStopProjections)
	r.addBlocker("extra_stop_projections", s.ExtraStopProjections)
	r.addBlocker("decreasing_stop_projections", s.DecreasingStopProjections)

	r.OperationalChecksPassed = len(r.Blockers) == 0
}

// Use identical checks for a draft and a sealed historical version, but
// select their assignments from different, explicitly scoped tables.
const publicationTargetSQL = `
WITH target AS (
    SELECT CAST(? AS text) AS network_id, CAST(? AS text) AS version_id
)
`

const liveAssignmentScopeSQL = `,
active_assignments AS (
    SELECT a.route_id
    FROM network_route_assignments a
    JOIN target p ON p.network_id = a.network_id
    WHERE a.revoked_at IS NULL
)
`

const frozenAssignmentScopeSQL = `,
active_assignments AS (
    SELECT a.route_id
    FROM route_assignments a
    JOIN target p ON p.version_id = a.feed_version_id
    JOIN feed_versions f ON f.id = p.version_id AND f.network_id = p.network_id
)
`

const operationalPreflightSQL = publicationTargetSQL + liveAssignmentScopeSQL + operationalChecksSQL
const frozenOperationalSQL = publicationTargetSQL + frozenAssignmentScopeSQL + operationalChecksSQL

const operationalChecksSQL = `,
assigned_routes AS (
    SELECT DISTINCT route_id
    FROM active_assignments
),
present_routes AS (
    SELECT r.route_id
    FROM routes r
    JOIN target p ON p.version_id = r.feed_version_id
    JOIN assigned_routes a ON a.route_id = r.route_id
),
eligible_trips AS (
    SELECT t.feed_version_id, t.trip_id, t.route_id, t.shape_id
    FROM trips t
    JOIN target p ON p.version_id = t.feed_version_id
    JOIN present_routes r ON r.route_id = t.route_id
),
stop_rows AS (
    SELECT
        st.trip_id,
        st.stop_id,
        st.stop_sequence,
        s.id IS NOT NULL AS stop_exists,
        s.lat,
        s.lon,
        f.id IS NOT NULL AS projection_exists,
        f.stop_id AS projected_stop_id,
        f.frac,
        LAG(f.frac) OVER (
            PARTITION BY st.trip_id
            ORDER BY st.stop_sequence
        ) AS previous_frac
    FROM eligible_trips t
    JOIN stop_times st
        ON st.feed_version_id = t.feed_version_id
        AND st.trip_id = t.trip_id
    LEFT JOIN stops s
        ON s.feed_version_id = st.feed_version_id
        AND s.stop_id = st.stop_id
    LEFT JOIN stop_fracs f
        ON f.feed_version_id = st.feed_version_id
        AND f.trip_id = st.trip_id
        AND f.stop_sequence = st.stop_sequence
)
SELECT
    (
        SELECT COUNT(*)
        FROM routes r
        JOIN target p ON p.version_id = r.feed_version_id
    ) AS total_routes,
    (
        SELECT COUNT(*) FROM active_assignments
    ) AS assignments,
    (
        SELECT COUNT(*) FROM assigned_routes
    ) AS assigned_routes,
    (
        SELECT COUNT(*) FROM eligible_trips
    ) AS assigned_trips,
    (
        SELECT COUNT(*)
        FROM assigned_routes a
        WHERE NOT EXISTS (
            SELECT 1
            FROM present_routes r
            WHERE r.route_id = a.route_id
        )
    ) AS missing_assigned_routes,
    (
        SELECT COUNT(*)
        FROM present_routes r
        WHERE NOT EXISTS (
            SELECT 1
            FROM eligible_trips t
            WHERE t.route_id = r.route_id
        )
    ) AS assigned_routes_without_trips,
    (
        SELECT COUNT(*)
        FROM eligible_trips t
        WHERE NOT EXISTS (
            SELECT 1
            FROM shapes sh
            WHERE sh.feed_version_id = t.feed_version_id
              AND sh.shape_id = t.shape_id
              AND NULLIF(btrim(t.shape_id), '') IS NOT NULL
              AND sh.geom IS NOT NULL
              AND ST_SRID(sh.geom) = 4326
              AND NOT ST_IsEmpty(sh.geom)
              AND ST_IsValid(sh.geom)
              AND ST_NPoints(sh.geom) >= 2
              AND ST_Length(sh.geom) > 0
              AND ST_Length(sh.geom) < 'Infinity'::double precision
              AND ST_XMin(sh.geom) >= -180
              AND ST_XMax(sh.geom) <= 180
              AND ST_YMin(sh.geom) >= -90
              AND ST_YMax(sh.geom) <= 90
        )
    ) AS invalid_trip_shapes,
    (
        SELECT COUNT(*)
        FROM eligible_trips t
        WHERE (
            SELECT COUNT(*)
            FROM stop_times st
            WHERE st.feed_version_id = t.feed_version_id
              AND st.trip_id = t.trip_id
        ) < 2
    ) AS trips_with_insufficient_stops,
    (
        SELECT COUNT(*)
        FROM stop_rows
        WHERE NOT stop_exists
    ) AS missing_stops,
    (
        SELECT COUNT(*)
        FROM stop_rows
        WHERE stop_exists
          AND (
            lat IS NULL OR lon IS NULL
            OR NOT (lat BETWEEN -90 AND 90)
            OR NOT (lon BETWEEN -180 AND 180)
          )
    ) AS invalid_stop_positions,
    (
        SELECT COUNT(*)
        FROM stop_rows
        WHERE NOT projection_exists
           OR projected_stop_id IS DISTINCT FROM stop_id
           OR frac IS NULL
           OR NOT (frac BETWEEN 0 AND 1)
    ) AS invalid_stop_projections,
    (
        SELECT COUNT(*)
        FROM eligible_trips t
        JOIN stop_fracs f
            ON f.feed_version_id = t.feed_version_id
            AND f.trip_id = t.trip_id
        WHERE NOT EXISTS (
            SELECT 1
            FROM stop_times st
            WHERE st.feed_version_id = f.feed_version_id
              AND st.trip_id = f.trip_id
              AND st.stop_sequence = f.stop_sequence
        )
    ) AS extra_stop_projections,
    (
        SELECT COUNT(*)
        FROM stop_rows
        WHERE frac < previous_frac
    ) AS decreasing_stop_projections
`
