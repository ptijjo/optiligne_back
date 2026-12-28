package publications

import (
	"time"

	"gorm.io/gorm"
)

type ScheduleStats struct {
	Services                     int64 `json:"services"`
	TripsWithoutService          int64 `json:"tripsWithoutService"`
	MissingServiceDefinitions    int64 `json:"missingServiceDefinitions"`
	InvalidCalendars             int64 `json:"invalidCalendars"`
	InvalidCalendarExceptions    int64 `json:"invalidCalendarExceptions"`
	ServicesWithoutOperatingDays int64 `json:"servicesWithoutOperatingDays"`
	InvalidStopTimes             int64 `json:"invalidStopTimes"`
	DecreasingTripTimes          int64 `json:"decreasingTripTimes"`
	ProjectionTimeMismatches     int64 `json:"projectionTimeMismatches"`
}

type scheduleCalendar struct {
	ServiceID  string
	CalendarID string
	Monday     bool
	Tuesday    bool
	Wednesday  bool
	Thursday   bool
	Friday     bool
	Saturday   bool
	Sunday     bool
	StartDate  string
	EndDate    string
}

type scheduleException struct {
	ServiceID     string
	Date          string
	ExceptionType int
}

func parseServiceDate(value string) (time.Time, bool) {
	date, err := time.Parse("20060102", value)

	return date, err == nil &&
		len(value) == 8 &&
		date.Year() >= 1 &&
		date.Format("20060102") == value
}

func hasOperatingDay(
	calendar scheduleCalendar,
	start, end time.Time,
	removed map[string]bool,
) bool {
	weekdays := [...]bool{
		calendar.Sunday,
		calendar.Monday,
		calendar.Tuesday,
		calendar.Wednesday,
		calendar.Thursday,
		calendar.Friday,
		calendar.Saturday,
	}

	for weekday, enabled := range weekdays {
		if !enabled {
			continue
		}

		delta := (weekday - int(start.Weekday()) + 7) % 7

		for day := start.AddDate(0, 0, delta); !day.After(end); day = day.AddDate(0, 0, 7) {

			if !removed[day.Format("20060102")] {
				return true
			}
		}
	}

	return false
}

func inspectSchedule(
	tx *gorm.DB,
	networkID, versionID string,
) (*ScheduleStats, error) {
	return inspectScheduleWithScope(tx, networkID, versionID, scheduleScopeSQL)
}

func inspectScheduleWithScope(
	tx *gorm.DB, networkID, versionID, scope string,
) (*ScheduleStats, error) {
	var stats ScheduleStats

	if err := tx.Raw(
		scope+scheduleTimesChecksSQL,
		networkID,
		versionID,
	).Scan(&stats).Error; err != nil {
		return nil, err
	}

	var calendars []scheduleCalendar

	if err := tx.Raw(
		scope+scheduleCalendarsChecksSQL,
		networkID,
		versionID,
	).Scan(&calendars).Error; err != nil {
		return nil, err
	}

	var exceptions []scheduleException

	if err := tx.Raw(
		scope+scheduleExceptionsChecksSQL,
		networkID,
		versionID,
	).Scan(&exceptions).Error; err != nil {
		return nil, err
	}

	byService := make(map[string][]scheduleException)

	for _, exception := range exceptions {
		byService[exception.ServiceID] = append(
			byService[exception.ServiceID],
			exception,
		)
	}

	stats.Services = int64(len(calendars))

	for _, calendar := range calendars {
		entries := byService[calendar.ServiceID]

		if calendar.CalendarID == "" && len(entries) == 0 {
			stats.MissingServiceDefinitions++
			continue
		}

		seen := make(map[string]bool)
		removed := make(map[string]bool)
		hasAddition := false

		for _, exception := range entries {
			_, valid := parseServiceDate(exception.Date)

			if !valid ||
				seen[exception.Date] ||
				(exception.ExceptionType != 1 &&
					exception.ExceptionType != 2) {
				stats.InvalidCalendarExceptions++
				continue
			}

			seen[exception.Date] = true

			if exception.ExceptionType == 1 {
				hasAddition = true
			} else {
				removed[exception.Date] = true
			}
		}

		hasRegularService := false

		if calendar.CalendarID != "" {
			start, startValid := parseServiceDate(calendar.StartDate)
			end, endValid := parseServiceDate(calendar.EndDate)

			if !startValid || !endValid || end.Before(start) {
				stats.InvalidCalendars++
				continue
			}

			hasRegularService = hasOperatingDay(
				calendar, start, end, removed,
			)
		}

		if !hasAddition && !hasRegularService {
			stats.ServicesWithoutOperatingDays++
		}
	}

	return &stats, nil
}

