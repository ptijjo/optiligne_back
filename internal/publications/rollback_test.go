package publications

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"gorm.io/gorm"
)

func TestRollbackPublication(t *testing.T) {
	db := openPublicationConcurrencyFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	repo := NewRepository(db)
	policy := DefaultDistancePolicy()
	now := func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) }

	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if err := db.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	// A correction roughly 55 m from the official shape is allowed under
	// the default policy, but not under a later stricter rollback policy.
	_, err := overrides.NewRepository(db).SaveStopPosition(ctx, "network-rge", "source-1", "S1",
		"admin-1", 1, overrides.Position{Lat: 49.0005, Lon: 6.704})
	if err != nil {
		t.Fatal(err)
	}
	_, first := prepareActivationFixture(t, ctx, db)
	if _, err := repo.activatePublicationAt(ctx, first, policy, now); err != nil {
		t.Fatal(err)
	}

	if _, err := assignments.NewRepository(db).Revoke(ctx, first.NetworkID, "assignment-2", "admin-1", "New draft", 1); err != nil {
		t.Fatal(err)
	}
	secondInput := publicationRaceInput(t, ctx, db)
	second, err := repo.BuildPublication(ctx, secondInput, policy)
	if err != nil {
		t.Fatal(err)
	}
	next := first
	next.EffectiveVersionID = second.EffectiveVersionID
	next.ExpectedFingerprint = second.Fingerprint
	next.ExpectedRevision = 1
	next.ExpectedPreviousVersionID = &first.EffectiveVersionID
	next.RetireLegacyVersionID = nil
	if _, err := repo.activatePublicationAt(ctx, next, policy, now); err != nil {
		t.Fatal(err)
	}

	// New drafts continue changing. A third build has never been published.
	_, err = overrides.NewRepository(db).SaveStopPosition(ctx, first.NetworkID, "source-1", "S1",
		"admin-1", 2, overrides.Position{Lat: 49, Lon: 6.705})
	if err != nil {
		t.Fatal(err)
	}
	third, err := repo.BuildPublication(ctx, publicationRaceInput(t, ctx, db), policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := assignments.NewRepository(db).Revoke(ctx, first.NetworkID, "assignment-1", "admin-1", "Pending removal", 1); err != nil {
		t.Fatal(err)
	}

	input := RollbackInput{
		NetworkID:                first.NetworkID,
		EffectiveVersionID:       first.EffectiveVersionID,
		ExpectedFingerprint:      first.ExpectedFingerprint,
		ExpectedRevision:         2,
		ExpectedCurrentVersionID: second.EffectiveVersionID,
		RequestedBy:              "admin-2",
		Reason:                   "  Restore reviewed service  ",
	}
	assertState := func(t *testing.T, target string, revision int64) {
		t.Helper()
		publicationRaceCount(t, db, revision, "SELECT count(*) FROM network_publication_events")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active AND id=?", target)
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active")
		publicationRaceCount(t, db, 0, "SELECT count(*) FROM network_route_assignments WHERE network_id=? AND revoked_at IS NULL", first.NetworkID)
		publicationRaceCount(t, db, 3, "SELECT count(*) FROM manual_overrides WHERE network_id=?", first.NetworkID)
		publicationRaceCount(t, db, 3, "SELECT count(*) FROM network_publication_builds")
	}
	expect := func(t *testing.T, in RollbackInput, p DistancePolicy, clock func() time.Time, want error) {
		t.Helper()
		out, err := repo.rollbackPublicationAt(ctx, in, p, clock)
		if out != nil || !errors.Is(err, want) {
			t.Fatalf("expected %v, got %v; %v", want, out, err)
		}
	}

	t.Run("invalid_and_stale_request", func(t *testing.T) {
		bad := input
		bad.Reason = " "
		expect(t, bad, policy, now, ErrInvalidRollback)
		bad = input
		bad.ExpectedRevision = 1
		expect(t, bad, policy, now, ErrActivationConflict)
		bad = input
		bad.ExpectedCurrentVersionID = third.EffectiveVersionID
		expect(t, bad, policy, now, ErrActivationConflict)
		bad = input
		bad.EffectiveVersionID = second.EffectiveVersionID
		expect(t, bad, policy, now, ErrInvalidRollback)
		bad = input
		bad.ExpectedFingerprint = third.Fingerprint
		expect(t, bad, policy, now, ErrPreparationStale)
		expect(t, input, DistancePolicy{}, now, ErrInvalidDistancePolicy)
		assertState(t, second.EffectiveVersionID, 2)
	})
	t.Run("never_published_build_is_not_a_rollback_target", func(t *testing.T) {
		bad := input
		bad.EffectiveVersionID = third.EffectiveVersionID
		bad.ExpectedFingerprint = third.Fingerprint
		expect(t, bad, policy, now, ErrRollbackNotPreviouslyPublished)
		assertState(t, second.EffectiveVersionID, 2)
	})
	t.Run("expired_route_and_stricter_policy", func(t *testing.T) {
		expired := func() time.Time { return time.Date(2028, 1, 1, 12, 0, 0, 0, time.UTC) }
		expect(t, input, policy, expired, ErrRollbackExpired)
		expect(t, input, DistancePolicy{WarningAboveM: 10, BlockingAboveM: 20}, now, ErrEffectiveValidationFailed)
		assertState(t, second.EffectiveVersionID, 2)
	})
	t.Run("database_failure_rolls_back_everything", func(t *testing.T) {
		// Reject reactivation of the first version without modifying its
		// sealed rows. The rollback event and current active flag must survive intact.
		exec(t, "ALTER TABLE feed_versions ADD CONSTRAINT test_rollback_failure CHECK (NOT active OR checksum <> 'effective:"+first.ExpectedFingerprint+"')")
		defer exec(t, "ALTER TABLE feed_versions DROP CONSTRAINT test_rollback_failure")
		out, err := repo.rollbackPublicationAt(ctx, input, policy, now)
		var state interface{ SQLState() string }
		if out != nil || !errors.As(err, &state) || state.SQLState() != "23514" {
			t.Fatalf("expected injected constraint failure, got %v; %v", out, err)
		}
		assertState(t, second.EffectiveVersionID, 2)
	})
	t.Run("restores_frozen_assignments_and_positions_without_touching_draft", func(t *testing.T) {
		out, err := repo.rollbackPublicationAt(ctx, input, policy, now)
		if err != nil || out == nil || out.Action != "rolled_back" || out.Revision != 3 ||
			out.PreviousVersionID == nil || *out.PreviousVersionID != second.EffectiveVersionID ||
			out.RetiredLegacyVersionID != nil || out.Reason != "Restore reviewed service" || out.RequestedBy != "admin-2" {
			t.Fatalf("unexpected rollback: %v; %v", out, err)
		}
		assertState(t, first.EffectiveVersionID, 3)
		publicationRaceCount(t, db, 2, "SELECT count(*) FROM route_assignments WHERE feed_version_id=?", first.EffectiveVersionID)
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM route_assignments WHERE feed_version_id=?", second.EffectiveVersionID)
		var point struct{ Lat, Lon float64 }
		if err := db.Raw("SELECT lat,lon FROM stops WHERE feed_version_id=? AND stop_id='S1'", first.EffectiveVersionID).Scan(&point).Error; err != nil {
			t.Fatal(err)
		}
		lat, lon := point.Lat, point.Lon
		if math.Abs(lat-49.0005) > 1e-8 || math.Abs(lon-6.704) > 1e-8 {
			t.Fatalf("frozen position changed: %f,%f", lat, lon)
		}
		publicationRaceCount(t, db, 1, `SELECT count(*) FROM manual_overrides WHERE network_id=? AND revision=3
			AND (desired_value->>'lon')::double precision=6.705`, first.NetworkID)
		expect(t, input, policy, now, ErrActivationConflict)
	})
	t.Run("concurrent_rollbacks_have_one_winner", func(t *testing.T) {
		back := input
		back.EffectiveVersionID = second.EffectiveVersionID
		back.ExpectedFingerprint = second.Fingerprint
		back.ExpectedCurrentVersionID = first.EffectiveVersionID
		back.ExpectedRevision = 3
		holder := db.WithContext(ctx).Begin()
		if holder.Error != nil {
			t.Fatal(holder.Error)
		}
		defer holder.Rollback()
		if err := lockNetwork(holder, input.NetworkID); err != nil {
			t.Fatal(err)
		}
		run := func(conn *gorm.DB) error {
			_, err := NewRepository(conn).rollbackPublicationAt(ctx, back, policy, now)
			return err
		}
		a := startPublicationBlockedWorker(t, ctx, db, run)
		b := startPublicationBlockedWorker(t, ctx, db, run)
		if a.pid == b.pid {
			t.Fatal("expected independent connections")
		}
		if err := holder.Commit().Error; err != nil {
			t.Fatal(err)
		}
		winners, stale := 0, 0
		for _, worker := range []publicationBlockedWorker{a, b} {
			err := waitPublicationWorker(t, ctx, worker)
			switch {
			case err == nil:
				winners++
			case errors.Is(err, ErrActivationConflict):
				stale++
			default:
				t.Fatal(err)
			}
		}
		if winners != 1 || stale != 1 {
			t.Fatalf("winners=%d stale=%d", winners, stale)
		}
		assertState(t, second.EffectiveVersionID, 4)
	})
}

var _ func(*Repository, context.Context, RollbackInput, DistancePolicy) (*models.NetworkPublicationEvent, error) = (*Repository).RollbackPublication
