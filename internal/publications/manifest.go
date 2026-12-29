package publications

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"

	"github.com/ptijjo/optiligne_back/internal/overrides"
	"gorm.io/gorm"
)

const PreparationAlgorithmVersion = "v2"

var ErrPreparationSnapshotMismatch = errors.New(
	"preparation snapshot mismatch",
)

type AssignmentRevision struct {
	ID         string `json:"id"`
	RouteID    string `json:"routeId"`
	OperatorID string `json:"operatorId"`
	DepotID    string `json:"depotId"`
	Revision   int64  `json:"revision"`
}

type PreparationManifest struct {
	AlgorithmVersion string `json:"algorithmVersion"`
	NetworkID        string `json:"networkId"`
	SourceVersionID  string `json:"sourceVersionId"`
	SourceChecksum   string `json:"sourceChecksum"`

	DistancePolicy DistancePolicy `json:"distancePolicy"`

	Assignments []AssignmentRevision                      `json:"assignments"`
	Corrections []overrides.PublicationCorrectionRevision `json:"corrections"`
}

func (m PreparationManifest) Fingerprint() (string, error) {
	encoded, err := json.Marshal(m)

	if err != nil {
		return "", err
	}

	digest := sha256.Sum256(encoded)

	return hex.EncodeToString(digest[:]), nil
}

func snapshotPreparation(
	tx *gorm.DB,
	report *PreflightReport,
) error {
	if !report.ReadyForPreparation {
		return ErrPreparationSnapshotMismatch
	}

	manifest := PreparationManifest{
		AlgorithmVersion: PreparationAlgorithmVersion,
		NetworkID:        report.Source.NetworkID,
		SourceVersionID:  report.Source.VersionID,
		SourceChecksum:   report.Source.Checksum,
		DistancePolicy:   report.DistancePolicy,
		Assignments:      make([]AssignmentRevision, 0),
		Corrections: append(
			make([]overrides.PublicationCorrectionRevision, 0),
			report.Corrections.Revisions...,
		),
	}

	if err := tx.Raw(`
        SELECT
            id, route_id, operator_id, depot_id, revision
        FROM network_route_assignments
        WHERE network_id = ?
          AND revoked_at IS NULL
        ORDER BY id
    `, manifest.NetworkID).
		Scan(&manifest.Assignments).Error; err != nil {
		return err
	}

	if int64(len(manifest.Assignments)) != report.Stats.Assignments ||
		int64(len(manifest.Corrections)) != report.Corrections.Total {
		return ErrPreparationSnapshotMismatch
	}

	sort.Slice(manifest.Assignments, func(i, j int) bool {
		return manifest.Assignments[i].ID < manifest.Assignments[j].ID
	})

	sort.Slice(manifest.Corrections, func(i, j int) bool {
		return manifest.Corrections[i].OverrideID <
			manifest.Corrections[j].OverrideID
	})

	fingerprint, err := manifest.Fingerprint()

	if err != nil {
		return err
	}

	report.PreparationManifest = &manifest
	report.PreparationFingerprint = fingerprint

	return nil
}
