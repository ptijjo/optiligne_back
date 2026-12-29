package publications

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/gorm"
)

var (
	ErrInvalidActivation          = errors.New("invalid publication activation")
	ErrPublicationBuildNotFound   = errors.New("publication build not found")
	ErrActivationConflict         = errors.New("publication state changed")
	ErrActivationAlreadyPublished = errors.New("target was already published")
	ErrActivationRejected         = errors.New("publication activation rejected")
	ErrActivationIsolation        = errors.New("activation requires read committed isolation")
	ErrActivationIdentityConflict = errors.New("publication would introduce ambiguous operational identifiers")
	ErrActivationExpired          = errors.New("publication target contains routes without remaining operating days")
)

type ActivationInput struct {
	NetworkID                 string
	EffectiveVersionID        string
	ExpectedFingerprint       string
	ExpectedRevision          int64
	ExpectedPreviousVersionID *string
	RetireLegacyVersionID     *string
	ResumeLegacyVersionID     *string
	RequestedBy               string
	Reason                    string
}

func (in ActivationInput) valid() bool {
	// The same SHA-256 and identifier constraints as preparation.
	if !(BuildInput{
		NetworkID:           in.NetworkID,
		SourceVersionID:     in.EffectiveVersionID,
		ExpectedFingerprint: in.ExpectedFingerprint,
		RequestedBy:         in.RequestedBy,
	}).valid() || in.ExpectedRevision < 0 || in.ExpectedRevision == 1<<63-1 {
		return false
	}
	if (in.ExpectedRevision == 0) != (in.ExpectedPreviousVersionID == nil) {
		return false
	}
	if in.ExpectedPreviousVersionID != nil &&
		(!validIdentifier(*in.ExpectedPreviousVersionID, 32) || *in.ExpectedPreviousVersionID == in.EffectiveVersionID) {
		return false
	}
	if in.RetireLegacyVersionID != nil &&
		(!validIdentifier(*in.RetireLegacyVersionID, 32) || *in.RetireLegacyVersionID == in.EffectiveVersionID || in.ExpectedRevision != 0) {
		return false
	}
	if in.ResumeLegacyVersionID != nil &&
		(in.RetireLegacyVersionID != nil || in.ExpectedRevision != 2 ||
			!validIdentifier(*in.ResumeLegacyVersionID, 32) ||
			*in.ResumeLegacyVersionID == in.EffectiveVersionID ||
			(in.ExpectedPreviousVersionID != nil && *in.ResumeLegacyVersionID == *in.ExpectedPreviousVersionID)) {
		return false
	}
	reason := strings.TrimSpace(in.Reason)
	return reason != "" && utf8.ValidString(reason) &&
		!strings.ContainsRune(reason, 0) && utf8.RuneCountInString(reason) <= 500
}

