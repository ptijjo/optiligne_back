package publications

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/gorm"
)

func TestLegacyRecoveryPublication(t *testing.T) {
	db := openPublicationConcurrencyFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	repo := NewRepository(db)
	policy := DefaultDistancePolicy()
	now := func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) }
	expired := func() time.Time { return time.Date(2100, 1, 1, 12, 0, 0, 0, time.UTC) }
	_, first := prepareActivationFixture(t, ctx, db)
	input := LegacyRecoveryInput{
		NetworkID: first.NetworkID, EffectiveVersionID: first.EffectiveVersionID,
		LegacyVersionID: "legacy", ExpectedFingerprint: first.ExpectedFingerprint,
		ExpectedRevision: 1, RequestedBy: "admin-2", Reason: "  Emergency recovery  ",
	}
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if err := db.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	assertState := func(t *testing.T, revision int64, activeID string) {
		t.Helper()
		publicationRaceCount(t, db, revision, "SELECT count(*) FROM network_publication_events")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active AND id=?", activeID)
	}
	expectRestore := func(t *testing.T, in LegacyRecoveryInput, p DistancePolicy, clock func() time.Time, want error) {
		t.Helper()
		out, err := repo.restoreLegacyPublicationAt(ctx, in, p, clock)
		if out != nil || !errors.Is(err, want) {
			t.Fatalf("expected %v, got event=%+v err=%v", want, out, err)
		}
	}
	expectActivation := func(t *testing.T, in ActivationInput, clock func() time.Time, want error) {
		t.Helper()
		out, err := repo.activatePublicationAt(ctx, in, policy, clock)
		if out != nil || !errors.Is(err, want) {
			t.Fatalf("expected %v, got event=%+v err=%v", want, out, err)
		}
	}

	t.Run("cutover_requires_usable_legacy_snapshot", func(t *testing.T) {
		expectRestore(t, input, policy, now, ErrActivationConflict)
		exec(t, "UPDATE shapes SET geom=NULL WHERE feed_version_id='legacy' AND shape_id='SH1'")
		expectActivation(t, first, now, ErrLegacyRecoveryUnsafe)
		assertState(t, 0, "legacy")
		exec(t, "UPDATE shapes SET geom=ST_GeomFromText('LINESTRING(6.7 49,6.71 49)',4326) WHERE feed_version_id='legacy' AND shape_id='SH1'")
		exec(t, "UPDATE stops SET lat=49.01 WHERE feed_version_id='legacy' AND stop_id='S1'")
		expectActivation(t, first, now, ErrLegacyRecoveryUnsafe)
		assertState(t, 0, "legacy")
		exec(t, "UPDATE stops SET lat=49 WHERE feed_version_id='legacy' AND stop_id='S1'")
		exec(t, "UPDATE stop_fracs SET arrival_sec=0 WHERE feed_version_id='legacy' AND trip_id='T1' AND stop_sequence=1")
		expectActivation(t, first, now, ErrLegacyRecoveryUnsafe)
		assertState(t, 0, "legacy")
		exec(t, "UPDATE stop_fracs SET arrival_sec=90000 WHERE feed_version_id='legacy' AND trip_id='T1' AND stop_sequence=1")
		expectActivation(t, first, expired, ErrLegacyRecoveryUnsafe)
		// The legacy still has service in 2028, but the new build does not.
		expectActivation(t, first, func() time.Time {
			return time.Date(2028, 1, 1, 12, 0, 0, 0, time.UTC)
		}, ErrActivationExpired)
		assertState(t, 0, "legacy")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND legacy_retired_at IS NULL")
	})

	firstEvent, err := repo.activatePublicationAt(ctx, first, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	assertState(t, 1, first.EffectiveVersionID)
	t.Run("invalid_stale_and_expired_recovery", func(t *testing.T) {
		for _, change := range []func(*LegacyRecoveryInput){
			func(in *LegacyRecoveryInput) { in.ExpectedRevision = 2 },
			func(in *LegacyRecoveryInput) { in.ExpectedFingerprint = "invalid" },
			func(in *LegacyRecoveryInput) { in.LegacyVersionID = in.EffectiveVersionID },
			func(in *LegacyRecoveryInput) { in.RequestedBy = "" },
			func(in *LegacyRecoveryInput) { in.Reason = "   " },
			func(in *LegacyRecoveryInput) { in.Reason = strings.Repeat("é", 501) },
		} {
			bad := input
			change(&bad)
			expectRestore(t, bad, policy, now, ErrInvalidLegacyRecovery)
		}
		bad := input
		bad.NetworkID = "network-other"
		expectRestore(t, bad, policy, now, ErrActivationConflict)
		bad = input
		bad.LegacyVersionID = "wrong-legacy"
		expectRestore(t, bad, policy, now, ErrActivationConflict)
		bad = input
		bad.ExpectedFingerprint = strings.Repeat("0", 64)
		expectRestore(t, bad, policy, now, ErrActivationConflict)
		expectRestore(t, input, DistancePolicy{}, now, ErrInvalidDistancePolicy)
		expectRestore(t, input, policy, expired, ErrLegacyRecoveryUnsafe)
		assertState(t, 1, first.EffectiveVersionID)
	})
	t.Run("database_failure_rolls_back_recovery", func(t *testing.T) {
		exec(t, "ALTER TABLE feed_versions ADD CONSTRAINT test_recovery_failure CHECK (NOT active OR id<>'legacy')")
		defer exec(t, "ALTER TABLE feed_versions DROP CONSTRAINT test_recovery_failure")
		out, err := repo.restoreLegacyPublicationAt(ctx, input, policy, now)
		var state interface{ SQLState() string }
		if out != nil || !errors.As(err, &state) || state.SQLState() != "23514" {
			t.Fatalf("expected constraint failure, got %v; %v", out, err)
		}
		assertState(t, 1, first.EffectiveVersionID)
	})

	// Change the draft without changing the historical, frozen assignments.
	if _, err := assignments.NewRepository(db).Revoke(ctx, first.NetworkID, "assignment-2", "admin-1", "Pending draft", 1); err != nil {
		t.Fatal(err)
	}
	nextBuild, err := repo.BuildPublication(ctx, publicationRaceInput(t, ctx, db), policy)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("restore_frozen_legacy_with_audit", func(t *testing.T) {
		out, err := repo.restoreLegacyPublicationAt(ctx, input, policy, now)
		if err != nil || out == nil || out.Action != "legacy_restored" || out.Revision != 2 ||
			out.EffectiveVersionID != first.EffectiveVersionID ||
			!sameOptionalID(out.PreviousVersionID, &first.EffectiveVersionID) ||
			!sameOptionalID(out.RestoredLegacyVersionID, &input.LegacyVersionID) ||
			out.RetiredLegacyVersionID != nil || out.ResumedLegacyVersionID != nil ||
			out.RequestedBy != "admin-2" || out.Reason != "Emergency recovery" {
			t.Fatalf("unexpected recovery event: %+v; %v", out, err)
		}
		assertState(t, 2, "legacy")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND legacy_retired_at=?", firstEvent.CreatedAt)
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM route_assignments WHERE feed_version_id='legacy' AND route_id='1001'")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM stops WHERE feed_version_id='legacy' AND stop_id='S1' AND lon=6.702")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM stops WHERE feed_version_id=? AND stop_id='S1' AND lon=6.704", first.EffectiveVersionID)
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM network_route_assignments WHERE id='assignment-2' AND revision=2 AND revoked_at IS NOT NULL")
		expectRestore(t, input, policy, now, ErrActivationConflict)
	})

	t.Run("explicit_resume_with_new_build", func(t *testing.T) {
		next := first
		next.EffectiveVersionID = nextBuild.EffectiveVersionID
		next.ExpectedFingerprint = nextBuild.Fingerprint
		next.ExpectedRevision = 2
		next.ExpectedPreviousVersionID = &first.EffectiveVersionID
		next.RetireLegacyVersionID = nil
		expectActivation(t, next, now, ErrActivationConflict)
		wrong := "wrong-legacy"
		next.ResumeLegacyVersionID = &wrong
		expectActivation(t, next, now, ErrActivationConflict)
		next.ResumeLegacyVersionID = &input.LegacyVersionID
		bad := next
		bad.RetireLegacyVersionID = &input.LegacyVersionID
		expectActivation(t, bad, now, ErrInvalidActivation)
		expectActivation(t, next, expired, ErrActivationExpired)
		back, err := repo.rollbackPublicationAt(ctx, RollbackInput{
			NetworkID: first.NetworkID, EffectiveVersionID: nextBuild.EffectiveVersionID,
			ExpectedFingerprint: nextBuild.Fingerprint, ExpectedRevision: 2,
			ExpectedCurrentVersionID: first.EffectiveVersionID, RequestedBy: "admin-2", Reason: "Not a resume",
		}, policy, now)
		if back != nil || !errors.Is(err, ErrActivationRejected) {
			t.Fatalf("normal rollback must not exit recovery: %v; %v", back, err)
		}
		assertState(t, 2, "legacy")
		out, err := repo.activatePublicationAt(ctx, next, policy, now)
		if err != nil || out == nil || out.Action != "activated" || out.Revision != 3 ||
			out.EffectiveVersionID != nextBuild.EffectiveVersionID ||
			!sameOptionalID(out.ResumedLegacyVersionID, &input.LegacyVersionID) ||
			out.RetiredLegacyVersionID != nil || out.RestoredLegacyVersionID != nil {
			t.Fatalf("unexpected resume: %+v; %v", out, err)
		}
		assertState(t, 3, nextBuild.EffectiveVersionID)
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND NOT active AND legacy_retired_at=?", firstEvent.CreatedAt)
		publicationRaceCount(t, db, 2, "SELECT count(*) FROM network_publication_builds")
		expectRestore(t, input, policy, now, ErrActivationConflict)
		expectActivation(t, next, now, ErrActivationConflict)
	})
}