func (r *PreflightReport) evaluateScheduleChecks() {
	s := r.Schedule

	r.addBlocker("trips_without_service", s.TripsWithoutService)
	r.addBlocker("missing_service_definitions", s.MissingServiceDefinitions)
	r.addBlocker("invalid_calendars", s.InvalidCalendars)
	r.addBlocker("invalid_calendar_exceptions", s.InvalidCalendarExceptions)
	r.addBlocker("services_without_operating_days", s.ServicesWithoutOperatingDays)
	r.addBlocker("invalid_stop_times", s.InvalidStopTimes)
	r.addBlocker("decreasing_trip_times", s.DecreasingTripTimes)
	r.addBlocker("projection_time_mismatches", s.ProjectionTimeMismatches)

	r.ScheduleChecksPassed =
		s.TripsWithoutService == 0 &&
			s.MissingServiceDefinitions == 0 &&
			s.InvalidCalendars == 0 &&
			s.InvalidCalendarExceptions == 0 &&
			s.ServicesWithoutOperatingDays == 0 &&
			s.InvalidStopTimes == 0 &&
			s.DecreasingTripTimes == 0 &&
			s.ProjectionTimeMismatches == 0
}

const scheduleScopeSQL = publicationTargetSQL + liveAssignmentScopeSQL + scheduleEligibleSQL
const frozenScheduleScopeSQL = publicationTargetSQL + frozenAssignmentScopeSQL + scheduleEligibleSQL

const scheduleEligibleSQL = `,
eligible_trips AS (
    SELECT t.*
    FROM trips t
    JOIN target p ON p.version_id = t.feed_version_id
    WHERE EXISTS (
        SELECT 1
        FROM routes r
        JOIN active_assignments a ON a.route_id = r.route_id
        WHERE r.feed_version_id = t.feed_version_id AND r.route_id = t.route_id
    )
),
services AS (
    SELECT DISTINCT service_id
    FROM eligible_trips
    WHERE NULLIF(btrim(service_id), '') IS NOT NULL
)
`

const scheduleTimesChecksSQL = `,
ordered_times AS (
    SELECT
        st.stop_sequence,
        st.arrival_sec,
        st.departure_sec,
        LAG(st.departure_sec) OVER (
            PARTITION BY st.trip_id
            ORDER BY st.stop_sequence
        ) AS previous_departure,
        f.id IS NOT NULL AS projection_exists,
        f.arrival_sec AS projected_arrival
    FROM eligible_trips t
    JOIN stop_times st
      ON st.feed_version_id = t.feed_version_id
     AND st.trip_id = t.trip_id
    LEFT JOIN stop_fracs f
      ON f.feed_version_id = st.feed_version_id
     AND f.trip_id = st.trip_id
     AND f.stop_sequence = st.stop_sequence
)
SELECT
    (
        SELECT COUNT(*)
        FROM eligible_trips
        WHERE NULLIF(btrim(service_id), '') IS NULL
    ) AS trips_without_service,
    (
        SELECT COUNT(*)
        FROM ordered_times
        WHERE arrival_sec IS NULL
           OR departure_sec IS NULL
           OR arrival_sec < 0
           OR departure_sec < arrival_sec
           OR stop_sequence < 0
    ) AS invalid_stop_times,
    (
        SELECT COUNT(*)
        FROM ordered_times
        WHERE arrival_sec < previous_departure
    ) AS decreasing_trip_times,
    (
        SELECT COUNT(*)
        FROM ordered_times
        WHERE projection_exists
          AND projected_arrival IS DISTINCT FROM arrival_sec
    ) AS projection_time_mismatches
`

const scheduleCalendarsChecksSQL = `
SELECT
    s.service_id,
    COALESCE(c.id, '') AS calendar_id,
    COALESCE(c.monday, false) AS monday,
    COALESCE(c.tuesday, false) AS tuesday,
    COALESCE(c.wednesday, false) AS wednesday,
    COALESCE(c.thursday, false) AS thursday,
    COALESCE(c.friday, false) AS friday,
    COALESCE(c.saturday, false) AS saturday,
    COALESCE(c.sunday, false) AS sunday,
    COALESCE(c.start_date, '') AS start_date,
    COALESCE(c.end_date, '') AS end_date
FROM services s
CROSS JOIN target p
LEFT JOIN calendars c
  ON c.feed_version_id = p.version_id
 AND c.service_id = s.service_id
`

const scheduleExceptionsChecksSQL = `
SELECT d.service_id, d.date, d.exception_type
FROM calendar_dates d
JOIN target p ON p.version_id = d.feed_version_id
JOIN services s ON s.service_id = d.service_id
ORDER BY d.service_id, d.date, d.id
`
