package publications

import (
	"errors"
	"math"

	"gorm.io/gorm"
)

var ErrInvalidDistancePolicy = errors.New("invalid distance policy")

type DistancePolicy struct {
	WarningAboveM  float64 `json:"warningAboveM"`
	BlockingAboveM float64 `json:"blockingAboveM"`
}

func DefaultDistancePolicy() DistancePolicy {
	return DistancePolicy{
		WarningAboveM:  50,
		BlockingAboveM: 150,
	}
}

func (p DistancePolicy) valid() bool {
	return p.WarningAboveM > 0 &&
		p.BlockingAboveM > p.WarningAboveM &&
		!math.IsInf(p.BlockingAboveM, 0)
}

type DistanceStats struct {
	Checked              int64   `json:"checked"`
	Unchecked            int64   `json:"unchecked"`
	WarningCount         int64   `json:"warningCount"`
	BlockingCount        int64   `json:"blockingCount"`
	CorrectedOccurrences int64   `json:"correctedOccurrences"`
	MaxOffsetM           float64 `json:"maxOffsetM"`
}

func inspectDistances(
	tx *gorm.DB,
	networkID, versionID string,
	policy DistancePolicy,
) (*DistanceStats, error) {
	return inspectDistancesWithSQL(tx, networkID, versionID, policy, stopDistanceSQL)
}

func inspectDistancesWithSQL(
	tx *gorm.DB, networkID, versionID string, policy DistancePolicy, query string,
) (*DistanceStats, error) {
	var stats DistanceStats

	err := tx.Raw(
		query,
		networkID,
		versionID,
		policy.WarningAboveM,
		policy.BlockingAboveM,
		policy.BlockingAboveM,
	).Scan(&stats).Error

	if err != nil {
		return nil, err
	}

	return &stats, nil
}

func (r *PreflightReport) evaluateDistanceChecks() {
	d := r.Distance

	if d.Checked == 0 {
		r.addBlocker("no_stop_distances", 1)
	}

	r.addBlocker("unchecked_stop_distances", d.Unchecked)
	r.addBlocker("stop_distances_exceeded", d.BlockingCount)

	if d.WarningCount > 0 {
		r.Warnings = append(r.Warnings, PreflightIssue{
			Code:  "stop_distance_warning",
			Count: d.WarningCount,
		})
	}

	r.DistanceChecksPassed =
		d.Checked > 0 &&
			d.Unchecked == 0 &&
			d.BlockingCount == 0
}

const stopDistanceSQL = scheduleScopeSQL + latestPositionsSQL + stopPairsSQL + draftPositionsSQL + distanceMeasurementsSQL
const frozenStopDistanceSQL = frozenScheduleScopeSQL + selectedPositionsSQL + distanceMeasurementStartSQL + selectedDistanceSQL + distanceMeasurementEndSQL

const latestPositionsSQL = `,
latest_positions AS (
    SELECT DISTINCT ON (o.entity_id)
        o.id,
        o.entity_id,
        o.base_version_id,
        o.desired_value
    FROM manual_overrides o
    JOIN target p ON p.network_id = o.network_id
    WHERE o.entity_kind = 'stop'
      AND o.field = 'position'
    ORDER BY o.entity_id, o.revision DESC
)
`

const stopPairsSQL = `,
stop_pairs AS (
    SELECT
        t.feed_version_id,
        t.shape_id,
        st.stop_id,
        COUNT(*) AS occurrences
    FROM eligible_trips t
    JOIN stop_times st
      ON st.feed_version_id = t.feed_version_id
     AND st.trip_id = t.trip_id
    GROUP BY
        t.feed_version_id,
        t.shape_id,
        st.stop_id
)
`

const draftPositionsSQL = `,
positions AS (
    SELECT
        sp.occurrences,
        sh.geom,
        s.id IS NOT NULL AS stop_exists,
        o.id IS NOT NULL AS correction_used,
        COALESCE(
            (o.desired_value->>'lat')::double precision,
            s.lat
        ) AS lat,
        COALESCE(
            (o.desired_value->>'lon')::double precision,
            s.lon
        ) AS lon
    FROM stop_pairs sp
    LEFT JOIN stops s
      ON s.feed_version_id = sp.feed_version_id
     AND s.stop_id = sp.stop_id
    LEFT JOIN shapes sh
      ON sh.feed_version_id = sp.feed_version_id
     AND sh.shape_id = sp.shape_id
    LEFT JOIN latest_positions o
      ON o.entity_id = sp.stop_id
     AND o.base_version_id = sp.feed_version_id
)
`

