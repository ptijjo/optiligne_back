package importer

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestImportNetwork_Versioning(t *testing.T) {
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
		t.Fatalf("refusing to test on database %q", databaseName)
	}

	// PostGIS est installé dans public. On vérifie que ce
	// schéma ne contient pas de tables applicatives.
	var publicTables int64

	if err := db.Raw(`
		SELECT COUNT(*)
		FROM pg_tables
		WHERE schemaname = 'public'
		  AND tablename <> 'spatial_ref_sys'
	`).Scan(&publicTables).Error; err != nil {
		t.Fatal(err)
	}

	if publicTables != 0 {
		t.Fatal("expected an isolated test database")
	}

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	schema := fmt.Sprintf(
		"network_import_%d",
		time.Now().UnixNano(),
	)

	if err := tx.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.Exec(
		"SET LOCAL search_path TO " + schema + ", public",
	).Error; err != nil {
		t.Fatal(err)
	}

	if err := models.AutoMigrate(tx); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	rge := models.Network{
		ID:       "network-rge",
		Code:     "rge",
		Name:     "Grand Est",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	casas := models.Network{
		ID:       "network-casas",
		Code:     "casas",
		Name:     "CASAS",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	for _, network := range []models.Network{rge, casas} {
		if err := tx.Create(&network).Error; err != nil {
			t.Fatal(err)
		}
	}

	legacy := models.FeedVersion{
		ID:       "legacy-feed",
		Checksum: "legacy-checksum",
		Active:   true,
	}

	if err := tx.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}

	fixture := filepath.Join("..", "..", "test", "fixtures", "gtfs")
	dir := t.TempDir()

	copyTree(t, fixture, dir)

	// 1. Premier import.
	first, err := ImportNetworkByCode(ctx, tx, "rge", dir)
	if err != nil {
		t.Fatal(err)
	}

	if !first.Created || first.VersionID == "" {
		t.Fatal("expected a new feed version")
	}

	var version models.FeedVersion

	if err := tx.First(
		&version,
		"id = ?",
		first.VersionID,
	).Error; err != nil {
		t.Fatal(err)
	}

	if version.Active {
		t.Fatal("import must not activate a version")
	}

	if version.NetworkID == nil || *version.NetworkID != rge.ID {
		t.Fatal("incorrect network association")
	}

	// L'importer historique doit être désactivé
	// lorsqu'au moins un réseau possède une version.
	_, err = Import(
		ctx,
		tx,
		filepath.Join(t.TempDir(), "missing-gtfs"),
		filepath.Join(t.TempDir(), "missing-perimeters"),
	)

	if err != nil {
		t.Fatalf("legacy import should be disabled: %v", err)
	}

	// Vérifier que les données ont réellement été importées.
	var routeCount int64

	if err := tx.Model(&models.Route{}).
		Where("feed_version_id = ?", first.VersionID).
		Count(&routeCount).Error; err != nil {
		t.Fatal(err)
	}

	if routeCount != 3 {
		t.Fatalf("expected 3 routes, got %d", routeCount)
	}

	var shapeCount int64

	if err := tx.Model(&models.Shape{}).
		Where("feed_version_id = ?", first.VersionID).
		Count(&shapeCount).Error; err != nil {
		t.Fatal(err)
	}

	if shapeCount == 0 {
		t.Fatal("expected imported shapes")
	}

	// 2. Simuler une correction manuelle.
	result := tx.Model(&models.Stop{}).
		Where(
			"feed_version_id = ? AND stop_id = ?",
			first.VersionID,
			"rge:S1",
		).
		Update("name", "Arret corrige manuellement")

	if result.Error != nil {
		t.Fatal(result.Error)
	}

	if result.RowsAffected != 1 {
		t.Fatal("expected one corrected stop")
	}

	// 3. Réimport identique : aucune nouvelle version.
	duplicate, err := ImportNetwork(ctx, tx, rge.ID, dir)
	if err != nil {
		t.Fatal(err)
	}

	if duplicate.Created || duplicate.VersionID != first.VersionID {
		t.Fatal("identical import must reuse existing version")
	}

	// 4. Même contenu dans un autre réseau.
	other, err := ImportNetwork(ctx, tx, casas.ID, dir)
	if err != nil {
		t.Fatal(err)
	}

	if !other.Created || other.VersionID == first.VersionID {
		t.Fatal("networks must have independent versions")
	}

	// 5. Modifier le contenu sans changer feed_info.txt.
	stopsPath := filepath.Join(dir, "stops.txt")

	content, err := os.ReadFile(stopsPath)
	if err != nil {
		t.Fatal(err)
	}

	updated := bytes.Replace(
		content,
		[]byte("Arret A"),
		[]byte("Arret A modifie"),
		1,
	)

	if bytes.Equal(content, updated) {
		t.Fatal("fixture was not modified")
	}

	if err := os.WriteFile(stopsPath, updated, 0600); err != nil {
		t.Fatal(err)
	}

	second, err := ImportNetwork(ctx, tx, rge.ID, dir)
	if err != nil {
		t.Fatal(err)
	}

	if !second.Created || second.VersionID == first.VersionID {
		t.Fatal("modified content must create a new version")
	}

	// 6. La correction de l'ancienne version reste présente.
	var originalStop models.Stop

	if err := tx.Where(
		"feed_version_id = ? AND stop_id = ?",
		first.VersionID,
		"rge:S1",
	).First(&originalStop).Error; err != nil {
		t.Fatal(err)
	}

	if originalStop.Name != "Arret corrige manuellement" {
		t.Fatal("manual correction was overwritten")
	}

	// 7. Le feed historique reste actif.
	if err := tx.First(
		&legacy,
		"id = ?",
		legacy.ID,
	).Error; err != nil {
		t.Fatal(err)
	}

	if !legacy.Active {
		t.Fatal("legacy feed must remain active")
	}

	// 8. Provoquer une erreur lors du prochain import.
	if err := tx.Exec(`
		ALTER TABLE stops
		ADD CONSTRAINT test_reject_new_stops
		CHECK (false) NOT VALID
	`).Error; err != nil {
		t.Fatal(err)
	}

	updated = bytes.Replace(
		updated,
		[]byte("Arret A modifie"),
		[]byte("Arret A erreur"),
		1,
	)

	if err := os.WriteFile(stopsPath, updated, 0600); err != nil {
		t.Fatal(err)
	}

	var before int64

	if err := tx.Model(&models.FeedVersion{}).
		Count(&before).Error; err != nil {
		t.Fatal(err)
	}

	failed, err := ImportNetwork(ctx, tx, rge.ID, dir)
	if err == nil {
		t.Fatal("expected import failure")
	}

	if failed.Created || failed.VersionID != "" {
		t.Fatal("failed import must not return a version")
	}

	var after int64

	if err := tx.Model(&models.FeedVersion{}).
		Count(&after).Error; err != nil {
		t.Fatal(err)
	}

	if before != after {
		t.Fatal("failed import must rollback the new version")
	}
}