func sameOptionalID(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// ActivatePublication publishes a new, never-published build only. A stale
// request is rejected, not silently retried. Rollback uses a separate workflow.
func (r *Repository) ActivatePublication(ctx context.Context, in ActivationInput, policy DistancePolicy) (*models.NetworkPublicationEvent, error) {
	return r.activatePublicationAt(ctx, in, policy, time.Now)
}

func (r *Repository) activatePublicationAt(ctx context.Context, in ActivationInput, policy DistancePolicy, now func() time.Time) (*models.NetworkPublicationEvent, error) {
	if !in.valid() {
		return nil, ErrInvalidActivation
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
		// All supported draft mutations take this same network lock.
		if err := lockNetwork(tx, in.NetworkID); err != nil {
			return err
		}
		var enabled bool
		if err := tx.Raw("SELECT enabled FROM networks WHERE id=?", in.NetworkID).Scan(&enabled).Error; err != nil {
			return err
		}
		if !enabled {
			return ErrActivationRejected
		}

		var latest models.NetworkPublicationEvent
		found := tx.Raw(`SELECT * FROM network_publication_events
			WHERE network_id=? ORDER BY revision DESC LIMIT 1`, in.NetworkID).Scan(&latest)
		if found.Error != nil {
			return found.Error
		}
		var previous *string
		if found.RowsAffected == 1 {
			previous = &latest.EffectiveVersionID
		}
		if latest.Revision != in.ExpectedRevision || !sameOptionalID(previous, in.ExpectedPreviousVersionID) {
			return ErrActivationConflict
		}

		if latest.Action == "legacy_restored" {
			if latest.RestoredLegacyVersionID == nil || !sameOptionalID(latest.RestoredLegacyVersionID, in.ResumeLegacyVersionID) {
				return ErrActivationConflict
			}
		} else if in.ResumeLegacyVersionID != nil {
			return ErrActivationConflict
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
			WHERE network_id=? AND effective_version_id=?)`, in.NetworkID, in.EffectiveVersionID).Scan(&published).Error; err != nil {
			return err
		}
		if published {
			return ErrActivationAlreadyPublished
		}

		// Recompute the manifest under the same lock as publication. Do not
		// accept a fingerprint from an old draft. The policy is supplied by the
		// trusted server layer, not by an HTTP request.
		report, err := NewRepository(tx).PreflightWithPolicy(ctx, in.NetworkID, build.SourceVersionID, policy)
		if err != nil {
			return err
		}
		if !report.ReadyForPreparation {
			return fmt.Errorf("%w: %v", ErrPreparationBlocked, report.Blockers)
		}
		if report.PreparationFingerprint != build.Fingerprint {
			return ErrPreparationStale
		}
		if report.PreparationManifest == nil {
			return ErrPreparationSnapshotMismatch
		}
		if err := verifyFrozenAssignments(tx, in.NetworkID, in.EffectiveVersionID); err != nil {
			return err
		}
		// The sealed assignments are exactly the current locked set, so the
		// existing operational validator applies to that frozen set as well.
		if err := validateEffectiveData(tx, in.EffectiveVersionID, report); err != nil {
			return err
		}

		// Serialize changes in active feeds across networks. This also follows
		// the migration's lock order (network, feed table, legacy row).
		if err := tx.Exec("LOCK TABLE feed_versions IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
			return err
		}
		if in.RetireLegacyVersionID != nil {
			if err := lockLegacyForCutover(tx, in.NetworkID, *in.RetireLegacyVersionID, policy, now); err != nil {
				return err
			}
		}
		// Check the remaining service on every new publication, not only
		// on rollback. Use the local date after waiting for the writer lock.
		day, err := publicationBusinessDay(tx, in.NetworkID, now, in.ResumeLegacyVersionID != nil)
		if err != nil {
			return err
		}
		if err := validateRemainingOperatingDays(tx, in.NetworkID, in.EffectiveVersionID, day); err != nil {
			if errors.Is(err, ErrRollbackExpired) {
				return ErrActivationExpired
			}
			return err
		}
		if err := rejectActivationIdentityCollisions(tx, in.NetworkID, in.EffectiveVersionID, in.RetireLegacyVersionID != nil || in.ResumeLegacyVersionID != nil); err != nil {
			return err
		}

		insert := tx.Raw(`INSERT INTO network_publication_events
			(id, network_id, revision, action, previous_version_id,
			effective_version_id, fingerprint, retired_legacy_version_id, resumed_legacy_version_id, requested_by, reason)
			VALUES (?,?,?,'activated',?,?,?,?,?,?,?)
			RETURNING id,network_id,revision,action,previous_version_id,effective_version_id,
			fingerprint,retired_legacy_version_id,restored_legacy_version_id,resumed_legacy_version_id,requested_by,reason,created_at`,
			id.New(), in.NetworkID, in.ExpectedRevision+1, previous,
			in.EffectiveVersionID, build.Fingerprint, in.RetireLegacyVersionID, in.ResumeLegacyVersionID,
			in.RequestedBy, strings.TrimSpace(in.Reason)).Scan(&event)
		if insert.Error != nil {
			var state interface{ SQLState() string }
			if errors.As(insert.Error, &state) && state.SQLState() == "55000" {
				return fmt.Errorf("%w: %w", ErrActivationRejected, insert.Error)
			}
			return insert.Error
		}
		if insert.RowsAffected != 1 || event.Revision != in.ExpectedRevision+1 ||
			event.EffectiveVersionID != in.EffectiveVersionID ||
			!sameOptionalID(event.ResumedLegacyVersionID, in.ResumeLegacyVersionID) {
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

func verifyFrozenAssignments(tx *gorm.DB, networkID, effectiveID string) error {
	var mismatch bool
	err := tx.Raw(`WITH live AS (
		SELECT route_id, operator_id, depot_id FROM network_route_assignments
		WHERE network_id=? AND revoked_at IS NULL
	), frozen AS (
		SELECT route_id, operator_id, depot_id FROM route_assignments WHERE feed_version_id=?
	)
	SELECT EXISTS (
		(SELECT * FROM live EXCEPT ALL SELECT * FROM frozen)
		UNION ALL
		(SELECT * FROM frozen EXCEPT ALL SELECT * FROM live)
	)`, networkID, effectiveID).Scan(&mismatch).Error
	if err != nil {
		return err
	}
	if mismatch {
		return ErrPreparationSnapshotMismatch
	}
	return nil
}

// An operator may have access to multiple depots. Reject duplicate public route
// or trip identifiers across its active network feeds even across depots.
func rejectActivationIdentityCollisions(tx *gorm.DB, networkID, effectiveID string, replacingLegacy bool) error {
	var collision bool
	err := tx.Raw(`WITH target AS (
		SELECT DISTINCT operator_id, route_id
		FROM route_assignments WHERE feed_version_id=?
	), other AS (
		SELECT DISTINCT a.operator_id, a.route_id, a.feed_version_id
		FROM route_assignments a JOIN feed_versions f ON f.id=a.feed_version_id
		WHERE f.active AND (
            (f.network_id<>? AND f.kind='effective' AND f.sealed_at IS NOT NULL)
            OR (NOT ? AND f.network_id IS NULL AND f.kind='legacy' AND NOT EXISTS (
                SELECT 1 FROM networks n
                WHERE (n.id=? OR EXISTS (
                    SELECT 1 FROM feed_versions p
                    WHERE p.network_id=n.id AND p.active AND p.kind='effective' AND p.sealed_at IS NOT NULL
                ))
                AND (left(a.route_id,length(n.code)+1)=n.code||':'
                     OR (n.code='rge' AND a.route_id ~ '^[0-9]+$'))
            ))
        )
	)
	SELECT EXISTS (
		SELECT 1 FROM target t JOIN other o
		  ON o.operator_id=t.operator_id AND o.route_id=t.route_id
		UNION ALL
		SELECT 1 FROM target t
		JOIN trips incoming ON incoming.feed_version_id=? AND incoming.route_id=t.route_id
		JOIN other o ON o.operator_id=t.operator_id
		JOIN trips existing ON existing.feed_version_id=o.feed_version_id
		  AND existing.route_id=o.route_id AND existing.trip_id=incoming.trip_id
	)`, effectiveID, networkID, replacingLegacy, networkID, effectiveID).Scan(&collision).Error
	if err != nil {
		return err
	}
	if collision {
		return ErrActivationIdentityConflict
	}
	return nil
}
