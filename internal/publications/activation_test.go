package publications

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"gorm.io/gorm"
)

// Service dates in the fixture are fixed; use a fixed server clock too.
func activationFixtureNow() time.Time {
	return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
}

func prepareActivationFixture(t *testing.T, ctx context.Context, db *gorm.DB) (BuildInput, ActivationInput) {
	t.Helper()
	buildInput := publicationRaceInput(t, ctx, db)
	build, err := NewRepository(db).BuildPublication(ctx, buildInput, DefaultDistancePolicy())
	if err != nil {
		t.Fatal(err)
	}
	legacy := "legacy"
	return buildInput, ActivationInput{
		NetworkID:             build.NetworkID,
		EffectiveVersionID:    build.EffectiveVersionID,
		ExpectedFingerprint:   build.Fingerprint,
		RetireLegacyVersionID: &legacy,
		RequestedBy:           "admin-1",
		Reason:                "  Reviewed publication  ",
	}
}

func TestActivatePublication(t *testing.T) {
	db := openPublicationConcurrencyFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	repo := NewRepository(db)
	policy := DefaultDistancePolicy()
	buildInput, input := prepareActivationFixture(t, ctx, db)

	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if err := db.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	assertUnchanged := func(t *testing.T) {
		t.Helper()
		publicationRaceCount(t, db, 0, "SELECT count(*) FROM network_publication_events")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND active AND legacy_retired_at IS NULL")
		publicationRaceCount(t, db, 0, "SELECT count(*) FROM feed_versions WHERE network_id IS NOT NULL AND active")
	}
	expect := func(t *testing.T, in ActivationInput, p DistancePolicy, want error) {
		t.Helper()
		out, err := repo.activatePublicationAt(ctx, in, p, activationFixtureNow)
		if out != nil || !errors.Is(err, want) {
			t.Fatalf("expected %v, got event=%+v err=%v", want, out, err)
		}
	}

	t.Run("invalid_input", func(t *testing.T) {
		for _, change := range []func(*ActivationInput){
			func(in *ActivationInput) { in.Reason = "   " },
			func(in *ActivationInput) { in.Reason = strings.Repeat("é", 501) },
			func(in *ActivationInput) { in.RequestedBy = "" },
			func(in *ActivationInput) { in.ExpectedRevision = -1 },
			func(in *ActivationInput) { in.ExpectedRevision = 1 },
			func(in *ActivationInput) { in.ExpectedFingerprint = "invalid" },
		} {
			bad := input
			change(&bad)
			expect(t, bad, policy, ErrInvalidActivation)
		}
		expect(t, input, DistancePolicy{}, ErrInvalidDistancePolicy)
		assertUnchanged(t)
	})
	t.Run("wrong_network_and_fingerprint", func(t *testing.T) {
		bad := input
		bad.NetworkID = "network-other"
		expect(t, bad, policy, ErrPublicationBuildNotFound)
		bad = input
		bad.ExpectedFingerprint = strings.Repeat("0", 64)
		expect(t, bad, policy, ErrPreparationStale)
		bad = input
		bad.EffectiveVersionID = "source-1"
		expect(t, bad, policy, ErrPublicationBuildNotFound)
		expect(t, input, DistancePolicy{WarningAboveM: 60, BlockingAboveM: 200}, ErrPreparationStale)
		assertUnchanged(t)
	})
	t.Run("disabled_network", func(t *testing.T) {
		exec(t, "UPDATE networks SET enabled=false WHERE id='network-rge'")
		defer exec(t, "UPDATE networks SET enabled=true WHERE id='network-rge'")
		expect(t, input, policy, ErrActivationRejected)
		assertUnchanged(t)
	})
	t.Run("explicit_legacy_and_full_coverage_required", func(t *testing.T) {
		bad := input
		bad.RetireLegacyVersionID = nil
		expect(t, bad, policy, ErrActivationRejected)
		exec(t, "UPDATE routes SET long_name='Different' WHERE feed_version_id='legacy'")
		defer exec(t, "UPDATE routes SET long_name='Assigned line' WHERE feed_version_id='legacy'")
		expect(t, input, policy, ErrActivationRejected)
		assertUnchanged(t)
	})
	t.Run("atomic_on_database_failure", func(t *testing.T) {
		exec(t, "ALTER TABLE feed_versions ADD CONSTRAINT test_activation_failure CHECK (NOT active OR network_id IS NULL)")
		defer exec(t, "ALTER TABLE feed_versions DROP CONSTRAINT test_activation_failure")
		out, err := repo.activatePublicationAt(ctx, input, policy, activationFixtureNow)
		var state interface{ SQLState() string }
		if out != nil || !errors.As(err, &state) || state.SQLState() != "23514" {
			t.Fatalf("expected injected constraint failure, got %v; %v", out, err)
		}
		assertUnchanged(t)
	})
	t.Run("successful_activation_and_build_retry", func(t *testing.T) {
		out, err := repo.activatePublicationAt(ctx, input, policy, activationFixtureNow)
		if err != nil {
			t.Fatal(err)
		}
		if out == nil || out.Action != "activated" || out.Revision != 1 ||
			out.Reason != "Reviewed publication" || out.RequestedBy != "admin-1" ||
			out.PreviousVersionID != nil || out.RetiredLegacyVersionID == nil ||
			*out.RetiredLegacyVersionID != "legacy" || out.CreatedAt.IsZero() {
			t.Fatalf("unexpected event: %+v", out)
		}
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM network_publication_events WHERE id=? AND effective_version_id=?", out.ID, input.EffectiveVersionID)
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active AND id=?", input.EffectiveVersionID)
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND NOT active AND legacy_retired_at IS NOT NULL")
		expect(t, input, policy, ErrActivationConflict)
		// Idempotent preparation remains a read of the already sealed build.
		build, err := repo.BuildPublication(ctx, buildInput, policy)
		if err != nil || build == nil || build.EffectiveVersionID != input.EffectiveVersionID {
			t.Fatalf("expected existing active build, got %v; %v", build, err)
		}
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM network_publication_builds")
	})
	t.Run("new_publication_requires_exact_current_revision", func(t *testing.T) {
		if _, err := assignments.NewRepository(db).Revoke(ctx, input.NetworkID, "assignment-2", "admin-1", "New draft", 1); err != nil {
			t.Fatal(err)
		}
		nextBuildInput := publicationRaceInput(t, ctx, db)
		nextBuild, err := repo.BuildPublication(ctx, nextBuildInput, policy)
		if err != nil {
			t.Fatal(err)
		}
		next := input
		next.EffectiveVersionID = nextBuild.EffectiveVersionID
		next.ExpectedFingerprint = nextBuild.Fingerprint
		next.RetireLegacyVersionID = nil
		expect(t, next, policy, ErrActivationConflict)
		next.ExpectedRevision = 1
		next.ExpectedPreviousVersionID = &input.EffectiveVersionID
		out, err := repo.activatePublicationAt(ctx, next, policy, activationFixtureNow)
		if err != nil || out == nil || out.Revision != 2 || out.PreviousVersionID == nil ||
			*out.PreviousVersionID != input.EffectiveVersionID {
			t.Fatalf("expected second activation, got %v; %v", out, err)
		}
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE network_id=? AND active AND id=?", input.NetworkID, next.EffectiveVersionID)
		publicationRaceCount(t, db, 2, "SELECT count(*) FROM route_assignments WHERE feed_version_id=?", input.EffectiveVersionID)
		// Returning to a historical target is an explicit rollback, not activation.
		old := input
		old.ExpectedRevision = 2
		old.ExpectedPreviousVersionID = &next.EffectiveVersionID
		old.RetireLegacyVersionID = nil
		expect(t, old, policy, ErrActivationAlreadyPublished)
		publicationRaceCount(t, db, 2, "SELECT count(*) FROM network_publication_events")
	})
	t.Run("reject_cross_network_trip_collision", func(t *testing.T) {
		// The same operator has another network and a different route ID, but
		// its candidate shares a public trip ID with the active RGE feed.
		exec(t, `INSERT INTO feed_versions (id,network_id,checksum,active)
			VALUES ('other-source','network-other','other-source-checksum',false)`)
		if err := copyOfficialData(db, "source-1", "other-source"); err != nil {
			t.Fatal(err)
		}
		exec(t, "UPDATE routes SET route_id='R9' WHERE feed_version_id='other-source' AND route_id='rge:1001'")
		exec(t, "UPDATE trips SET route_id='R9' WHERE feed_version_id='other-source' AND route_id='rge:1001'")
		exec(t, `INSERT INTO stop_fracs(id,feed_version_id,trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name)
			SELECT replace(gen_random_uuid()::text,'-',''),'other-source',trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name
			FROM stop_fracs WHERE feed_version_id='source-1'`)
		exec(t, `INSERT INTO network_feed_source_reviews(network_id,feed_version_id,status,reviewed_by,reason)
			VALUES ('network-other','other-source','approved','admin-1','Verified fixture')`)
		report, err := repo.Preflight(ctx, "network-other", "other-source")
		if err != nil || report == nil || !report.ReadyForPreparation {
			t.Fatalf("expected valid other source, got %+v; %v", report, err)
		}
		build, err := repo.BuildPublication(ctx, BuildInput{
			NetworkID: "network-other", SourceVersionID: "other-source",
			ExpectedFingerprint: report.PreparationFingerprint, RequestedBy: "admin-1",
		}, policy)
		if err != nil {
			t.Fatal(err)
		}
		expect(t, ActivationInput{
			NetworkID: "network-other", EffectiveVersionID: build.EffectiveVersionID,
			ExpectedFingerprint: build.Fingerprint, RequestedBy: "admin-1", Reason: "Reviewed",
		}, policy, ErrActivationIdentityConflict)
		publicationRaceCount(t, db, 0, "SELECT count(*) FROM network_publication_events WHERE network_id='network-other'")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active")
	})

}

