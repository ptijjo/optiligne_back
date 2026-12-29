package publications

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/gorm"
)

var (
	ErrInvalidRollback                = errors.New("invalid publication rollback")
	ErrRollbackNotPreviouslyPublished = errors.New("rollback target was never published")
	ErrRollbackExpired                = errors.New("rollback target contains routes without remaining operating days")
)

type RollbackInput struct {
	NetworkID                string
	EffectiveVersionID       string
	ExpectedFingerprint      string
	ExpectedRevision         int64
	ExpectedCurrentVersionID string
	RequestedBy              string
	Reason                   string
}

func (in RollbackInput) valid() bool {
	current := in.ExpectedCurrentVersionID
	return in.ExpectedRevision > 0 && (ActivationInput{
		NetworkID:                 in.NetworkID,
		EffectiveVersionID:        in.EffectiveVersionID,
		ExpectedFingerprint:       in.ExpectedFingerprint,
		ExpectedRevision:          in.ExpectedRevision,
		ExpectedPreviousVersionID: &current,
		RequestedBy:               in.RequestedBy,
		Reason:                    in.Reason,
	}).valid()
}

// RollbackPublication restores a previously published sealed effective feed.
// It never reconciles current drafts or rewrites any versioned GTFS data.
func (r *Repository) RollbackPublication(ctx context.Context, in RollbackInput, policy DistancePolicy) (*models.NetworkPublicationEvent, error) {
	return r.rollbackPublicationAt(ctx, in, policy, time.Now)
}

