package publications

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/models"
)

func TestProgressiveActivationKeepsLegacy(t *testing.T) {
	db := openPublicationConcurrencyFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, input := prepareActivationFixture(t, ctx, db)
	input.RetireLegacyVersionID = nil
	// An unrelated residual legacy route with the same trip identifier must
	// block activation, even when route identifiers differ.
	if err := db.Exec("INSERT INTO route_assignments (id,feed_version_id,operator_id,depot_id,route_id) VALUES ('residual','legacy','operator-1','depot-1','R2')").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("UPDATE trips SET route_id='R2' WHERE feed_version_id='legacy' AND trip_id='T1'").Error; err != nil {
		t.Fatal(err)
	}
	if out, err := NewRepository(db).activatePublicationAt(ctx, input, DefaultDistancePolicy(), activationFixtureNow); out != nil || !errors.Is(err, ErrActivationIdentityConflict) {
		t.Fatalf("expected residual legacy identity conflict: %+v; %v", out, err)
	}
	publicationRaceCount(t, db, 0, "SELECT count(*) FROM network_publication_events")
	if err := db.Exec("UPDATE trips SET route_id='1001' WHERE feed_version_id='legacy' AND trip_id='T1'").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("DELETE FROM route_assignments WHERE id='residual'").Error; err != nil {
		t.Fatal(err)
	}
	event, err := NewRepository(db).activatePublicationAt(ctx, input, DefaultDistancePolicy(), activationFixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	if event == nil || event.RetiredLegacyVersionID != nil {
		t.Fatalf("unexpected event: %+v", event)
	}
	publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND active AND legacy_retired_at IS NULL")
	publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id=? AND active", input.EffectiveVersionID)
	publicationRaceCount(t, db, 1, "SELECT count(*) FROM network_publication_events")
	repo := NewRepository(db)
	legacy := "legacy"
	checkState := func(revision int64, effective string) {
		t.Helper()
		state, err := repo.GetPublicationState(ctx, input.NetworkID)
		if err != nil || state == nil || state.Status != "active" || state.Revision != revision ||
			!sameOptionalID(state.GlobalActiveLegacyVersionID, &legacy) || state.GlobalActiveLegacyRetired ||
			!sameOptionalID(state.ActiveEffectiveVersionID, &effective) {
			t.Fatalf("unexpected coexistence state: %+v; %v", state, err)
		}
	}
	checkState(1, input.EffectiveVersionID)
	if err := models.MigrateLegacyPublicationRecovery(db); err != nil {
		t.Fatal(err)
	}
	checkState(1, input.EffectiveVersionID)
	if _, err := assignments.NewRepository(db).Revoke(ctx, input.NetworkID, "assignment-2", "admin-1", "New draft", 1); err != nil {
		t.Fatal(err)
	}
	nextBuild, err := repo.BuildPublication(ctx, publicationRaceInput(t, ctx, db), DefaultDistancePolicy())
	if err != nil {
		t.Fatal(err)
	}
	next := input
	next.EffectiveVersionID = nextBuild.EffectiveVersionID
	next.ExpectedFingerprint = nextBuild.Fingerprint
	next.ExpectedRevision = 1
	next.ExpectedPreviousVersionID = &input.EffectiveVersionID
	if _, err := repo.activatePublicationAt(ctx, next, DefaultDistancePolicy(), activationFixtureNow); err != nil {
		t.Fatal(err)
	}
	checkState(2, next.EffectiveVersionID)
	if _, err := repo.rollbackPublicationAt(ctx, RollbackInput{
		NetworkID: input.NetworkID, EffectiveVersionID: input.EffectiveVersionID,
		ExpectedFingerprint: input.ExpectedFingerprint, ExpectedRevision: 2,
		ExpectedCurrentVersionID: next.EffectiveVersionID, RequestedBy: "admin-1",
		Reason: "Progressive rollback",
	}, DefaultDistancePolicy(), activationFixtureNow); err != nil {
		t.Fatal(err)
	}
	checkState(3, input.EffectiveVersionID)
	publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND active AND legacy_retired_at IS NULL")
	publicationRaceCount(t, db, 3, "SELECT count(*) FROM network_publication_events")
}