func TestActivationConcurrency(t *testing.T) {
	t.Run("one_winner_same_reviewed_revision", func(t *testing.T) {
		db := openPublicationConcurrencyFixture(t, true)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, input := prepareActivationFixture(t, ctx, db)
		holder := db.WithContext(ctx).Begin()
		if holder.Error != nil {
			t.Fatal(holder.Error)
		}
		defer holder.Rollback()
		if err := lockNetwork(holder, input.NetworkID); err != nil {
			t.Fatal(err)
		}
		run := func(conn *gorm.DB) error {
			_, err := NewRepository(conn).activatePublicationAt(ctx, input, DefaultDistancePolicy(), activationFixtureNow)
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
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM network_publication_events")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active AND id=?", input.EffectiveVersionID)
	})

	t.Run("draft_change_committed_while_activation_waits", func(t *testing.T) {
		db := openPublicationConcurrencyFixture(t, true)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, input := prepareActivationFixture(t, ctx, db)
		holder := db.WithContext(ctx).Begin()
		if holder.Error != nil {
			t.Fatal(holder.Error)
		}
		defer holder.Rollback()
		if _, err := assignments.NewRepository(holder).Revoke(ctx, input.NetworkID, "assignment-2", "admin-1", "Concurrent draft change", 1); err != nil {
			t.Fatal(err)
		}
		worker := startPublicationBlockedWorker(t, ctx, db, func(conn *gorm.DB) error {
			_, err := NewRepository(conn).activatePublicationAt(ctx, input, DefaultDistancePolicy(), activationFixtureNow)
			return err
		})
		if err := holder.Commit().Error; err != nil {
			t.Fatal(err)
		}
		if err := waitPublicationWorker(t, ctx, worker); !errors.Is(err, ErrPreparationStale) {
			t.Fatalf("expected stale preparation, got %v", err)
		}
		publicationRaceCount(t, db, 0, "SELECT count(*) FROM network_publication_events")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND active")
	})
	t.Run("correction_committed_while_activation_waits", func(t *testing.T) {
		db := openPublicationConcurrencyFixture(t, true)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		buildInput, input := prepareActivationFixture(t, ctx, db)
		holder := db.WithContext(ctx).Begin()
		if holder.Error != nil {
			t.Fatal(holder.Error)
		}
		defer holder.Rollback()
		if _, err := overrides.NewRepository(holder).SaveStopPosition(
			ctx, input.NetworkID, buildInput.SourceVersionID, "S1",
			"admin-1", 1, overrides.Position{Lat: 49, Lon: 6.705},
		); err != nil {
			t.Fatal(err)
		}
		worker := startPublicationBlockedWorker(t, ctx, db, func(conn *gorm.DB) error {
			_, err := NewRepository(conn).activatePublicationAt(ctx, input, DefaultDistancePolicy(), activationFixtureNow)
			return err
		})
		if err := holder.Commit().Error; err != nil {
			t.Fatal(err)
		}
		if err := waitPublicationWorker(t, ctx, worker); !errors.Is(err, ErrPreparationStale) {
			t.Fatalf("expected stale preparation, got %v", err)
		}
		publicationRaceCount(t, db, 0, "SELECT count(*) FROM network_publication_events")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND active")
	})

}

// Compile-time check that the repository returns the audited event, not just
// the mutable active flag.
var _ func(*Repository, context.Context, ActivationInput, DistancePolicy) (*models.NetworkPublicationEvent, error) = (*Repository).ActivatePublication
