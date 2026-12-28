package overrides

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

func TestConcurrentStopPositionOverrides(t *testing.T) {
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

	sqlDB.SetMaxOpenConns(4)

	var databaseName string

	if err := db.Raw("SELECT current_database()").
		Scan(&databaseName).Error; err != nil {
		t.Fatal(err)
	}

	if databaseName != "optiligne_test" {
		t.Fatal("tests must use optiligne_test")
	}

	schema := "overrides_" + id.New()

	searchPath := fmt.Sprintf(
		"SET LOCAL search_path TO %q",
		schema,
	)

	network := models.Network{
		ID:       "network-rge",
		Code:     "rge",
		Name:     "Grand Est",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	version := models.FeedVersion{
		ID:        "version-rge",
		NetworkID: &network.ID,
		Checksum:  "checksum-rge",
	}

	// Préparer les données dans une transaction validée
	// pour les rendre visibles aux deux connexions.
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(
			fmt.Sprintf("CREATE SCHEMA %q", schema),
		).Error; err != nil {
			return err
		}

		if err := tx.Exec(searchPath).Error; err != nil {
			return err
		}

		if err := tx.AutoMigrate(
			&models.Network{},
			&models.FeedVersion{},
			&models.Stop{},
		); err != nil {
			return err
		}

		if err := models.MigrateFeedPublicationProvenance(tx); err != nil {
			return err
		}

		if err := models.MigrateManualOverrides(tx); err != nil {
			return err
		}

		if err := tx.Create(&network).Error; err != nil {
			return err
		}

		if err := tx.Create(&version).Error; err != nil {
			return err
		}

		return tx.Exec(`
			INSERT INTO stops (
				id, feed_version_id, stop_id, name, lat, lon
			)
			VALUES (?, ?, ?, ?, ?, ?)
		`,
			"stop-row",
			version.ID,
			"rge:S1",
			"Arrêt A",
			49.0,
			6.0,
		).Error
	})

	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		if err := db.Exec(
			fmt.Sprintf("DROP SCHEMA %q CASCADE", schema),
		).Error; err != nil {
			t.Errorf("schema cleanup: %v", err)
		}
	}()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		15*time.Second,
	)
	defer cancel()

	for revision := int64(0); revision < 2; revision++ {
		start := make(chan struct{})
		results := make(chan error, 2)

		for i := 0; i < 2; i++ {
			author := fmt.Sprintf("admin-%d", i+1)

			position := Position{
				Lat: 49.1 + float64(i)*0.1,
				Lon: 6.1,
			}

			go func(
				author string,
				position Position,
				expected int64,
			) {
				<-start

				err := db.WithContext(ctx).Transaction(
					func(tx *gorm.DB) error {
						if err := tx.Exec(
							searchPath,
						).Error; err != nil {
							return err
						}

						repo := NewRepository(tx)

						_, err := repo.SaveStopPosition(
							ctx,
							network.ID,
							version.ID,
							"rge:S1",
							author,
							expected,
							position,
						)

						return err
					},
				)

				results <- err
			}(author, position, revision)
		}

		close(start)

		var successes int
		var conflicts int

		for i := 0; i < 2; i++ {
			err := <-results

			switch {
			case err == nil:
				successes++

			case errors.Is(err, ErrRevisionConflict):
				conflicts++

			default:
				t.Errorf("unexpected error: %v", err)
			}
		}

		if successes != 1 || conflicts != 1 {
			t.Fatalf(
				"revision %d: expected 1 success and 1 conflict, got %d and %d",
				revision,
				successes,
				conflicts,
			)
		}
	}

	t.Run("network_lock_blocks_writer", func(t *testing.T) {
		err := db.WithContext(ctx).Transaction(
			func(holder *gorm.DB) error {
				if err := holder.Exec(searchPath).Error; err != nil {
					return err
				}

				if err := LockNetworkForUpdate(
					ctx,
					holder,
					network.ID,
				); err != nil {
					return err
				}

				// Une deuxième connexion tente d'enregistrer
				// une correction sur le réseau verrouillé.
				writeErr := db.WithContext(ctx).Transaction(
					func(writer *gorm.DB) error {
						if err := writer.Exec(searchPath).Error; err != nil {
							return err
						}

						if err := writer.Exec(`
							SET LOCAL lock_timeout = '150ms'
						`).Error; err != nil {
							return err
						}

						_, err := NewRepository(writer).
							SaveStopPosition(
								ctx,
								network.ID,
								version.ID,
								"rge:S1",
								"admin-blocked",
								2,
								Position{
									Lat: 49.4,
									Lon: 6.4,
								},
							)

						return err
					},
				)

				if writeErr == nil {
					return errors.New(
						"writer must not bypass network lock",
					)
				}

				var sqlError interface {
					SQLState() string
				}

				if !errors.As(writeErr, &sqlError) ||
					sqlError.SQLState() != "55P03" {
					return fmt.Errorf(
						"expected PostgreSQL lock timeout, got %v",
						writeErr,
					)
				}

				return nil
			},
		)

		if err != nil {
			t.Fatal(err)
		}
	})

	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(searchPath).Error; err != nil {
			return err
		}

		var count int64

		if err := tx.Model(&models.ManualOverride{}).
			Count(&count).Error; err != nil {
			return err
		}

		if count != 2 {
			return fmt.Errorf(
				"expected exactly 2 revisions, got %d",
				count,
			)
		}

		return nil
	})

	if err != nil {
		t.Fatal(err)
	}

	t.Run("concurrent_reconciliation_application", func(t *testing.T) {
		testConcurrentReconciliation(
			t,
			db,
			searchPath,
			network.ID,
		)
	})
}
