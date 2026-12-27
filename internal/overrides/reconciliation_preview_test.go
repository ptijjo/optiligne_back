package overrides

import (
	"context"
	"errors"
	"testing"

	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
)

func testReconciliationPreview(
	t *testing.T,
	tx *gorm.DB,
	repo *Repository,
	networkID string,
	baseVersionID string,
	otherNetworkID string,
) {
	t.Helper()

	ctx := context.Background()

	targetVersionID := "version-rge-preview"
	otherVersionID := "version-casas-preview"

	createVersion := func(versionID, ownerID string) {
		t.Helper()

		version := models.FeedVersion{
			ID:        versionID,
			NetworkID: &ownerID,
			Checksum:  "checksum-" + versionID,
			Active:    false,
		}

		if err := tx.Create(&version).Error; err != nil {
			t.Fatal(err)
		}
	}

	createStop := func(
		versionID string,
		stopID string,
		position Position,
	) {
		t.Helper()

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
			versionID,
			stopID,
			stopID,
			position.Lat,
			position.Lon,
		).Error

		if err != nil {
			t.Fatal(err)
		}
	}

	saveCorrection := func(
		ownerID string,
		versionID string,
		stopID string,
		desired Position,
	) {
		t.Helper()

		_, err := repo.SaveStopPosition(
			ctx,
			ownerID,
			versionID,
			stopID,
			"admin-preview",
			0,
			desired,
		)

		if err != nil {
			t.Fatal(err)
		}
	}

	base := Position{Lat: 49, Lon: 6}
	desired := Position{Lat: 49.1, Lon: 6.1}
	changed := Position{Lat: 49.3, Lon: 6.3}

	createVersion(targetVersionID, networkID)
	createVersion(otherVersionID, otherNetworkID)

	// S1 possède déjà deux révisions dans le test existant.
	// La dernière correction est 49.2 / 6.2.
	createStop(targetVersionID, "rge:S1", base)

	// S2 : correction intégrée par l'organisateur.
	createStop(baseVersionID, "rge:S2", base)
	createStop(targetVersionID, "rge:S2", desired)
	saveCorrection(networkID, baseVersionID, "rge:S2", desired)

	// S3 : modification concurrente.
	createStop(baseVersionID, "rge:S3", base)
	createStop(targetVersionID, "rge:S3", changed)
	saveCorrection(networkID, baseVersionID, "rge:S3", desired)

	// S4 : arrêt supprimé dans la nouvelle version.
	createStop(baseVersionID, "rge:S4", base)
	saveCorrection(networkID, baseVersionID, "rge:S4", desired)

	// S5 : correction revenue à la position officielle.
	createStop(baseVersionID, "rge:S5", base)
	createStop(targetVersionID, "rge:S5", changed)
	saveCorrection(networkID, baseVersionID, "rge:S5", base)

	// Un nouvel arrêt sans correction ne doit pas figurer
	// dans le rapport.
	createStop(targetVersionID, "rge:S6", base)

	t.Run("empty_network", func(t *testing.T) {
		report, err := repo.PreviewStopPositions(
			ctx,
			otherNetworkID,
			otherVersionID,
		)

		if err != nil {
			t.Fatal(err)
		}

		if report.Total != 0 || len(report.Items) != 0 {
			t.Fatal("expected empty report")
		}
	})

	// Collision volontaire d'identifiant pour vérifier
	// l'isolation réelle entre les réseaux.
	createStop(
		otherVersionID,
		"rge:S1",
		Position{Lat: 48, Lon: 5},
	)

	saveCorrection(
		otherNetworkID,
		otherVersionID,
		"rge:S1",
		Position{Lat: 48.5, Lon: 5.5},
	)

	var beforeCount int64

	if err := tx.Model(&models.ManualOverride{}).
		Count(&beforeCount).Error; err != nil {
		t.Fatal(err)
	}

	t.Run("classify_all_corrections", func(t *testing.T) {
		report, err := repo.PreviewStopPositions(
			ctx,
			networkID,
			targetVersionID,
		)

		if err != nil {
			t.Fatal(err)
		}

		if report.Total != 5 {
			t.Fatalf("expected 5 corrections, got %d", report.Total)
		}

		if report.NetworkID != networkID ||
			report.TargetVersionID != targetVersionID {
			t.Fatal("unexpected report scope")
		}

		expected := map[string]ReconciliationStatus{
			"rge:S1": ReconciliationPreserved,
			"rge:S2": ReconciliationIntegrated,
			"rge:S3": ReconciliationConflict,
			"rge:S4": ReconciliationOrphaned,
			"rge:S5": ReconciliationNoCorrection,
		}

		seen := make(map[string]bool)

		for _, item := range report.Items {
			status, ok := expected[item.StopID]

			if !ok {
				t.Fatalf("unexpected stop: %s", item.StopID)
			}

			if seen[item.StopID] {
				t.Fatalf("duplicate stop: %s", item.StopID)
			}

			seen[item.StopID] = true

			if item.Decision.Status != status {
				t.Fatalf(
					"stop %s: expected %s, got %s",
					item.StopID,
					status,
					item.Decision.Status,
				)
			}

			if item.StopID == "rge:S1" {
				if item.Revision != 2 {
					t.Fatal("latest revision must be selected")
				}

				want := Position{Lat: 49.2, Lon: 6.2}

				if item.Desired != want ||
					item.Decision.Effective == nil ||
					*item.Decision.Effective != want {
					t.Fatal("latest correction must be preserved")
				}
			}

			if status == ReconciliationConflict ||
				status == ReconciliationOrphaned {
				if item.Decision.Effective != nil {
					t.Fatal("must not resolve automatically")
				}
			}

			if status == ReconciliationOrphaned &&
				item.Incoming != nil {
				t.Fatal("removed stop must have no incoming position")
			}
		}

		for _, status := range expected {
			if report.Counts[status] != 1 {
				t.Fatalf(
					"expected one %s, got %d",
					status,
					report.Counts[status],
				)
			}
		}
	})

	t.Run("reject_wrong_network", func(t *testing.T) {
		_, err := repo.PreviewStopPositions(
			ctx,
			otherNetworkID,
			targetVersionID,
		)

		if !errors.Is(err, ErrReconciliationVersionNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("reject_unknown_version", func(t *testing.T) {
		_, err := repo.PreviewStopPositions(
			ctx,
			networkID,
			"unknown-version",
		)

		if !errors.Is(err, ErrReconciliationVersionNotFound) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("preserve_official_data_and_history", func(t *testing.T) {
		var official Position

		err := tx.Table("stops").
			Select("lat, lon").
			Where("feed_version_id = ?", targetVersionID).
			Where("stop_id = ?", "rge:S1").
			Take(&official).Error

		if err != nil {
			t.Fatal(err)
		}

		if official != base {
			t.Fatal("target official position must remain unchanged")
		}

		var afterCount int64

		if err := tx.Model(&models.ManualOverride{}).
			Count(&afterCount).Error; err != nil {
			t.Fatal(err)
		}

		if afterCount != beforeCount {
			t.Fatal("preview must not create or delete revisions")
		}
	})

	t.Run("persist_reconciliation", func(t *testing.T) {
		testPersistReconciliation(
			t,
			tx,
			repo,
			networkID,
			baseVersionID,
			targetVersionID,
			otherNetworkID,
		)
	})
}

func TestDecodeStoredPosition(t *testing.T) {
	t.Run("valid_zero_coordinates", func(t *testing.T) {
		position, err := decodeStoredPosition(
			`{"lat":0,"lon":0}`,
		)

		if err != nil {
			t.Fatal(err)
		}

		if position != (Position{Lat: 0, Lon: 0}) {
			t.Fatal("unexpected position")
		}
	})

	cases := []struct {
		name  string
		value string
	}{
		{
			name:  "missing_latitude",
			value: `{"lon":6}`,
		},
		{
			name:  "missing_longitude",
			value: `{"lat":49}`,
		},
		{
			name:  "null_coordinate",
			value: `{"lat":null,"lon":6}`,
		},
		{
			name:  "invalid_json",
			value: `invalid`,
		},
		{
			name:  "outside_valid_range",
			value: `{"lat":100,"lon":6}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeStoredPosition(tc.value)

			if !errors.Is(err, ErrInvalidReconciliation) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