func (r *Repository) rollbackPublicationAt(ctx context.Context, in RollbackInput, policy DistancePolicy, now func() time.Time) (*models.NetworkPublicationEvent, error) {
	if !in.valid() {
		return nil, ErrInvalidRollback
	}
	if !policy.valid() {
		return nil, ErrInvalidDistancePolicy
	}
	var event models.NetworkPublicationEvent
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var isolation string
		if err := tx.Raw("SHOW transaction_isolation").Scan(&isolation).Error; err != nil {
			return err
		}
		if isolation != "read committed" {
			return ErrActivationIsolation
		}
		if err := lockNetwork(tx, in.NetworkID); err != nil {
			return err
		}
		var network struct {
			Enabled  bool
			Timezone string
		}
		if err := tx.Raw("SELECT enabled,timezone FROM networks WHERE id=?", in.NetworkID).Scan(&network).Error; err != nil {
			return err
		}
		if !network.Enabled {
			return ErrActivationRejected
		}
		if strings.TrimSpace(network.Timezone) == "" {
			return ErrActivationRejected
		}
		location, err := time.LoadLocation(network.Timezone)
		if err != nil {
			return fmt.Errorf("invalid network timezone: %w", err)
		}
		var latest models.NetworkPublicationEvent
		found := tx.Raw(`SELECT * FROM network_publication_events
			WHERE network_id=? ORDER BY revision DESC LIMIT 1`, in.NetworkID).Scan(&latest)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 1 || latest.Revision != in.ExpectedRevision ||
			latest.EffectiveVersionID != in.ExpectedCurrentVersionID {
			return ErrActivationConflict
		}
		if latest.Action == "legacy_restored" {
			return ErrActivationRejected
		}
		var build models.NetworkPublicationBuild
		found = tx.Raw(`SELECT * FROM network_publication_builds
			WHERE network_id=? AND effective_version_id=?`, in.NetworkID, in.EffectiveVersionID).Scan(&build)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 1 {
			return ErrPublicationBuildNotFound
		}
		if build.Fingerprint != in.ExpectedFingerprint {
			return ErrPreparationStale
		}
		if err := verifySealedBuild(tx, &build); err != nil {
			return err
		}
		var published bool
		if err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM network_publication_events
			WHERE network_id=? AND effective_version_id=? AND revision<? AND fingerprint=?)`,
			in.NetworkID, in.EffectiveVersionID, in.ExpectedRevision, build.Fingerprint).Scan(&published).Error; err != nil {
			return err
		}
		if !published {
			return ErrRollbackNotPreviouslyPublished
		}

		// Check the frozen data, not the current preparation fingerprint.
		// No network_route_assignments or manual_overrides are consulted here.
		if err := validateFrozenRollback(tx, &build, policy); err != nil {
			return err
		}

		if err := tx.Exec("LOCK TABLE feed_versions IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
			return err
		}
		// Compute the business date after waiting for the global writer lock.
		local := now().In(location)
		day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
		if err := validateRemainingOperatingDays(tx, in.NetworkID, in.EffectiveVersionID, day); err != nil {
			return err
		}
		if err := rejectActivationIdentityCollisions(tx, in.NetworkID, in.EffectiveVersionID, false); err != nil {
			return err
		}

		insert := tx.Raw(`INSERT INTO network_publication_events
			(id,network_id,revision,action,previous_version_id,effective_version_id,
			fingerprint,retired_legacy_version_id,requested_by,reason)
			VALUES (?,?,?,'rolled_back',?,?,?,NULL,?,?)
			RETURNING id,network_id,revision,action,previous_version_id,effective_version_id,
			fingerprint,retired_legacy_version_id,requested_by,reason,created_at`,
			id.New(), in.NetworkID, in.ExpectedRevision+1, in.ExpectedCurrentVersionID,
			in.EffectiveVersionID, build.Fingerprint, in.RequestedBy, strings.TrimSpace(in.Reason)).Scan(&event)
		if insert.Error != nil {
			var state interface{ SQLState() string }
			if errors.As(insert.Error, &state) && state.SQLState() == "55000" {
				return fmt.Errorf("%w: %w", ErrActivationRejected, insert.Error)
			}
			return insert.Error
		}
		if insert.RowsAffected != 1 || event.Revision != in.ExpectedRevision+1 ||
			event.EffectiveVersionID != in.EffectiveVersionID {
			return ErrPreparationSnapshotMismatch
		}
		var activeCount int64
		if err := tx.Raw(`SELECT count(*) FROM feed_versions
			WHERE network_id=? AND active AND id=?`, in.NetworkID, in.EffectiveVersionID).Scan(&activeCount).Error; err != nil {
			return err
		}
		if activeCount != 1 {
			return ErrPreparationSnapshotMismatch
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	return &event, nil
}

func validateFrozenRollback(tx *gorm.DB, build *models.NetworkPublicationBuild, policy DistancePolicy) error {
	var manifest PreparationManifest
	if err := json.Unmarshal([]byte(build.Manifest), &manifest); err != nil {
		return err
	}
	source, err := loadSource(tx, build.NetworkID, build.SourceVersionID, false)
	if err != nil {
		return err
	}
	if source.Checksum != manifest.SourceChecksum || source.ReviewStatus != models.FeedSourceApproved || source.Active || source.ReviewedAt == nil {
		return ErrPreparationSnapshotMismatch
	}
	var mismatch bool
	if err := tx.Raw(`WITH expected AS (
		SELECT "routeId" AS route_id, "operatorId" AS operator_id, "depotId" AS depot_id
		FROM jsonb_to_recordset(CAST(? AS jsonb)->'assignments')
			AS e("routeId" text,"operatorId" text,"depotId" text)
	), frozen AS (
		SELECT route_id,operator_id,depot_id FROM route_assignments WHERE feed_version_id=?
	)
	SELECT EXISTS (
		(SELECT * FROM expected EXCEPT ALL SELECT * FROM frozen)
		UNION ALL
		(SELECT * FROM frozen EXCEPT ALL SELECT * FROM expected)
		UNION ALL
		SELECT a.route_id,a.operator_id,a.depot_id FROM frozen a
		WHERE NOT EXISTS (SELECT 1 FROM operators o JOIN depots d ON d.operator_id=o.id
			WHERE o.id=a.operator_id AND d.id=a.depot_id)
	)`, build.Manifest, build.EffectiveVersionID).Scan(&mismatch).Error; err != nil {
		return err
	}
	if mismatch {
		return ErrPreparationSnapshotMismatch
	}

	report := &PreflightReport{Source: *source, DistancePolicy: policy}
	if err := tx.Raw(frozenOperationalSQL, build.NetworkID, build.EffectiveVersionID).Scan(&report.Stats).Error; err != nil {
		return err
	}
	report.evaluateOperationalChecks()
	schedule, err := inspectScheduleWithScope(tx, build.NetworkID, build.EffectiveVersionID, frozenScheduleScopeSQL)
	if err != nil {
		return err
	}
	report.Schedule = *schedule
	report.evaluateScheduleChecks()
	distances, err := inspectDistancesWithSQL(tx, build.NetworkID, build.EffectiveVersionID, policy, frozenStopDistanceSQL)
	if err != nil {
		return err
	}
	report.Distance = *distances
	report.DistanceEvaluated = true
	report.evaluateDistanceChecks()
	if !report.OperationalChecksPassed || !report.ScheduleChecksPassed || !report.DistanceChecksPassed {
		return fmt.Errorf("%w: %v", ErrEffectiveValidationFailed, report.Blockers)
	}
	return nil
}

// Require at least one remaining service day per assigned route. Expired
// individual service IDs are normal; a wholly expired route is not.
func validateRemainingOperatingDays(tx *gorm.DB, networkID, versionID string, day time.Time) error {
	return validateRemainingOperatingDaysWithScope(tx, networkID, versionID, day, frozenScheduleScopeSQL)
}

func validateRemainingOperatingDaysWithScope(tx *gorm.DB, networkID, versionID string, day time.Time, scope string) error {
	var calendars []scheduleCalendar
	if err := tx.Raw(scope+scheduleCalendarsChecksSQL, networkID, versionID).Scan(&calendars).Error; err != nil {
		return err
	}
	var exceptions []scheduleException
	if err := tx.Raw(scope+scheduleExceptionsChecksSQL, networkID, versionID).Scan(&exceptions).Error; err != nil {
		return err
	}
	removed := make(map[string]map[string]bool)
	future := make(map[string]bool)
	for _, e := range exceptions {
		date, valid := parseServiceDate(e.Date)
		if !valid {
			return ErrEffectiveValidationFailed
		}
		if e.ExceptionType == 1 && !date.Before(day) {
			future[e.ServiceID] = true
		}
		if e.ExceptionType == 2 {
			if removed[e.ServiceID] == nil {
				removed[e.ServiceID] = make(map[string]bool)
			}
			removed[e.ServiceID][e.Date] = true
		}
	}
	for _, c := range calendars {
		if c.CalendarID == "" || future[c.ServiceID] {
			continue
		}
		start, validStart := parseServiceDate(c.StartDate)
		end, validEnd := parseServiceDate(c.EndDate)
		if !validStart || !validEnd {
			return ErrEffectiveValidationFailed
		}
		if start.Before(day) {
			start = day
		}
		if !end.Before(start) && hasOperatingDay(c, start, end, removed[c.ServiceID]) {
			future[c.ServiceID] = true
		}
	}
	var rows []struct{ RouteID, ServiceID string }
	if err := tx.Raw(scope+`SELECT DISTINCT route_id,service_id FROM eligible_trips`, networkID, versionID).Scan(&rows).Error; err != nil {
		return err
	}
	routeHasService := make(map[string]bool)
	for _, row := range rows {
		routeHasService[row.RouteID] = routeHasService[row.RouteID] || future[row.ServiceID]
	}
	if len(routeHasService) == 0 {
		return ErrRollbackExpired
	}
	for _, ready := range routeHasService {
		if !ready {
			return ErrRollbackExpired
		}
	}
	return nil
}
