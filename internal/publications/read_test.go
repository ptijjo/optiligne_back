package publications

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/models"
)

func TestPublicationRead(t *testing.T) {
	db := openPublicationConcurrencyFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	repo := NewRepository(db)
	policy := DefaultDistancePolicy()
	now := func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) }
	const network = "network-rge"
	legacy := "legacy"

	state := func(t *testing.T, want string, revision int64, active, globalLegacy *string, retired bool) *PublicationState {
		t.Helper()
		out, err := repo.GetPublicationState(ctx, network)
		if err != nil || out == nil || out.NetworkID != network || !out.Enabled ||
			out.Timezone != "Europe/Paris" || out.Status != want || out.Revision != revision ||
			!sameOptionalID(out.ActiveEffectiveVersionID, active) ||
			!sameOptionalID(out.GlobalActiveLegacyVersionID, globalLegacy) ||
			out.GlobalActiveLegacyRetired != retired {
			t.Fatalf("unexpected publication state: %+v; %v", out, err)
		}
		if (out.LatestEvent == nil) != (revision == 0) ||
			(out.LatestEvent != nil && out.LatestEvent.Revision != revision) {
			t.Fatalf("unexpected history head: %+v", out.LatestEvent)
		}
		return out
	}
	t.Run("unpublished_and_empty_history", func(t *testing.T) {
		state(t, "unpublished", 0, nil, &legacy, false)
		history, err := repo.ListPublicationHistory(ctx, network, 0)
		if err != nil || history == nil || history.Items == nil || len(history.Items) != 0 || history.HasMore {
			t.Fatalf("expected non-null empty history: %+v; %v", history, err)
		}
		builds, err := repo.ListPublicationBuilds(ctx, network, 0)
		if err != nil || builds == nil || builds.Items == nil || len(builds.Items) != 0 || builds.HasMore {
			t.Fatalf("expected non-null empty builds: %+v; %v", builds, err)
		}
	})
	t.Run("source_reviews_and_pagination", func(t *testing.T) {
		if err := db.Exec(`INSERT INTO feed_versions(id,network_id,checksum,active)
			VALUES ('other-source','network-other','other-source-checksum',false)`).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`INSERT INTO feed_versions(id,network_id,checksum,active)
			SELECT 'extra-'||n,'network-rge','extra-checksum-'||n,false
			FROM generate_series(1,51) AS s(n)`).Error; err != nil {
			t.Fatal(err)
		}
		first, err := repo.ListPublicationSources(ctx, network, 0)
		if err != nil || first == nil || len(first.Items) != PublicationPageSize || !first.HasMore || first.Offset != 0 {
			t.Fatalf("unexpected first sources page: %+v; %v", first, err)
		}
		second, err := repo.ListPublicationSources(ctx, network, PublicationPageSize)
		if err != nil || second == nil || len(second.Items) != 3 || second.HasMore || second.Offset != PublicationPageSize {
			t.Fatalf("unexpected second sources page: %+v; %v", second, err)
		}
		seen := map[string]PublicationSourceView{}
		for _, row := range append(first.Items, second.Items...) {
			if _, duplicate := seen[row.VersionID]; duplicate || row.NetworkID != network ||
				row.VersionID == "legacy" || row.VersionID == "other-source" {
				t.Fatalf("duplicate or unscoped source: %+v", row)
			}
			seen[row.VersionID] = row
		}
		if seen["source-1"].ReviewStatus != models.FeedSourceApproved ||
			seen["source-1"].ReviewedBy == nil || *seen["source-1"].ReviewedBy != "admin-1" ||
			seen["source-test"].ReviewStatus != models.FeedSourceTest ||
			seen["extra-1"].ReviewStatus != models.FeedSourceUnverified ||
			seen["extra-1"].ReviewedAt != nil {
			t.Fatal("incorrect source review projection")
		}
		out, err := repo.ListPublicationSources(ctx, "network-other", 0)
		if err != nil || out == nil || len(out.Items) != 1 || out.Items[0].VersionID != "other-source" {
			t.Fatalf("wrong other network sources: %+v; %v", out, err)
		}
	})

	_, first := prepareActivationFixture(t, ctx, db)
	t.Run("prepared_build_not_published", func(t *testing.T) {
		state(t, "unpublished", 0, nil, &legacy, false)
		b, err := repo.ListPublicationBuilds(ctx, network, 0)
		if err != nil || b == nil || len(b.Items) != 1 ||
			b.Items[0].EffectiveVersionID != first.EffectiveVersionID ||
			b.Items[0].Fingerprint != first.ExpectedFingerprint ||
			b.Items[0].Active || b.Items[0].EverPublished {
			t.Fatalf("unexpected prepared build: %+v; %v", b, err)
		}
	})
	if _, err := repo.activatePublicationAt(ctx, first, policy, now); err != nil {
		t.Fatal(err)
	}
	t.Run("active_and_audit_head", func(t *testing.T) {
		out := state(t, "active", 1, &first.EffectiveVersionID, nil, false)
		if out.LatestEvent.Action != "activated" || !sameOptionalID(out.LatestEvent.RetiredLegacyVersionID, &legacy) {
			t.Fatalf("unexpected activation event: %+v", out.LatestEvent)
		}
		b, err := repo.ListPublicationBuilds(ctx, network, 0)
		if err != nil || b == nil || len(b.Items) != 1 || !b.Items[0].Active || !b.Items[0].EverPublished {
			t.Fatalf("unexpected active build: %+v; %v", b, err)
		}
	})
	if _, err := repo.restoreLegacyPublicationAt(ctx, LegacyRecoveryInput{
		NetworkID: network, EffectiveVersionID: first.EffectiveVersionID,
		LegacyVersionID: legacy, ExpectedFingerprint: first.ExpectedFingerprint,
		ExpectedRevision: 1, RequestedBy: "admin-2", Reason: "Recovery fixture",
	}, policy, now); err != nil {
		t.Fatal(err)
	}
	t.Run("legacy_recovery_is_not_active_effective", func(t *testing.T) {
		out := state(t, "legacy_recovery", 2, nil, &legacy, true)
		if out.LatestEvent.Action != "legacy_restored" ||
			out.LatestEvent.EffectiveVersionID != first.EffectiveVersionID ||
			!sameOptionalID(out.LatestEvent.RestoredLegacyVersionID, &legacy) {
			t.Fatalf("unexpected recovery event: %+v", out.LatestEvent)
		}
		b, err := repo.ListPublicationBuilds(ctx, network, 0)
		if err != nil || b == nil || len(b.Items) != 1 || b.Items[0].Active || !b.Items[0].EverPublished {
			t.Fatalf("unexpected historical build: %+v; %v", b, err)
		}
		other, err := repo.GetPublicationState(ctx, "network-other")
		if err != nil || other == nil || other.Status != "unpublished" || other.Revision != 0 ||
			other.LatestEvent != nil || other.ActiveEffectiveVersionID != nil ||
			!sameOptionalID(other.GlobalActiveLegacyVersionID, &legacy) || !other.GlobalActiveLegacyRetired {
			t.Fatalf("incorrect other network recovery state: %+v; %v", other, err)
		}
	})
	if _, err := assignments.NewRepository(db).Revoke(ctx, network, "assignment-2", "admin-1", "New draft", 1); err != nil {
		t.Fatal(err)
	}
	b, err := repo.BuildPublication(ctx, publicationRaceInput(t, ctx, db), policy)
	if err != nil {
		t.Fatal(err)
	}
	next := first
	next.EffectiveVersionID = b.EffectiveVersionID
	next.ExpectedFingerprint = b.Fingerprint
	next.ExpectedPreviousVersionID = &first.EffectiveVersionID
	next.ExpectedRevision = 2
	next.RetireLegacyVersionID = nil
	next.ResumeLegacyVersionID = &legacy
	if _, err := repo.activatePublicationAt(ctx, next, policy, now); err != nil {
		t.Fatal(err)
	}
	t.Run("resume_history_order_and_isolation", func(t *testing.T) {
		out := state(t, "active", 3, &next.EffectiveVersionID, nil, false)
		if !sameOptionalID(out.LatestEvent.ResumedLegacyVersionID, &legacy) {
			t.Fatalf("unexpected resume head: %+v", out.LatestEvent)
		}
		h, err := repo.ListPublicationHistory(ctx, network, 0)
		if err != nil || h == nil || len(h.Items) != 3 || h.HasMore ||
			h.Items[0].Revision != 3 || h.Items[1].Revision != 2 || h.Items[2].Revision != 1 ||
			h.Items[1].Action != "legacy_restored" || h.Items[1].RequestedBy != "admin-2" {
			t.Fatalf("unexpected history: %+v; %v", h, err)
		}
		tail, err := repo.ListPublicationHistory(ctx, network, 1)
		if err != nil || tail == nil || len(tail.Items) != 2 || tail.Offset != 1 || tail.Items[0].Revision != 2 {
			t.Fatalf("unexpected offset history: %+v; %v", tail, err)
		}
		builds, err := repo.ListPublicationBuilds(ctx, network, 0)
		if err != nil || builds == nil || len(builds.Items) != 2 || builds.Items[0].EffectiveVersionID != next.EffectiveVersionID ||
			!builds.Items[0].Active || builds.Items[1].Active || !builds.Items[1].EverPublished {
			t.Fatalf("unexpected builds after resume: %+v; %v", builds, err)
		}
		other, err := repo.ListPublicationHistory(ctx, "network-other", 0)
		if err != nil || other == nil || len(other.Items) != 0 || other.Items == nil {
			t.Fatalf("history leaked: %+v; %v", other, err)
		}
		otherBuilds, err := repo.ListPublicationBuilds(ctx, "network-other", 0)
		if err != nil || otherBuilds == nil || len(otherBuilds.Items) != 0 || otherBuilds.Items == nil {
			t.Fatalf("builds leaked: %+v; %v", otherBuilds, err)
		}
		// Prepared effective feeds never appear in the official-source list.
		sources, err := repo.ListPublicationSources(ctx, network, 0)
		if err != nil || sources == nil || len(sources.Items) != PublicationPageSize {
			t.Fatalf("unexpected sources: %+v; %v", sources, err)
		}
		for _, source := range sources.Items {
			if source.VersionID == next.EffectiveVersionID || source.VersionID == first.EffectiveVersionID {
				t.Fatal("effective feed appears in source list")
			}
		}
	})
	t.Run("invalid_and_unknown_reads_do_not_mutate", func(t *testing.T) {
		if out, err := repo.GetPublicationState(ctx, ""); out != nil || !errors.Is(err, ErrInvalidPublicationRead) {
			t.Fatalf("invalid state request: %+v; %v", out, err)
		}
		if out, err := repo.GetPublicationState(ctx, "unknown"); out != nil || !errors.Is(err, ErrNetworkNotFound) {
			t.Fatalf("unknown state request: %+v; %v", out, err)
		}
		for _, offset := range []int{-1, MaxPublicationOffset + 1} {
			if out, err := repo.ListPublicationHistory(ctx, network, offset); out != nil || !errors.Is(err, ErrInvalidPublicationRead) {
				t.Fatalf("invalid history offset: %+v; %v", out, err)
			}
		}
		if out, err := repo.ListPublicationBuilds(ctx, "unknown", 0); out != nil || !errors.Is(err, ErrNetworkNotFound) {
			t.Fatalf("unknown builds: %+v; %v", out, err)
		}
		if out, err := repo.ListPublicationSources(ctx, "unknown", 0); out != nil || !errors.Is(err, ErrNetworkNotFound) {
			t.Fatalf("unknown sources: %+v; %v", out, err)
		}
		publicationRaceCount(t, db, 3, "SELECT count(*) FROM network_publication_events")
		publicationRaceCount(t, db, 2, "SELECT count(*) FROM network_publication_builds")
		publicationRaceCount(t, db, 2, "SELECT count(*) FROM network_feed_source_reviews")
		publicationRaceCount(t, db, 1, "SELECT count(*) FROM feed_versions WHERE active AND id=?", next.EffectiveVersionID)
	})
	t.Run("rollback_read_state", func(t *testing.T) {
		_, err := repo.rollbackPublicationAt(ctx, RollbackInput{
			NetworkID: network, EffectiveVersionID: first.EffectiveVersionID,
			ExpectedFingerprint: first.ExpectedFingerprint, ExpectedRevision: 3,
			ExpectedCurrentVersionID: next.EffectiveVersionID, RequestedBy: "admin-2",
			Reason: "Rollback fixture",
		}, policy, now)
		if err != nil {
			t.Fatal(err)
		}
		out := state(t, "active", 4, &first.EffectiveVersionID, nil, false)
		if out.LatestEvent.Action != "rolled_back" ||
			!sameOptionalID(out.LatestEvent.PreviousVersionID, &next.EffectiveVersionID) {
			t.Fatalf("unexpected rollback head: %+v", out.LatestEvent)
		}
	})
}
