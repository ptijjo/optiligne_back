package assignments

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestConcurrentRouteAssignments(t *testing.T) {
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()

	var databaseName string

	if err := db.Raw("SELECT current_database()").
		Scan(&databaseName).Error; err != nil {
		t.Fatal(err)
	}

	if databaseName != "optiligne_test" {
		t.Fatal("tests must use optiligne_test")
	}

	schema := "assign_concurrency_" + id.New()

	if err := db.Exec(
		fmt.Sprintf("CREATE SCHEMA %q", schema),
	).Error; err != nil {
		t.Fatal(err)
	}

	defer func() {
		if err := db.Exec(
			fmt.Sprintf("DROP SCHEMA %q CASCADE", schema),
		).Error; err != nil {
			t.Errorf("schema cleanup failed: %v", err)
		}
	}()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	// Chaque appel utilise sa propre transaction.
	// Les connexions PostgreSQL peuvent donc réellement
	// entrer en concurrence.
	run := func(fn func(*gorm.DB) error) error {
		return db.WithContext(ctx).Transaction(
			func(tx *gorm.DB) error {
				if err := tx.Exec(
					fmt.Sprintf(
						"SET LOCAL search_path TO %q",
						schema,
					),
				).Error; err != nil {
					return err
				}

				return fn(tx)
			},
		)
	}

	networkID := "network-rge"

	if err := run(func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(
			&models.Network{},
			&models.FeedVersion{},
			&models.Route{},
			&models.Operator{},
			&models.Depot{},
		); err != nil {
			return err
		}

		if err := models.MigrateFeedPublicationProvenance(tx); err != nil {
			return err
		}

		if err := models.MigrateNetworkRouteAssignments(tx); err != nil {
			return err
		}

		if err := models.MigrateNetworkRouteAssignmentEvents(tx); err != nil {
			return err
		}

		fixtures := []any{
			&models.Network{
				ID:       networkID,
				Code:     "rge",
				Name:     "Grand Est",
				Timezone: "Europe/Paris",
				Enabled:  true,
			},
			&models.FeedVersion{
				ID:        "version-1",
				NetworkID: &networkID,
				Checksum:  "checksum-1",
			},
			&models.Route{
				ID:            id.New(),
				FeedVersionID: "version-1",
				RouteID:       "rge:R1",
				ShortName:     "R1",
			},
			&models.Operator{
				ID:   "operator-1",
				Code: "operator1",
				Name: "Transporteur 1",
			},
			&models.Depot{
				ID:         "depot-1",
				OperatorID: "operator-1",
				Code:       "depot1",
				Name:       "Depot 1",
			},
		}

		for _, fixture := range fixtures {
			if err := tx.Create(fixture).Error; err != nil {
				return err
			}
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	input := CreateInput{
		NetworkID:  networkID,
		VersionID:  "version-1",
		RouteID:    "rge:R1",
		OperatorID: "operator-1",
		DepotID:    "depot-1",
		CreatedBy:  "admin-1",
	}

	// Lance deux opérations simultanément.
	runConcurrent := func(
		first func() error,
		second func() error,
	) []error {
		start := make(chan struct{})
		results := make(chan error, 2)

		go func() {
			<-start
			results <- first()
		}()

		go func() {
			<-start
			results <- second()
		}()

		close(start)

		return []error{
			<-results,
			<-results,
		}
	}

	expectOneWinner := func(
		t *testing.T,
		results []error,
		expectedError error,
	) {
		t.Helper()

		successes := 0
		conflicts := 0

		for _, err := range results {
			switch {
			case err == nil:
				successes++

			case errors.Is(err, expectedError):
				conflicts++

			default:
				t.Fatalf("unexpected error: %v", err)
			}
		}

		if successes != 1 || conflicts != 1 {
			t.Fatalf(
				"expected one success and one conflict, got %v",
				results,
			)
		}
	}

	t.Run("concurrent_creation", func(t *testing.T) {
		create := func() error {
			return run(func(tx *gorm.DB) error {
				_, err := NewRepository(tx).Create(ctx, input)
				return err
			})
		}

		results := runConcurrent(create, create)

		expectOneWinner(
			t,
			results,
			ErrAlreadyAssigned,
		)
	})

	var assignment models.NetworkRouteAssignment

	if err := run(func(tx *gorm.DB) error {
		if err := tx.
			Where("network_id = ?", networkID).
			Take(&assignment).Error; err != nil {
			return err
		}

		var count int64

		if err := tx.Model(
			&models.NetworkRouteAssignment{},
		).Count(&count).Error; err != nil {
			return err
		}

		if count != 1 {
			return fmt.Errorf(
				"expected one persisted assignment, got %d",
				count,
			)
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	t.Run("concurrent_revocation", func(t *testing.T) {
		revoke := func(actor string) func() error {
			return func() error {
				return run(func(tx *gorm.DB) error {
					_, err := NewRepository(tx).Revoke(
						ctx,
						networkID,
						assignment.ID,
						actor,
						"Fin du contrat",
						1,
					)
					return err
				})
			}
		}

		results := runConcurrent(
			revoke("admin-1"),
			revoke("admin-2"),
		)

		expectOneWinner(
			t,
			results,
			ErrRevisionConflict,
		)
	})

	t.Run("concurrent_restoration", func(t *testing.T) {
		restore := func(actor string) func() error {
			return func() error {
				return run(func(tx *gorm.DB) error {
					_, err := NewRepository(tx).Restore(
						ctx,
						networkID,
						"version-1",
						assignment.ID,
						actor,
						"Nouveau contrat",
						2,
					)
					return err
				})
			}
		}

		results := runConcurrent(
			restore("admin-3"),
			restore("admin-4"),
		)

		expectOneWinner(
			t,
			results,
			ErrRevisionConflict,
		)
	})

	t.Run("verify_final_state", func(t *testing.T) {
		if err := run(func(tx *gorm.DB) error {
			var current models.NetworkRouteAssignment

			if err := tx.
				Where("id = ?", assignment.ID).
				Take(&current).Error; err != nil {
				return err
			}

			if current.Revision != 3 ||
				current.RevokedAt != nil ||
				current.RevokedBy != nil {
				return fmt.Errorf(
					"unexpected final assignment: %+v",
					current,
				)
			}

			var events int64

			if err := tx.
				Table("network_route_assignment_events").
				Where("assignment_id = ?", assignment.ID).
				Count(&events).Error; err != nil {
				return err
			}

			if events != 3 {
				return fmt.Errorf(
					"expected exactly 3 events, got %d",
					events,
				)
			}

			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("rollback_when_event_insert_fails", func(t *testing.T) {
		if err := run(func(tx *gorm.DB) error {
			// Contrainte temporaire de test :
			// interdit l'écriture du prochain événement.
			if err := tx.Exec(`
				ALTER TABLE network_route_assignment_events
				ADD CONSTRAINT test_reject_revision_4
				CHECK (revision <> 4)
			`).Error; err != nil {
				return err
			}

			_, err := NewRepository(tx).Revoke(
				ctx,
				networkID,
				assignment.ID,
				"admin-5",
				"Test rollback",
				3,
			)

			if err == nil {
				return errors.New("expected event insertion failure")
			}

			var pgErr interface {
				SQLState() string
			}

			if !errors.As(err, &pgErr) ||
				pgErr.SQLState() != "23514" {
				return fmt.Errorf(
					"unexpected error: %w",
					err,
				)
			}

			var current models.NetworkRouteAssignment

			if err := tx.
				Where("id = ?", assignment.ID).
				Take(&current).Error; err != nil {
				return err
			}

			if current.Revision != 3 ||
				current.RevokedAt != nil ||
				current.RevokedBy != nil {
				return errors.New(
					"assignment mutation must be rolled back",
				)
			}

			var count int64

			if err := tx.
				Table("network_route_assignment_events").
				Where("assignment_id = ?", assignment.ID).
				Count(&count).Error; err != nil {
				return err
			}

			if count != 3 {
				return errors.New(
					"event history must remain unchanged",
				)
			}

			return tx.Exec(`
				ALTER TABLE network_route_assignment_events
				DROP CONSTRAINT test_reject_revision_4
			`).Error
		}); err != nil {
			t.Fatal(err)
		}
	})
}
