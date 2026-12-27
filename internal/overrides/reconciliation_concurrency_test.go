package overrides

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
)

func testConcurrentReconciliation(
	t *testing.T,
	db *gorm.DB,
	searchPath string,
	networkID string,
) {
	t.Helper()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		15*time.Second,
	)
	defer cancel()

	targetVersionID := "version-rge-reconciliation"

	// Chaque appel utilise sa propre transaction.
	// Les données préparées doivent être visibles depuis
	// plusieurs connexions PostgreSQL indépendantes.
	withTx := func(fn func(*gorm.DB) error) error {
		return db.WithContext(ctx).Transaction(
			func(tx *gorm.DB) error {
				if err := tx.Exec(searchPath).Error; err != nil {
					return err
				}

				return fn(tx)
			},
		)
	}

	var runID string
	var item models.GTFSReconciliationItem

	err := withTx(func(tx *gorm.DB) error {
		migrations := []func(*gorm.DB) error{
			models.MigrateGTFSReconciliation,
			models.MigrateGTFSReconciliationDecisions,
			models.MigrateGTFSReconciliationApplications,
		}

		for _, migrate := range migrations {
			if err := migrate(tx); err != nil {
				return err
			}
		}

		target := models.FeedVersion{
			ID:        targetVersionID,
			NetworkID: &networkID,
			Checksum:  "checksum-concurrent-reconciliation",
			Active:    false,
		}

		if err := tx.Create(&target).Error; err != nil {
			return err
		}

		if err := tx.Exec(`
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
			targetVersionID,
			"rge:S1",
			"Arrêt A",
			49.0,
			6.0,
		).Error; err != nil {
			return err
		}

		repo := NewRepository(tx)

		run, err := repo.CreateReconciliationRun(
			ctx,
			networkID,
			targetVersionID,
			"admin-test",
		)
		if err != nil {
			return err
		}

		runID = run.ID

		if err := tx.Where(
			"network_id = ? AND run_id = ? AND entity_id = ?",
			networkID,
			runID,
			"rge:S1",
		).Take(&item).Error; err != nil {
			return err
		}

		if item.Status != string(ReconciliationPreserved) {
			return fmt.Errorf(
				"expected preserved status, got %s",
				item.Status,
			)
		}

		return nil
	})

	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	results := make(chan error, 2)

	// Deux administrateurs tentent d'appliquer
	// le même rapport au même moment.
	for i := 0; i < 2; i++ {
		author := fmt.Sprintf("admin-concurrent-%d", i+1)

		go func(author string) {
			<-start

			err := withTx(func(tx *gorm.DB) error {
				repo := NewRepository(tx)

				_, err := repo.ApplyReconciliationRun(
					ctx,
					networkID,
					runID,
					author,
					nil,
				)

				return err
			})

			results <- err
		}(author)
	}

	close(start)

	var successes int
	var alreadyApplied int

	for i := 0; i < 2; i++ {
		select {
		case err := <-results:
			switch {
			case err == nil:
				successes++

			case errors.Is(err, ErrReconciliationAlreadyApplied):
				alreadyApplied++

			default:
				t.Errorf("unexpected error: %v", err)
			}

		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	if successes != 1 || alreadyApplied != 1 {
		t.Fatalf(
			"expected one success and one rejection, got %d and %d",
			successes,
			alreadyApplied,
		)
	}

	// Vérification de l'état réel après les deux transactions.
	err = withTx(func(tx *gorm.DB) error {
		var applicationCount int64

		if err := tx.Model(
			&models.GTFSReconciliationApplication{},
		).Where(
			"network_id = ? AND run_id = ?",
			networkID,
			runID,
		).Count(&applicationCount).Error; err != nil {
			return err
		}

		if applicationCount != 1 {
			return fmt.Errorf(
				"expected one application, got %d",
				applicationCount,
			)
		}

		var correctionCount int64

		if err := tx.Model(&models.ManualOverride{}).
			Where(
				`network_id = ?
                 AND entity_id = ?
                 AND base_version_id = ?`,
				networkID,
				"rge:S1",
				targetVersionID,
			).
			Count(&correctionCount).Error; err != nil {
			return err
		}

		if correctionCount != 1 {
			return fmt.Errorf(
				"expected one new correction, got %d",
				correctionCount,
			)
		}

		var latest models.ManualOverride

		if err := tx.Where(
			`network_id = ?
             AND entity_kind = 'stop'
             AND entity_id = ?
             AND field = 'position'`,
			networkID,
			"rge:S1",
		).Order("revision DESC").
			Take(&latest).Error; err != nil {
			return err
		}

		if latest.Revision != item.OverrideRevision+1 {
			return fmt.Errorf(
				"unexpected revision: %d",
				latest.Revision,
			)
		}

		var version models.FeedVersion

		if err := tx.Where(
			"network_id = ? AND id = ?",
			networkID,
			targetVersionID,
		).Take(&version).Error; err != nil {
			return err
		}

		if version.Active {
			return errors.New(
				"concurrent application must not publish the GTFS",
			)
		}

		return nil
	})

	if err != nil {
		t.Fatal(err)
	}

	t.Run("decision_against_application", func(t *testing.T) {
		testConcurrentDecisionAndApplication(
			t,
			ctx,
			withTx,
			networkID,
		)
	})
}

func testConcurrentDecisionAndApplication(
	t *testing.T,
	ctx context.Context,
	withTx func(func(*gorm.DB) error) error,
	networkID string,
) {
	t.Helper()

	targetVersionID := "version-rge-decision-race"

	var runID string
	var item models.GTFSReconciliationItem

	err := withTx(func(tx *gorm.DB) error {
		target := models.FeedVersion{
			ID:        targetVersionID,
			NetworkID: &networkID,
			Checksum:  "checksum-decision-race",
			Active:    false,
		}

		if err := tx.Create(&target).Error; err != nil {
			return err
		}

		// La position officielle a changé :
		// la correction existante doit maintenant être arbitrée.
		if err := tx.Exec(`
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
			targetVersionID,
			"rge:S1",
			"Arrêt A",
			49.8,
			6.8,
		).Error; err != nil {
			return err
		}

		repo := NewRepository(tx)

		run, err := repo.CreateReconciliationRun(
			ctx,
			networkID,
			targetVersionID,
			"admin-test",
		)
		if err != nil {
			return err
		}

		runID = run.ID

		if err := tx.Where(
			"network_id = ? AND run_id = ? AND entity_id = ?",
			networkID,
			runID,
			"rge:S1",
		).Take(&item).Error; err != nil {
			return err
		}

		if item.Status != string(ReconciliationConflict) {
			return fmt.Errorf(
				"expected conflict, got %s",
				item.Status,
			)
		}

		// Décision initiale : conserver la correction manuelle.
		_, err = repo.RecordReconciliationDecision(
			ctx,
			networkID,
			runID,
			item.ID,
			"admin-a",
			0,
			ChoiceKeepManual,
			nil,
		)

		return err
	})

	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	applicationResult := make(chan error, 1)
	decisionResult := make(chan error, 1)

	// Administrateur A applique la décision de révision 1.
	go func() {
		<-start

		applicationResult <- withTx(func(tx *gorm.DB) error {
			_, err := NewRepository(tx).ApplyReconciliationRun(
				ctx,
				networkID,
				runID,
				"admin-a",
				map[string]int64{
					item.ID: 1,
				},
			)

			return err
		})
	}()

	// Administrateur B change la décision.
	go func() {
		<-start

		decisionResult <- withTx(func(tx *gorm.DB) error {
			_, err := NewRepository(tx).RecordReconciliationDecision(
				ctx,
				networkID,
				runID,
				item.ID,
				"admin-b",
				1,
				ChoiceUseOfficial,
				nil,
			)

			return err
		})
	}()

	close(start)

	var applyErr error
	var decisionErr error

	select {
	case applyErr = <-applicationResult:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	select {
	case decisionErr = <-decisionResult:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	applicationWon := applyErr == nil &&
		errors.Is(decisionErr, ErrReconciliationAlreadyApplied)

	decisionWon := decisionErr == nil &&
		errors.Is(applyErr, ErrDecisionRevisionConflict)

	if !applicationWon && !decisionWon {
		t.Fatalf(
			"unexpected concurrent results: apply=%v decision=%v",
			applyErr,
			decisionErr,
		)
	}

	err = withTx(func(tx *gorm.DB) error {
		var applicationCount int64

		if err := tx.Model(
			&models.GTFSReconciliationApplication{},
		).Where(
			"network_id = ? AND run_id = ?",
			networkID,
			runID,
		).Count(&applicationCount).Error; err != nil {
			return err
		}

		var decision models.GTFSReconciliationDecision

		if err := tx.Where(
			"network_id = ? AND run_id = ? AND item_id = ?",
			networkID,
			runID,
			item.ID,
		).Order("revision DESC").
			Take(&decision).Error; err != nil {
			return err
		}

		var correctionCount int64

		if err := tx.Model(&models.ManualOverride{}).
			Where(
				"network_id = ? AND base_version_id = ?",
				networkID,
				targetVersionID,
			).Count(&correctionCount).Error; err != nil {
			return err
		}

		if applicationWon {
			if applicationCount != 1 ||
				correctionCount != 1 ||
				decision.Revision != 1 ||
				decision.Action != string(ChoiceKeepManual) {
				return errors.New(
					"inconsistent state after application",
				)
			}

			var correction models.ManualOverride

			if err := tx.Where(
				"network_id = ? AND base_version_id = ?",
				networkID,
				targetVersionID,
			).Take(&correction).Error; err != nil {
				return err
			}

			oldDesired, err := decodeStoredPosition(
				item.DesiredValue,
			)
			if err != nil {
				return err
			}

			newDesired, err := decodeStoredPosition(
				correction.DesiredValue,
			)
			if err != nil {
				return err
			}

			if oldDesired != newDesired {
				return errors.New(
					"application used an unconfirmed decision",
				)
			}
		}

		if decisionWon {
			if applicationCount != 0 ||
				correctionCount != 0 ||
				decision.Revision != 2 ||
				decision.Action != string(ChoiceUseOfficial) {
				return errors.New(
					"obsolete application must not modify data",
				)
			}
		}

		return nil
	})

	if err != nil {
		t.Fatal(err)
	}
}
