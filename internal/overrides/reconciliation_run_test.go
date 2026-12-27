package overrides

import (
	"context"
	"errors"
	"testing"

	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
)

func testPersistReconciliation(
	t *testing.T,
	tx *gorm.DB,
	repo *Repository,
	networkID string,
	baseVersionID string,
	targetVersionID string,
	otherNetworkID string,
) {
	t.Helper()

	ctx := context.Background()

	// Vérifie également que la migration est rejouable.
	for i := 0; i < 2; i++ {
		if err := models.MigrateGTFSReconciliation(tx); err != nil {
			t.Fatal(err)
		}

		if err := models.MigrateGTFSReconciliationDecisions(tx); err != nil {
			t.Fatal(err)
		}

		if err := models.MigrateGTFSReconciliationApplications(tx); err != nil {
			t.Fatal(err)
		}
	}

	var run *models.GTFSReconciliationRun

	t.Run("persist_report", func(t *testing.T) {
		var err error

		run, err = repo.CreateReconciliationRun(
			ctx,
			networkID,
			targetVersionID,
			"admin-reconciliation",
		)

		if err != nil {
			t.Fatal(err)
		}

		if run.ID == "" ||
			run.NetworkID != networkID ||
			run.TargetVersionID != targetVersionID ||
			run.RequestedBy != "admin-reconciliation" {
			t.Fatalf("unexpected run: %+v", run)
		}

		var items []models.GTFSReconciliationItem

		err = tx.
			Where("run_id = ?", run.ID).
			Find(&items).Error

		if err != nil {
			t.Fatal(err)
		}

		if len(items) != 5 {
			t.Fatalf("expected 5 items, got %d", len(items))
		}

		counts := make(map[string]int)

		for _, item := range items {
			counts[item.Status]++

			if item.NetworkID != networkID {
				t.Fatal("unexpected item network")
			}

			switch item.Status {
			case "conflict", "orphaned":
				if item.EffectiveValue != nil {
					t.Fatal("unresolved item must have no effective value")
				}

			default:
				if item.EffectiveValue == nil {
					t.Fatal("expected effective value")
				}
			}

			if item.Status == "orphaned" &&
				item.IncomingValue != nil {
				t.Fatal("orphaned stop must have no incoming value")
			}
		}

		for _, status := range []string{
			"preserved",
			"integrated",
			"conflict",
			"orphaned",
			"no_correction",
		} {
			if counts[status] != 1 {
				t.Fatalf("expected one %s item", status)
			}
		}
	})

	if run == nil {
		t.Fatal("initial report creation failed")
	}

	t.Run("reject_wrong_network", func(t *testing.T) {
		_, err := repo.CreateReconciliationRun(
			ctx,
			otherNetworkID,
			targetVersionID,
			"admin-reconciliation",
		)

		if !errors.Is(err, ErrReconciliationVersionNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_empty_author", func(t *testing.T) {
		_, err := repo.CreateReconciliationRun(
			ctx,
			networkID,
			targetVersionID,
			"",
		)

		if !errors.Is(err, ErrInvalidReconciliation) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("preserve_historical_report", func(t *testing.T) {
		// Une nouvelle correction est enregistrée
		// après la création du rapport.
		correction, err := repo.SaveStopPosition(
			ctx,
			networkID,
			baseVersionID,
			"rge:S1",
			"admin-other",
			2,
			Position{Lat: 49.4, Lon: 6.4},
		)

		if err != nil {
			t.Fatal(err)
		}

		if correction.Revision != 3 {
			t.Fatal("expected revision 3")
		}

		var oldItem models.GTFSReconciliationItem

		err = tx.
			Where("run_id = ? AND entity_id = ?", run.ID, "rge:S1").
			First(&oldItem).Error

		if err != nil {
			t.Fatal(err)
		}

		if oldItem.OverrideRevision != 2 {
			t.Fatal("historical report must retain revision 2")
		}

		oldDesired, err := decodeStoredPosition(
			oldItem.DesiredValue,
		)

		if err != nil {
			t.Fatal(err)
		}

		if oldDesired != (Position{Lat: 49.2, Lon: 6.2}) {
			t.Fatal("historical value must remain unchanged")
		}

		newRun, err := repo.CreateReconciliationRun(
			ctx,
			networkID,
			targetVersionID,
			"admin-reconciliation",
		)

		if err != nil {
			t.Fatal(err)
		}

		if newRun.ID == run.ID {
			t.Fatal("new analysis must create a new report")
		}

		var newItem models.GTFSReconciliationItem

		err = tx.
			Where(
				"run_id = ? AND entity_id = ?",
				newRun.ID,
				"rge:S1",
			).
			First(&newItem).Error

		if err != nil {
			t.Fatal(err)
		}

		if newItem.OverrideRevision != 3 {
			t.Fatal("new report must reference revision 3")
		}
	})

	t.Run("rollback_partial_report", func(t *testing.T) {
		// Simule une erreur d'insertion après la création
		// de l'en-tête du rapport.
		err := tx.Exec(`
			ALTER TABLE gtfs_reconciliation_items
			ADD CONSTRAINT test_reject_reconciliation_item
			CHECK (entity_id <> 'rge:S3') NOT VALID
		`).Error

		if err != nil {
			t.Fatal(err)
		}

		defer func() {
			if err := tx.Exec(`
				ALTER TABLE gtfs_reconciliation_items
				DROP CONSTRAINT test_reject_reconciliation_item
			`).Error; err != nil {
				t.Error(err)
			}
		}()

		var beforeRuns int64
		var beforeItems int64

		if err := tx.Model(&models.GTFSReconciliationRun{}).
			Count(&beforeRuns).Error; err != nil {
			t.Fatal(err)
		}

		if err := tx.Model(&models.GTFSReconciliationItem{}).
			Count(&beforeItems).Error; err != nil {
			t.Fatal(err)
		}

		_, err = repo.CreateReconciliationRun(
			ctx,
			networkID,
			targetVersionID,
			"admin-reconciliation",
		)

		if err == nil {
			t.Fatal("expected persistence failure")
		}

		var afterRuns int64
		var afterItems int64

		if err := tx.Model(&models.GTFSReconciliationRun{}).
			Count(&afterRuns).Error; err != nil {
			t.Fatal(err)
		}

		if err := tx.Model(&models.GTFSReconciliationItem{}).
			Count(&afterItems).Error; err != nil {
			t.Fatal(err)
		}

		if afterRuns != beforeRuns {
			t.Fatal("incomplete report must be rolled back")
		}

		if afterItems != beforeItems {
			t.Fatal("partial items must be rolled back")
		}
	})

	t.Run("validate_reconciliation", func(t *testing.T) {
		testReconciliationValidation(
			t,
			tx,
			repo,
			networkID,
			baseVersionID,
			targetVersionID,
			otherNetworkID,
			run.ID,
		)
	})

	t.Run("record_decisions", func(t *testing.T) {
		testReconciliationDecisions(
			t,
			tx,
			repo,
			networkID,
			targetVersionID,
			otherNetworkID,
			run.ID,
		)
	})

	t.Run("apply_reconciliation", func(t *testing.T) {
		testApplyReconciliation(
			t,
			tx,
			repo,
			networkID,
			targetVersionID,
		)
	})
}
