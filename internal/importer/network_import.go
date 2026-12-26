package importer

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ptijjo/optiligne_back/internal/gtfs"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type NetworkImportResult struct {
	VersionID string
	Created   bool
}

// ImportNetwork importe un GTFS dans une version inactive.
// Le dossier source doit rester stable pendant l'import.
func ImportNetwork(
	ctx context.Context,
	db *gorm.DB,
	networkID string,
	gtfsDir string,
) (NetworkImportResult, error) {
	var result NetworkImportResult

	if strings.TrimSpace(networkID) == "" {
		return result, fmt.Errorf("import: network ID is required")
	}

	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var network models.Network

		// Sérialiser les imports concernant le même réseau.
		if err := tx.Clauses(
			clause.Locking{Strength: "UPDATE"},
		).First(
			&network,
			"id = ?",
			networkID,
		).Error; err != nil {
			return err
		}

		if !network.Enabled {
			return fmt.Errorf(
				"import: network %s is disabled",
				network.Code,
			)
		}

		if strings.TrimSpace(network.Code) == "" ||
			strings.Contains(network.Code, ":") {
			return fmt.Errorf("import: invalid network code")
		}

		checksum, err := gtfs.ChecksumDir(gtfsDir)
		if err != nil {
			return err
		}

		// Recherche strictement limitée au réseau.
		var existing models.FeedVersion

		err = tx.Where(
			"network_id = ? AND checksum = ?",
			network.ID,
			checksum,
		).First(&existing).Error

		if err == nil {
			result = NetworkImportResult{
				VersionID: existing.ID,
				Created:   false,
			}

			return nil
		}

		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		// Charger les données sans conserver les shapes en mémoire.
		feed, err := gtfs.ParseDirWithoutShapes(gtfsDir)
		if err != nil {
			return err
		}

		// Conserver la stratégie actuelle d'identifiants préfixés.
		gtfs.PrefixFeed(network.Code, feed)

		version := models.FeedVersion{
			ID:          id.New(),
			NetworkID:   &network.ID,
			Checksum:    checksum,
			Publisher:   feed.Publisher,
			FeedVersion: trimVersion(feed.Version),
			StartDate:   feed.StartDate,
			EndDate:     feed.EndDate,
			Active:      false,
		}

		if err := tx.Create(&version).Error; err != nil {
			return err
		}

		// Lignes, trajets, arrêts, horaires et calendriers.
		if err := persistFeed(tx, version.ID, feed); err != nil {
			return err
		}

		// Importer tous les tracés du réseau.
		if err := persistShapesPrefixed(
			tx,
			version.ID,
			network.Code,
			filepath.Join(gtfsDir, "shapes.txt"),
			nil,
		); err != nil {
			return err
		}

		// Précalculer la position des arrêts sur les tracés.
		if err := computeFracs(tx, version.ID); err != nil {
			return err
		}

		// Vérifier que la source n'a pas changé durant l'import.
		finalChecksum, err := gtfs.ChecksumDir(gtfsDir)
		if err != nil {
			return err
		}

		if checksum != finalChecksum {
			return fmt.Errorf(
				"import: GTFS source changed during import",
			)
		}

		result = NetworkImportResult{
			VersionID: version.ID,
			Created:   true,
		}

		return nil
	})

	if err != nil {
		return NetworkImportResult{}, err
	}

	return result, nil
}
