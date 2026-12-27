package overrides

import (
	"context"
	"errors"
	"testing"

	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
)

func testReconciliationValidation(
	t *testing.T,
	tx *gorm.DB,
	repo *Repository,
	networkID string,
	baseVersionID string,
	targetVersionID string,
	otherNetworkID string,
	oldRunID string,
) {
	t.Helper()

	ctx := context.Background()

	t.Run("reject_old_revision", func(t *testing.T) {
		err := repo.ValidateReconciliationRun(
			ctx,
			networkID,
			oldRunID,
		)

		if !errors.Is(err, ErrReconciliationStale) {
			t.Fatalf("expected stale report, got %v", err)
		}
	})

	run, err := repo.CreateReconciliationRun(
		ctx,
		networkID,
		targetVersionID,
		"admin-validation",
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Run("accept_fresh_report", func(t *testing.T) {
		err := repo.ValidateReconciliationRun(
			ctx,
			networkID,
			run.ID,
		)

		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("reject_wrong_network", func(t *testing.T) {
		err := repo.ValidateReconciliationRun(
			ctx,
			otherNetworkID,
			run.ID,
		)

		if !errors.Is(err, ErrReconciliationRunNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_unknown_report", func(t *testing.T) {
		err := repo.ValidateReconciliationRun(
			ctx,
			networkID,
			"unknown-report",
		)

		if !errors.Is(err, ErrReconciliationRunNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_active_target", func(t *testing.T) {
		if err := tx.Exec(`
			UPDATE feed_versions
			SET active = true
			WHERE id = ?
		`, targetVersionID).Error; err != nil {
			t.Fatal(err)
		}

		defer func() {
			if err := tx.Exec(`
				UPDATE feed_versions
				SET active = false
				WHERE id = ?
			`, targetVersionID).Error; err != nil {
				t.Error(err)
			}
		}()

		err := repo.ValidateReconciliationRun(
			ctx,
			networkID,
			run.ID,
		)

		if !errors.Is(err, ErrReconciliationTargetActive) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_changed_official_position", func(t *testing.T) {
		// S3 reste en conflit, mais sa position officielle change.
		// Vérifie que le contrôle ne repose pas uniquement
		// sur le statut de réconciliation.
		err := tx.Exec(`
			UPDATE stops
			SET lat = ?, lon = ?
			WHERE feed_version_id = ?
			  AND stop_id = ?
		`,
			49.31,
			6.31,
			targetVersionID,
			"rge:S3",
		).Error

		if err != nil {
			t.Fatal(err)
		}

		defer func() {
			err := tx.Exec(`
				UPDATE stops
				SET lat = ?, lon = ?
				WHERE feed_version_id = ?
				  AND stop_id = ?
			`,
				49.3,
				6.3,
				targetVersionID,
				"rge:S3",
			).Error

			if err != nil {
				t.Error(err)
			}
		}()

		err = repo.ValidateReconciliationRun(
			ctx,
			networkID,
			run.ID,
		)

		if !errors.Is(err, ErrReconciliationStale) {
			t.Fatalf("expected stale report, got %v", err)
		}
	})

	t.Run("reject_new_correction", func(t *testing.T) {
		// Le rapport doit encore être valide avant l'ajout.
		if err := repo.ValidateReconciliationRun(
			ctx,
			networkID,
			run.ID,
		); err != nil {
			t.Fatal(err)
		}

		err := tx.Exec(`
			INSERT INTO stops (
				id,
				feed_version_id,
				stop_id,
				name,
				lat,
				lon
			)
			VALUES (?, ?, ?, ?, ?, ?)
		`,
			id.New(),
			baseVersionID,
			"rge:S7",
			"Nouvel arrêt corrigé",
			49.0,
			6.0,
		).Error

		if err != nil {
			t.Fatal(err)
		}

		_, err = repo.SaveStopPosition(
			ctx,
			networkID,
			baseVersionID,
			"rge:S7",
			"admin-concurrent",
			0,
			Position{Lat: 49.1, Lon: 6.1},
		)

		if err != nil {
			t.Fatal(err)
		}

		err = repo.ValidateReconciliationRun(
			ctx,
			networkID,
			run.ID,
		)

		if !errors.Is(err, ErrReconciliationStale) {
			t.Fatalf("expected stale report, got %v", err)
		}
	})
}
