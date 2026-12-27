package importer

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/database"
	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
)

func ImportNetworkByCode(
	ctx context.Context,
	db *gorm.DB,
	networkCode string,
	sourceDir string,
) (NetworkImportResult, error) {
	networkCode = strings.ToLower(
		strings.TrimSpace(networkCode),
	)

	if networkCode == "" {
		return NetworkImportResult{}, fmt.Errorf("network code is required")
	}

	if strings.TrimSpace(sourceDir) == "" {
		return NetworkImportResult{}, fmt.Errorf("GTFS source is required")
	}

	var network models.Network

	if err := db.WithContext(ctx).
		Where("code = ?", networkCode).
		First(&network).Error; err != nil {
		return NetworkImportResult{}, fmt.Errorf(
			"network %s: %w",
			networkCode,
			err,
		)
	}

	return ImportNetwork(ctx, db, network.ID, sourceDir)
}

func RunNetwork(networkCode, sourceDir string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	db, err := database.Connect(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()

	result, err := ImportNetworkByCode(
		context.Background(),
		db,
		networkCode,
		sourceDir,
	)
	if err != nil {
		return err
	}

	log.Printf(
		"network=%s version=%s created=%t",
		networkCode,
		result.VersionID,
		result.Created,
	)

	return nil
}