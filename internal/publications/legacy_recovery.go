package publications

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/gorm"
)

var (
	ErrInvalidLegacyRecovery = errors.New("invalid legacy recovery")
	ErrLegacyRecoveryUnsafe  = errors.New("legacy recovery snapshot is not operational")
)

type LegacyRecoveryInput struct {
	NetworkID           string
	EffectiveVersionID  string
	LegacyVersionID     string
	ExpectedFingerprint string
	ExpectedRevision    int64
	RequestedBy         string
	Reason              string
}

func (in LegacyRecoveryInput) valid() bool {
	legacy := in.LegacyVersionID
	return in.ExpectedRevision == 1 && (ActivationInput{
		NetworkID: in.NetworkID, EffectiveVersionID: in.EffectiveVersionID,
		ExpectedFingerprint: in.ExpectedFingerprint, RetireLegacyVersionID: &legacy,
		RequestedBy: in.RequestedBy, Reason: in.Reason,
	}).valid()
}

// RestoreLegacyPublication is the one emergency return immediately after the
// isolated initial RGE cutover. It never unseals or rewrites historical rows.
func (r *Repository) RestoreLegacyPublication(ctx context.Context, in LegacyRecoveryInput, policy DistancePolicy) (*models.NetworkPublicationEvent, error) {
	return r.restoreLegacyPublicationAt(ctx, in, policy, time.Now)
}

func (r *Repository) restoreLegacyPublicationAt(ctx context.Context, in LegacyRecoveryInput, policy DistancePolicy, now func() time.Time) (*models.NetworkPublicationEvent, error) {
	if !in.valid() {
		return nil, ErrInvalidLegacyRecovery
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
		var latest models.NetworkPublicationEvent
		found := tx.Raw(`SELECT * FROM network_publication_events
			WHERE network_id=? ORDER BY revision DESC LIMIT 1`, in.NetworkID).Scan(&latest)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 1 || latest.Revision != in.ExpectedRevision ||
			latest.Action != "activated" || latest.EffectiveVersionID != in.EffectiveVersionID ||
			latest.Fingerprint != in.ExpectedFingerprint ||
			!sameOptionalID(latest.RetiredLegacyVersionID, &in.LegacyVersionID) {
			return ErrActivationConflict
		}
		// Same lock order as activation and importer. Do not rely on a
		// previously computed preflight or on the failed release's health.
		if err := tx.Exec("LOCK TABLE feed_versions IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
			return err
		}
		var activeIDs []string
		if err := tx.Raw("SELECT id FROM feed_versions WHERE active ORDER BY id FOR UPDATE").Scan(&activeIDs).Error; err != nil {
			return err
		}
		if len(activeIDs) != 1 || activeIDs[0] != in.EffectiveVersionID {
			return ErrActivationRejected
		}
		var legacy string
		found = tx.Raw(`SELECT id FROM feed_versions
			WHERE id=? AND network_id IS NULL AND NOT active
			AND legacy_retired_at=? FOR UPDATE`, in.LegacyVersionID, latest.CreatedAt).Scan(&legacy)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 1 {
			return ErrActivationRejected
		}
		day, err := publicationBusinessDay(tx, in.NetworkID, now, true)
		if err != nil {
			return err
		}
		if err := validateLegacySnapshot(tx, in.NetworkID, legacy, policy, day); err != nil {
			return err
		}

		insert := tx.Raw(`INSERT INTO network_publication_events
			(id,network_id,revision,action,previous_version_id,effective_version_id,
			fingerprint,retired_legacy_version_id,restored_legacy_version_id,resumed_legacy_version_id,requested_by,reason)
			VALUES (?,?,?,'legacy_restored',?,?,?,NULL,?,NULL,?,?)
			RETURNING id,network_id,revision,action,previous_version_id,effective_version_id,
			fingerprint,retired_legacy_version_id,restored_legacy_version_id,resumed_legacy_version_id,requested_by,reason,created_at`,
			id.New(), in.NetworkID, in.ExpectedRevision+1, in.EffectiveVersionID,
			in.EffectiveVersionID, in.ExpectedFingerprint, legacy, in.RequestedBy,
			strings.TrimSpace(in.Reason)).Scan(&event)
		if insert.Error != nil {
			var state interface{ SQLState() string }
			if errors.As(insert.Error, &state) && state.SQLState() == "55000" {
				return fmt.Errorf("%w: %w", ErrActivationRejected, insert.Error)
			}
			return insert.Error
		}
		if insert.RowsAffected != 1 || event.Revision != in.ExpectedRevision+1 ||
			event.Action != "legacy_restored" || event.EffectiveVersionID != in.EffectiveVersionID ||
			!sameOptionalID(event.RestoredLegacyVersionID, &legacy) {
			return ErrPreparationSnapshotMismatch
		}
		activeIDs = nil
		if err := tx.Raw("SELECT id FROM feed_versions WHERE active ORDER BY id").Scan(&activeIDs).Error; err != nil {
			return err
		}
		if len(activeIDs) != 1 || activeIDs[0] != legacy {
			return ErrPreparationSnapshotMismatch
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	return &event, nil
}

// Called with the network and feed table locks already held. A row lock also
// excludes legacy editors and data writers until the cutover event commits.
func lockLegacyForCutover(tx *gorm.DB, networkID, legacyID string, policy DistancePolicy, now func() time.Time) error {
	var activeIDs []string
	if err := tx.Raw("SELECT id FROM feed_versions WHERE active ORDER BY id FOR UPDATE").Scan(&activeIDs).Error; err != nil {
		return err
	}
	if len(activeIDs) != 1 || activeIDs[0] != legacyID {
		return ErrActivationRejected
	}
	var legacy string
	found := tx.Raw(`SELECT id FROM feed_versions
		WHERE id=? AND network_id IS NULL AND active AND legacy_retired_at IS NULL FOR UPDATE`,
		legacyID).Scan(&legacy)
	if found.Error != nil {
		return found.Error
	}
	if found.RowsAffected != 1 {
		return ErrActivationRejected
	}
	day, err := publicationBusinessDay(tx, networkID, now, true)
	if err != nil {
		return err
	}
	return validateLegacySnapshot(tx, networkID, legacyID, policy, day)
}

func publicationBusinessDay(tx *gorm.DB, networkID string, now func() time.Time, requireRGE bool) (time.Time, error) {
	var network struct {
		Code     string
		Enabled  bool
		Timezone string
	}
	if err := tx.Raw("SELECT code,enabled,timezone FROM networks WHERE id=?", networkID).Scan(&network).Error; err != nil {
		return time.Time{}, err
	}
	if (requireRGE && network.Code != "rge") || !network.Enabled || strings.TrimSpace(network.Timezone) == "" {
		return time.Time{}, ErrActivationRejected
	}
	location, err := time.LoadLocation(network.Timezone)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid network timezone: %w", err)
	}
	local := now().In(location)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC), nil
}

