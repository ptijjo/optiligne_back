package overrides

import (
	"context"
	"errors"
	"testing"

	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
)

func testApplyReconciliation(
	t *testing.T,
	tx *gorm.DB,
	repo *Repository,
	networkID string,
	targetVersionID string,
) {
	t.Helper()

	ctx := context.Background()

	if err := models.MigrateGTFSReconciliationApplications(tx); err != nil {
		t.Fatal(err)
	}

	run, err := repo.CreateReconciliationRun(
		ctx,
		networkID,
		targetVersionID,
		"admin-test",
	)
	if err != nil {
		t.Fatal(err)
	}

	var items []models.GTFSReconciliationItem

	if err := tx.Where(
		"network_id = ? AND run_id = ?",
		networkID,
		run.ID,
	).Find(&items).Error; err != nil {
		t.Fatal(err)
	}

	if len(items) == 0 {
		t.Fatal("expected reconciliation items")
	}

	countCorrections := func(t *testing.T) int64 {
		t.Helper()

		var count int64

		if err := tx.Model(&models.ManualOverride{}).
			Where("network_id = ?", networkID).
			Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		return count
	}

	countApplications := func(t *testing.T) int64 {
		t.Helper()

		var count int64

		if err := tx.Model(
			&models.GTFSReconciliationApplication{},
		).Where(
			"network_id = ? AND run_id = ?",
			networkID,
			run.ID,
		).Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		return count
	}

	initialCount := countCorrections(t)

	t.Run("reject_unresolved_report", func(t *testing.T) {
		_, err := repo.ApplyReconciliationRun(
			ctx,
			networkID,
			run.ID,
			"admin-test",
			nil,
		)

		if !errors.Is(err, ErrReconciliationIncomplete) {
			t.Fatalf("unexpected error: %v", err)
		}

		if countApplications(t) != 0 ||
			countCorrections(t) != initialCount {
			t.Fatal("incomplete report must not modify data")
		}
	})

	expected := make(map[string]int64)

	var conflictID string
	var expectedCorrections int64

	for _, item := range items {
		var choice ReconciliationChoice
		var custom *Position

		switch item.Status {
		case string(ReconciliationConflict):
			choice = ChoiceCustomPosition
			custom = &Position{Lat: 49.5, Lon: 6.5}
			conflictID = item.ID
			expectedCorrections++

		case string(ReconciliationOrphaned):
			choice = ChoiceIgnoreMissing

		default:
			expectedCorrections++
			continue
		}

		decision, err := repo.RecordReconciliationDecision(
			ctx,
			networkID,
			run.ID,
			item.ID,
			"admin-test",
			0,
			choice,
			custom,
		)
		if err != nil {
			t.Fatal(err)
		}

		expected[item.ID] = decision.Revision
	}

	if conflictID == "" {
		t.Fatal("expected at least one conflict")
	}

	t.Run("reject_stale_decision", func(t *testing.T) {
		stale := make(map[string]int64, len(expected))

		for key, value := range expected {
			stale[key] = value
		}

		stale[conflictID]--

		_, err := repo.ApplyReconciliationRun(
			ctx,
			networkID,
			run.ID,
			"admin-test",
			stale,
		)

		if !errors.Is(err, ErrDecisionRevisionConflict) {
			t.Fatalf("unexpected error: %v", err)
		}

		if countApplications(t) != 0 ||
			countCorrections(t) != initialCount {
			t.Fatal("stale decision must not modify data")
		}
	})

	t.Run("rollback_failed_application", func(t *testing.T) {
		if err := tx.Exec(`
            ALTER TABLE manual_overrides
            ADD CONSTRAINT test_reject_application
            CHECK (requested_by <> 'apply-failure')
            NOT VALID
        `).Error; err != nil {
			t.Fatal(err)
		}

		_, applyErr := repo.ApplyReconciliationRun(
			ctx,
			networkID,
			run.ID,
			"apply-failure",
			expected,
		)

		if err := tx.Exec(`
            ALTER TABLE manual_overrides
            DROP CONSTRAINT test_reject_application
        `).Error; err != nil {
			t.Fatal(err)
		}

		if applyErr == nil {
			t.Fatal("expected application failure")
		}

		if countApplications(t) != 0 ||
			countCorrections(t) != initialCount {
			t.Fatal("application must be fully rolled back")
		}
	})

	t.Run("apply_report", func(t *testing.T) {
		application, err := repo.ApplyReconciliationRun(
			ctx,
			networkID,
			run.ID,
			"admin-test",
			expected,
		)
		if err != nil {
			t.Fatal(err)
		}

		if application.RunID != run.ID ||
			application.NetworkID != networkID {
			t.Fatal("incorrect application identity")
		}

		if countApplications(t) != 1 {
			t.Fatal("expected one application")
		}

		if countCorrections(t) != initialCount+expectedCorrections {
			t.Fatal("unexpected number of new revisions")
		}
	})

	t.Run("verify_application_history", func(t *testing.T) {
		var applied []models.GTFSReconciliationApplicationItem

		if err := tx.Where(
			"network_id = ? AND run_id = ?",
			networkID,
			run.ID,
		).Find(&applied).Error; err != nil {
			t.Fatal(err)
		}

		if len(applied) != len(items) {
			t.Fatal("every item must have application history")
		}

		byID := make(
			map[string]models.GTFSReconciliationItem,
			len(items),
		)

		for _, item := range items {
			byID[item.ID] = item
		}

		for _, result := range applied {
			item := byID[result.ItemID]

			if item.Status == string(ReconciliationOrphaned) {
				if result.NewOverrideID != nil ||
					result.DecisionID == nil {
					t.Fatal("orphaned correction must remain historical")
				}

				continue
			}

			if result.NewOverrideID == nil {
				t.Fatal("missing new correction")
			}

			var correction models.ManualOverride

			if err := tx.Where(
				"id = ? AND network_id = ?",
				*result.NewOverrideID,
				networkID,
			).Take(&correction).Error; err != nil {
				t.Fatal(err)
			}

			if correction.BaseVersionID != targetVersionID ||
				correction.Revision != item.OverrideRevision+1 ||
				correction.EntityID != item.EntityID {
				t.Fatal("incorrect rebased correction")
			}

			incoming, err := decodeStoredPosition(
				*item.IncomingValue,
			)

			if err != nil {
				t.Fatal(err)
			}

			base, err := decodeStoredPosition(
				correction.BaseValue,
			)
			if err != nil {
				t.Fatal(err)
			}

			if base != incoming {
				t.Fatal("new official base must be preserved")
			}

			desired, err := decodeStoredPosition(
				correction.DesiredValue,
			)
			if err != nil {
				t.Fatal(err)
			}

			if item.Status == string(ReconciliationConflict) {
				if desired != (Position{Lat: 49.5, Lon: 6.5}) ||
					result.DecisionID == nil {
					t.Fatal("custom decision was not applied")
				}
			} else {
				effective, err := decodeStoredPosition(
					*item.EffectiveValue,
				)
				if err != nil {
					t.Fatal(err)
				}

				if desired != effective {
					t.Fatal("incorrect automatic reconciliation")
				}
			}

			var original models.ManualOverride

			if err := tx.Where(
				"id = ?",
				item.OverrideID,
			).Take(&original).Error; err != nil {
				t.Fatal(err)
			}

			if original.Revision != item.OverrideRevision {
				t.Fatal("historical revision was modified")
			}

			var official Position

			if err := tx.Table("stops").
				Select("lat, lon").
				Where(
					"feed_version_id = ? AND stop_id = ?",
					targetVersionID,
					item.EntityID,
				).Take(&official).Error; err != nil {
				t.Fatal(err)
			}

			if official != incoming {
				t.Fatal("official stop must remain unchanged")
			}
		}
	})

	t.Run("reject_double_application", func(t *testing.T) {
		_, err := repo.ApplyReconciliationRun(
			ctx,
			networkID,
			run.ID,
			"admin-test",
			expected,
		)

		if !errors.Is(err, ErrReconciliationAlreadyApplied) {
			t.Fatalf("unexpected error: %v", err)
		}

		if countApplications(t) != 1 ||
			countCorrections(t) != initialCount+expectedCorrections {
			t.Fatal("duplicate application modified data")
		}
	})

	t.Run("freeze_applied_decisions", func(t *testing.T) {
		_, err := repo.RecordReconciliationDecision(
			ctx,
			networkID,
			run.ID,
			conflictID,
			"admin-test",
			expected[conflictID],
			ChoiceUseOfficial,
			nil,
		)

		if !errors.Is(err, ErrReconciliationAlreadyApplied) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("version_remains_inactive", func(t *testing.T) {
		var version models.FeedVersion

		if err := tx.Where(
			"network_id = ? AND id = ?",
			networkID,
			targetVersionID,
		).Take(&version).Error; err != nil {
			t.Fatal(err)
		}

		if version.Active {
			t.Fatal("reconciliation must not publish the GTFS")
		}
	})
}
