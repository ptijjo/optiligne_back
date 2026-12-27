package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ptijjo/optiligne_back/internal/assignments"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	networkID := flag.String("network", "", "Target network ID")
	legacyID := flag.String("legacy", "", "Legacy feed version ID")
	targetID := flag.String("target", "", "Target feed version ID")
	actor := flag.String("actor", "", "Administrator ID")
	expected := flag.Int("expected", 0, "Expected assignment count")

	approved := flag.String(
		"approve-type-changes",
		"",
		"Comma-separated approved route IDs",
	)

	apply := flag.Bool(
		"apply",
		false,
		"Commit the migration instead of rolling it back",
	)

	flag.Parse()

	if *networkID == "" ||
		*legacyID == "" ||
		*targetID == "" ||
		*actor == "" ||
		*expected < 1 {
		return errors.New("missing required migration arguments")
	}

	dsn := os.Getenv(
		"OPTILIGNE_ASSIGNMENT_MIGRATION_DATABASE_URL",
	)

	if dsn == "" {
		return errors.New("migration database URL is required")
	}

	if err := validateLocalDSN(dsn); err != nil {
		return err
	}

	db, err := gorm.Open(
		postgres.Open(dsn),
		&gorm.Config{},
	)
	if err != nil {
		return errors.New("database connection failed")
	}

	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		60*time.Second,
	)
	defer cancel()

	var databaseName string

	if err := db.WithContext(ctx).
		Raw("SELECT current_database()").
		Scan(&databaseName).Error; err != nil {
		return err
	}

	if databaseName != "optiligne" {
		return errors.New("unexpected database")
	}

	var administratorCount int64

	if err := db.WithContext(ctx).
		Table("admin_users").
		Where("id = ?", *actor).
		Count(&administratorCount).Error; err != nil {
		return err
	}

	if administratorCount != 1 {
		return errors.New("administrator not found")
	}

	var approvedRoutes []string

	if strings.TrimSpace(*approved) != "" {
		for _, routeID := range strings.Split(*approved, ",") {
			approvedRoutes = append(
				approvedRoutes,
				strings.TrimSpace(routeID),
			)
		}
	}

	tx := db.WithContext(ctx).Begin()
	if tx.Error != nil {
		return tx.Error
	}

	defer tx.Rollback()

	repo := assignments.NewRepository(tx)

	result, err := repo.MigrateLegacyRGE(
		ctx,
		assignments.LegacyMigrationInput{
			NetworkID:           *networkID,
			LegacyVersionID:     *legacyID,
			TargetVersionID:     *targetID,
			RequestedBy:         *actor,
			ExpectedCount:       *expected,
			ApprovedTypeChanges: approvedRoutes,
		},
	)

	if err != nil {
		return err
	}

	if *apply {
		if err := tx.Commit().Error; err != nil {
			return err
		}

		fmt.Println("MODE: APPLIED")
	} else {
		if err := tx.Rollback().Error; err != nil {
			return err
		}

		fmt.Println("MODE: DRY-RUN (transaction rolled back)")
	}

	fmt.Printf("Network:          %s\n", *networkID)
	fmt.Printf("Legacy version:   %s\n", *legacyID)
	fmt.Printf("Target version:   %s\n", *targetID)
	fmt.Printf("Total:            %d\n", result.Total)
	fmt.Printf("Created:          %d\n", result.Created)
	fmt.Printf("Existing:         %d\n", result.Existing)
	fmt.Printf("Revoked:          %d\n", result.Revoked)

	return nil
}

func validateLocalDSN(dsn string) error {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return errors.New("invalid database URL")
	}

	isLocal := func(host string, port uint16) bool {
		return port == 5437 &&
			(host == "localhost" ||
				host == "127.0.0.1" ||
				host == "::1")
	}

	if cfg.Database != "optiligne" ||
		!isLocal(cfg.Host, cfg.Port) {
		return errors.New(
			"migration restricted to local optiligne database on port 5437",
		)
	}

	for _, fallback := range cfg.Fallbacks {
		if !isLocal(fallback.Host, fallback.Port) {
			return errors.New("remote database fallback forbidden")
		}
	}

	return nil
}