func TestLegacyRecoveryConcurrency(t *testing.T) {
	db := openPublicationConcurrencyFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, first := prepareActivationFixture(t, ctx, db)
	repo := NewRepository(db)
	policy := DefaultDistancePolicy()
	now := func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) }
	// A legacy writer already holding the parent row must finish before the
	// cutover validates that snapshot. The newly committed damage blocks it.
	editor := db.WithContext(ctx).Begin()
	if editor.Error != nil {
		t.Fatal(editor.Error)
	}
	defer editor.Rollback()
	var lockedLegacy string
	locked := editor.Raw("SELECT id FROM feed_versions WHERE id='legacy' FOR UPDATE").Scan(&lockedLegacy)
	if locked.Error != nil || locked.RowsAffected != 1 || lockedLegacy != "legacy" {
		t.Fatalf("legacy lock failed: %v", locked.Error)
	}
	if err := editor.Exec("UPDATE shapes SET geom=NULL WHERE feed_version_id='legacy' AND shape_id='SH1'").Error; err != nil {
		t.Fatal(err)
	}
	blocked := startPublicationBlockedWorker(t, ctx, db, func(conn *gorm.DB) error {
		_, err := NewRepository(conn).activatePublicationAt(ctx, first, policy, now)
		return err
	})
	if err := editor.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if err := waitPublicationWorker(t, ctx, blocked); !errors.Is(err, ErrLegacyRecoveryUnsafe) {
		t.Fatalf("expected committed legacy damage to block cutover, got %v", err)
	}
	publicationRaceCount(t, db, 0, "SELECT count(*) FROM network_publication_events")
	publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND active")
	if err := db.Exec("UPDATE shapes SET geom=ST_GeomFromText('LINESTRING(6.7 49,6.71 49)',4326) WHERE feed_version_id='legacy' AND shape_id='SH1'").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.activatePublicationAt(ctx, first, policy, now); err != nil {
		t.Fatal(err)
	}
	input := LegacyRecoveryInput{
		NetworkID: first.NetworkID, EffectiveVersionID: first.EffectiveVersionID,
		LegacyVersionID: "legacy", ExpectedFingerprint: first.ExpectedFingerprint,
		ExpectedRevision: 1, RequestedBy: "admin-2", Reason: "Concurrent recovery",
	}
	holder := db.WithContext(ctx).Begin()
	if holder.Error != nil {
		t.Fatal(holder.Error)
	}
	defer holder.Rollback()
	if err := lockNetwork(holder, first.NetworkID); err != nil {
		t.Fatal(err)
	}
	run := func(conn *gorm.DB) error {
		_, err := NewRepository(conn).restoreLegacyPublicationAt(ctx, input, policy, now)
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
	winners, conflicts := 0, 0
	for _, worker := range []publicationBlockedWorker{a, b} {
		err := waitPublicationWorker(t, ctx, worker)
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrActivationConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("winners=%d conflicts=%d", winners, conflicts)
	}
	publicationRaceCount(t, db, 2, "SELECT count(*) FROM network_publication_events")
	publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active AND id='legacy'")
	publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active")
}

var _ func(*Repository, context.Context, LegacyRecoveryInput, DistancePolicy) (*models.NetworkPublicationEvent, error) = (*Repository).RestoreLegacyPublication
