package models_test

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestNetworkRouteAssignmentMigration(t *testing.T) {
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

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	schema := "assignments_" + id.New()

	if err := tx.Exec(
		fmt.Sprintf("CREATE SCHEMA %q", schema),
	).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.Exec(
		fmt.Sprintf("SET LOCAL search_path TO %q", schema),
	).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.AutoMigrate(
		&models.Network{},
		&models.Operator{},
		&models.Depot{},
	); err != nil {
		t.Fatal(err)
	}

	// La migration doit être rejouable.
	for i := 0; i < 2; i++ {
		if err := models.MigrateNetworkRouteAssignments(tx); err != nil {
			t.Fatal(err)
		}
	}

	fixtures := []any{
		&models.Network{
			ID:       "network-rge",
			Code:     "rge",
			Name:     "Grand Est",
			Timezone: "Europe/Paris",
			Enabled:  true,
		},
		&models.Network{
			ID:       "network-casas",
			Code:     "casas",
			Name:     "CASAS",
			Timezone: "Europe/Paris",
			Enabled:  true,
		},
		&models.Operator{
			ID:   "operator-1",
			Code: "operator1",
			Name: "Transporteur 1",
		},
		&models.Operator{
			ID:   "operator-2",
			Code: "operator2",
			Name: "Transporteur 2",
		},
		&models.Depot{
			ID:         "depot-1",
			OperatorID: "operator-1",
			Code:       "depot1",
			Name:       "Depot 1",
		},
		&models.Depot{
			ID:         "depot-2",
			OperatorID: "operator-1",
			Code:       "depot2",
			Name:       "Depot 2",
		},
		&models.Depot{
			ID:         "depot-3",
			OperatorID: "operator-2",
			Code:       "depot3",
			Name:       "Depot 3",
		},
	}

	for _, fixture := range fixtures {
		if err := tx.Create(fixture).Error; err != nil {
			t.Fatal(err)
		}
	}

	insert := func(
		db *gorm.DB,
		networkID string,
		routeID string,
		operatorID string,
		depotID string,
		createdBy string,
	) error {
		return db.Exec(`
			INSERT INTO network_route_assignments (
				id,
				network_id,
				route_id,
				operator_id,
				depot_id,
				created_by
			)
			VALUES (?, ?, ?, ?, ?, ?)
		`,
			id.New(),
			networkID,
			routeID,
			operatorID,
			depotID,
			createdBy,
		).Error
	}

	t.Run("create_assignment", func(t *testing.T) {
		err := insert(
			tx,
			"network-rge",
			"rge:R1",
			"operator-1",
			"depot-1",
			"admin-1",
		)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("allow_multiple_depots", func(t *testing.T) {
		err := insert(
			tx,
			"network-rge",
			"rge:R1",
			"operator-1",
			"depot-2",
			"admin-1",
		)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("allow_multiple_operators", func(t *testing.T) {
		err := insert(
			tx,
			"network-rge",
			"rge:R1",
			"operator-2",
			"depot-3",
			"admin-1",
		)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("isolate_networks", func(t *testing.T) {
		err := insert(
			tx,
			"network-casas",
			"rge:R1",
			"operator-1",
			"depot-1",
			"admin-1",
		)
		if err != nil {
			t.Fatal(err)
		}
	})

	tests := []struct {
		name       string
		networkID  string
		routeID    string
		operatorID string
		depotID    string
		createdBy  string
		sqlState   string
	}{
		{
			"reject_duplicate",
			"network-rge", "rge:R1",
			"operator-1", "depot-1",
			"admin-1", "23505",
		},
		{
			"reject_unknown_network",
			"unknown", "rge:R2",
			"operator-1", "depot-1",
			"admin-1", "23503",
		},
		{
			"reject_unknown_operator",
			"network-rge", "rge:R2",
			"unknown", "depot-1",
			"admin-1", "23503",
		},
		{
			"reject_unknown_depot",
			"network-rge", "rge:R2",
			"operator-1", "unknown",
			"admin-1", "23503",
		},
		{
			"reject_wrong_operator",
			"network-rge", "rge:R2",
			"operator-1", "depot-3",
			"admin-1", "23503",
		},
		{
			"reject_empty_route",
			"network-rge", "   ",
			"operator-1", "depot-1",
			"admin-1", "23514",
		},
		{
			"reject_empty_author",
			"network-rge", "rge:R2",
			"operator-1", "depot-1",
			"   ", "23514",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Transaction imbriquée : une violation
			// SQL ne doit pas invalider les autres tests.
			err := tx.Transaction(func(sub *gorm.DB) error {
				return insert(
					sub,
					tc.networkID,
					tc.routeID,
					tc.operatorID,
					tc.depotID,
					tc.createdBy,
				)
			})

			if err == nil {
				t.Fatal("expected constraint violation")
			}

			var pgErr interface {
				SQLState() string
			}

			if !errors.As(err, &pgErr) {
				t.Fatalf("unexpected error: %v", err)
			}

			if pgErr.SQLState() != tc.sqlState {
				t.Fatalf(
					"expected SQLSTATE %s, got %s",
					tc.sqlState,
					pgErr.SQLState(),
				)
			}
		})
	}

	t.Run("preserve_valid_assignments", func(t *testing.T) {
		var count int64

		if err := tx.Table("network_route_assignments").
			Count(&count).Error; err != nil {
			t.Fatal(err)
		}

		if count != 4 {
			t.Fatalf("expected 4 assignments, got %d", count)
		}
	})
}
