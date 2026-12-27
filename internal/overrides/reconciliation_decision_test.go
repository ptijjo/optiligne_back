package overrides

import (
	"context"
	"errors"
	"testing"

	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
)

func testReconciliationDecisions(
	t *testing.T,
	tx *gorm.DB,
	repo *Repository,
	networkID string,
	targetVersionID string,
	otherNetworkID string,
	oldRunID string,
) {
	t.Helper()

	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if err := models.MigrateGTFSReconciliationDecisions(
			tx,
		); err != nil {
			t.Fatal(err)
		}
	}

	run, err := repo.CreateReconciliationRun(
		ctx,
		networkID,
		targetVersionID,
		"admin-analysis",
	)

	if err != nil {
		t.Fatal(err)
	}

	findItem := func(runID, stopID string) models.GTFSReconciliationItem {
		t.Helper()

		var item models.GTFSReconciliationItem

		err := tx.
			Where("run_id = ? AND entity_id = ?", runID, stopID).
			Take(&item).Error

		if err != nil {
			t.Fatal(err)
		}

		return item
	}

	conflict := findItem(run.ID, "rge:S3")
	orphaned := findItem(run.ID, "rge:S4")
	preserved := findItem(run.ID, "rge:S1")

	var beforeCount int64

	if err := tx.Model(&models.ManualOverride{}).
		Count(&beforeCount).Error; err != nil {
		t.Fatal(err)
	}

	record := func(
		itemID string,
		expectedRevision int64,
		choice ReconciliationChoice,
		custom *Position,
	) (*models.GTFSReconciliationDecision, error) {
		return repo.RecordReconciliationDecision(
			ctx,
			networkID,
			run.ID,
			itemID,
			"admin-decision",
			expectedRevision,
			choice,
			custom,
		)
	}

	var first *models.GTFSReconciliationDecision

	t.Run("keep_manual_position", func(t *testing.T) {
		var err error

		first, err = record(
			conflict.ID,
			0,
			ChoiceKeepManual,
			nil,
		)

		if err != nil {
			t.Fatal(err)
		}

		if first.Revision != 1 ||
			first.RequestedBy != "admin-decision" ||
			first.SelectedValue == nil {
			t.Fatal("invalid first decision")
		}

		position, err := decodeStoredPosition(
			*first.SelectedValue,
		)

		if err != nil {
			t.Fatal(err)
		}

		if position != (Position{Lat: 49.1, Lon: 6.1}) {
			t.Fatal("expected manual position")
		}
	})

	if first == nil {
		t.Fatal("initial decision failed")
	}

	t.Run("reject_stale_decision_revision", func(t *testing.T) {
		_, err := record(
			conflict.ID,
			0,
			ChoiceUseOfficial,
			nil,
		)

		if !errors.Is(err, ErrDecisionRevisionConflict) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("choose_official_position", func(t *testing.T) {
		decision, err := record(
			conflict.ID,
			1,
			ChoiceUseOfficial,
			nil,
		)

		if err != nil {
			t.Fatal(err)
		}

		if decision.Revision != 2 ||
			decision.SelectedValue == nil {
			t.Fatal("expected decision revision 2")
		}

		position, err := decodeStoredPosition(
			*decision.SelectedValue,
		)

		if err != nil {
			t.Fatal(err)
		}

		if position != (Position{Lat: 49.3, Lon: 6.3}) {
			t.Fatal("expected incoming official position")
		}
	})

	t.Run("choose_custom_position", func(t *testing.T) {
		custom := Position{
			Lat: 49.5,
			Lon: 6.5,
		}

		decision, err := record(
			conflict.ID,
			2,
			ChoiceCustomPosition,
			&custom,
		)

		if err != nil {
			t.Fatal(err)
		}

		if decision.Revision != 3 ||
			decision.SelectedValue == nil {
			t.Fatal("expected decision revision 3")
		}

		position, err := decodeStoredPosition(
			*decision.SelectedValue,
		)

		if err != nil {
			t.Fatal(err)
		}

		if position != custom {
			t.Fatal("expected custom position")
		}
	})

	t.Run("reject_invalid_custom_position", func(t *testing.T) {
		invalid := Position{Lat: 100, Lon: 6}

		_, err := record(
			conflict.ID,
			3,
			ChoiceCustomPosition,
			&invalid,
		)

		if !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_missing_custom_position", func(t *testing.T) {
		_, err := record(
			conflict.ID,
			3,
			ChoiceCustomPosition,
			nil,
		)

		if !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("ignore_removed_stop", func(t *testing.T) {
		decision, err := record(
			orphaned.ID,
			0,
			ChoiceIgnoreMissing,
			nil,
		)

		if err != nil {
			t.Fatal(err)
		}

		if decision.Revision != 1 ||
			decision.SelectedValue != nil {
			t.Fatal("invalid orphan resolution")
		}
	})

	t.Run("reject_position_for_removed_stop", func(t *testing.T) {
		_, err := record(
			orphaned.ID,
			1,
			ChoiceKeepManual,
			nil,
		)

		if !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_automatic_item", func(t *testing.T) {
		_, err := record(
			preserved.ID,
			0,
			ChoiceUseOfficial,
			nil,
		)

		if !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_unknown_item", func(t *testing.T) {
		_, err := record(
			"unknown-item",
			0,
			ChoiceKeepManual,
			nil,
		)

		if !errors.Is(err, ErrReconciliationItemNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_wrong_network", func(t *testing.T) {
		_, err := repo.RecordReconciliationDecision(
			ctx,
			otherNetworkID,
			run.ID,
			conflict.ID,
			"admin-decision",
			0,
			ChoiceKeepManual,
			nil,
		)

		if !errors.Is(err, ErrReconciliationRunNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_stale_report", func(t *testing.T) {
		oldItem := findItem(oldRunID, "rge:S3")

		_, err := repo.RecordReconciliationDecision(
			ctx,
			networkID,
			oldRunID,
			oldItem.ID,
			"admin-decision",
			0,
			ChoiceKeepManual,
			nil,
		)

		if !errors.Is(err, ErrReconciliationStale) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("preserve_decision_history", func(t *testing.T) {
		var decisions []models.GTFSReconciliationDecision

		err := tx.
			Where("item_id = ?", conflict.ID).
			Order("revision ASC").
			Find(&decisions).Error

		if err != nil {
			t.Fatal(err)
		}

		if len(decisions) != 3 {
			t.Fatalf(
				"expected 3 decision revisions, got %d",
				len(decisions),
			)
		}

		expected := []ReconciliationChoice{
			ChoiceKeepManual,
			ChoiceUseOfficial,
			ChoiceCustomPosition,
		}

		for i, decision := range decisions {
			if decision.Revision != int64(i+1) ||
				decision.Action != string(expected[i]) {
				t.Fatal("decision history must be preserved")
			}
		}
	})

	t.Run("no_correction_applied", func(t *testing.T) {
		var afterCount int64

		if err := tx.Model(&models.ManualOverride{}).
			Count(&afterCount).Error; err != nil {
			t.Fatal(err)
		}

		if beforeCount != afterCount {
			t.Fatal("decisions must not modify manual overrides")
		}

		var official Position

		err := tx.Table("stops").
			Select("lat, lon").
			Where("feed_version_id = ?", targetVersionID).
			Where("stop_id = ?", "rge:S3").
			Take(&official).Error

		if err != nil {
			t.Fatal(err)
		}

		if official != (Position{Lat: 49.3, Lon: 6.3}) {
			t.Fatal("official position must remain unchanged")
		}
	})
}