const legacyAssignmentScopeSQL = `,
active_assignments AS (
	SELECT a.route_id FROM route_assignments a
	JOIN target p ON p.version_id=a.feed_version_id
	JOIN feed_versions f ON f.id=p.version_id AND f.network_id IS NULL
	JOIN networks n ON n.id=p.network_id AND n.code='rge'
)
`

const legacyOperationalSQL = publicationTargetSQL + legacyAssignmentScopeSQL + operationalChecksSQL
const legacyScheduleScopeSQL = publicationTargetSQL + legacyAssignmentScopeSQL + scheduleEligibleSQL
const legacyDistanceSQL = legacyScheduleScopeSQL + stopPairsSQL + frozenPositionsSQL + distanceMeasurementsSQL

// Validate the actual legacy data, never draft assignments or corrected
// effective positions. A legacy feed is not an approved official source.
func validateLegacySnapshot(tx *gorm.DB, networkID, legacyID string, policy DistancePolicy, day time.Time) error {
	var invalidAssignment bool
	if err := tx.Raw(`SELECT EXISTS (
		SELECT 1 FROM route_assignments a WHERE a.feed_version_id=?
		AND NOT EXISTS (SELECT 1 FROM operators o JOIN depots d ON d.operator_id=o.id
			WHERE o.id=a.operator_id AND d.id=a.depot_id)
	)`, legacyID).Scan(&invalidAssignment).Error; err != nil {
		return err
	}
	if invalidAssignment {
		return fmt.Errorf("%w: invalid legacy operator or depot", ErrLegacyRecoveryUnsafe)
	}

	report := &PreflightReport{DistancePolicy: policy}
	if err := tx.Raw(legacyOperationalSQL, networkID, legacyID).Scan(&report.Stats).Error; err != nil {
		return err
	}
	report.evaluateOperationalDataChecks()
	if !report.OperationalChecksPassed {
		return fmt.Errorf("%w: %v", ErrLegacyRecoveryUnsafe, report.Blockers)
	}
	schedule, err := inspectScheduleWithScope(tx, networkID, legacyID, legacyScheduleScopeSQL)
	if err != nil {
		return err
	}
	report.Schedule = *schedule
	report.evaluateScheduleChecks()
	if !report.ScheduleChecksPassed {
		return fmt.Errorf("%w: %v", ErrLegacyRecoveryUnsafe, report.Blockers)
	}
	distances, err := inspectDistancesWithSQL(tx, networkID, legacyID, policy, legacyDistanceSQL)
	if err != nil {
		return err
	}
	report.Distance = *distances
	report.DistanceEvaluated = true
	report.evaluateDistanceChecks()
	if !report.DistanceChecksPassed {
		return fmt.Errorf("%w: %v", ErrLegacyRecoveryUnsafe, report.Blockers)
	}
	if err := validateRemainingOperatingDaysWithScope(tx, networkID, legacyID, day, legacyScheduleScopeSQL); err != nil {
		if errors.Is(err, ErrRollbackExpired) || errors.Is(err, ErrEffectiveValidationFailed) {
			return fmt.Errorf("%w: %w", ErrLegacyRecoveryUnsafe, err)
		}
		return err
	}
	return nil
}