// A rollback uses only materialized stop coordinates; no current override is read.
const frozenPositionsSQL = `,
positions AS (
    SELECT sp.occurrences, sh.geom, s.id IS NOT NULL AS stop_exists,
           false AS correction_used, s.lat, s.lon
    FROM stop_pairs sp
    LEFT JOIN stops s ON s.feed_version_id=sp.feed_version_id AND s.stop_id=sp.stop_id
    LEFT JOIN shapes sh ON sh.feed_version_id=sp.feed_version_id AND sh.shape_id=sp.shape_id
)
`

// Each occurrence has its own selected fraction, including repeated stops.
const selectedPositionsSQL = `,
positions AS (
    SELECT 1 AS occurrences, sh.geom, s.id IS NOT NULL AS stop_exists,
           false AS correction_used, s.lat, s.lon, f.frac
    FROM eligible_trips t
    JOIN stop_times st ON st.feed_version_id=t.feed_version_id AND st.trip_id=t.trip_id
    LEFT JOIN stops s ON s.feed_version_id=st.feed_version_id AND s.stop_id=st.stop_id
    LEFT JOIN shapes sh ON sh.feed_version_id=t.feed_version_id AND sh.shape_id=t.shape_id
    LEFT JOIN stop_fracs f ON f.feed_version_id=st.feed_version_id AND f.trip_id=st.trip_id
        AND f.stop_sequence=st.stop_sequence AND f.stop_id=st.stop_id
)
`

const distanceMeasurementsSQL = distanceMeasurementStartSQL + `geom::geography` + distanceMeasurementEndSQL
const selectedDistanceSQL = `CASE WHEN frac BETWEEN 0 AND 1 THEN ST_LineInterpolatePoint(geom, frac)::geography ELSE NULL END`

const distanceMeasurementStartSQL = `,
measurements AS MATERIALIZED (
    SELECT
        occurrences,
        correction_used,
        CASE
            WHEN stop_exists
             AND lat BETWEEN -90 AND 90
             AND lon BETWEEN -180 AND 180
             AND geom IS NOT NULL
             AND ST_SRID(geom) = 4326
             AND NOT ST_IsEmpty(geom)
             AND ST_IsValid(geom)
             AND ST_NPoints(geom) >= 2
             AND ST_Length(geom) > 0
             AND ST_Length(geom) < 'Infinity'::double precision
             AND ST_XMin(geom) >= -180
             AND ST_XMax(geom) <= 180
             AND ST_YMin(geom) >= -90
             AND ST_YMax(geom) <= 90
            THEN ST_Distance(
                `
const distanceMeasurementEndSQL = `,
                ST_SetSRID(
                    ST_MakePoint(lon, lat),
                    4326
                )::geography
            )
            ELSE NULL
        END AS distance_m
    FROM positions
),
distances AS (
    SELECT
        occurrences,
        correction_used,
        CASE
            WHEN distance_m >= 0
             AND distance_m < 'Infinity'::double precision
            THEN distance_m
            ELSE NULL
        END AS offset_m
    FROM measurements
)
SELECT
    COALESCE(
        SUM(occurrences) FILTER (WHERE offset_m IS NOT NULL),
        0
    ) AS checked,
    COALESCE(
        SUM(occurrences) FILTER (WHERE offset_m IS NULL),
        0
    ) AS unchecked,
    COALESCE(
        SUM(occurrences) FILTER (
            WHERE offset_m > ? AND offset_m <= ?
        ),
        0
    ) AS warning_count,
    COALESCE(
        SUM(occurrences) FILTER (WHERE offset_m > ?),
        0
    ) AS blocking_count,
    COALESCE(
        SUM(occurrences) FILTER (WHERE correction_used),
        0
    ) AS corrected_occurrences,
    COALESCE(MAX(offset_m), 0) AS max_offset_m
FROM distances
`
