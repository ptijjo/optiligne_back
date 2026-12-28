package networks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/importer"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"github.com/ptijjo/optiligne_back/internal/publications"
)

// A prepared (inactive) effective publication is a sealed historical snapshot,
// not an official draft. Editor privileges must not enable draft operations
// against the effective version. Test the real HTTP routes against Postgres.
func TestEffectivePublicationReadOnlyAPIIntegration(t *testing.T) {
	tx := openNetworkImportWorkflowDB(t)
	ctx := context.Background()
	const networkID = "readonly-network"
	const editor = "readonly-editor"
	const publisher = "readonly-publisher"
	const operatorID = "readonly-operator"
	const routeID = "rge:R1"

	create := func(value any) {
		t.Helper()
		if err := tx.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	create(&models.Network{ID: networkID, Code: "rge", Name: "Read-only", Timezone: "Europe/Paris", Enabled: true})
	create(&models.AdminUser{ID: editor, Email: "editor@example.invalid", OperatorCode: "operator", DepotCode: "one"})
	create(&models.AdminUser{ID: publisher, Email: "publisher@example.invalid", OperatorCode: "operator", DepotCode: "one"})
	create(&models.Operator{ID: operatorID, Code: "operator", Name: "Operator"})
	for i, code := range []string{"one", "two", "three"} {
		create(&models.Depot{ID: fmt.Sprintf("readonly-depot-%d", i+1), Code: code, OperatorID: operatorID, Name: code})
	}
	if err := tx.Exec("INSERT INTO network_editor_grants (admin_user_id, network_id) VALUES (?, ?)", editor, networkID).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec("INSERT INTO publication_superadmins (admin_user_id) VALUES (?)", publisher).Error; err != nil {
		t.Fatal(err)
	}

	result, err := importer.ImportNetwork(ctx, tx, networkID, writePublicationWorkflowGTFS(t, "V1", 6.7, 8))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Created || result.VersionID == "" {
		t.Fatalf("expected a new official source: %+v", result)
	}
	officialID := result.VersionID

	assignmentRepo := assignments.NewRepository(tx)
	addAssignment := func(depotID string) *models.NetworkRouteAssignment {
		t.Helper()
		out, err := assignmentRepo.Create(ctx, assignments.CreateInput{
			NetworkID: networkID, VersionID: officialID, RouteID: routeID,
			OperatorID: operatorID, DepotID: depotID, CreatedBy: editor,
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	addAssignment("readonly-depot-1")
	second := addAssignment("readonly-depot-2")
	revoked, err := assignmentRepo.Revoke(ctx, networkID, second.ID, editor, "Fixture revocation", second.Revision)
	if err != nil {
		t.Fatal(err)
	}

	var source models.FeedVersion
	if err := tx.Where("id = ?", officialID).Take(&source).Error; err != nil {
		t.Fatal(err)
	}
	publicationRepo := publications.NewRepository(tx)
	if _, err := publicationRepo.ReviewSource(ctx, publications.SourceReviewInput{
		NetworkID: networkID, VersionID: officialID, ExpectedChecksum: source.Checksum,
		Status: models.FeedSourceApproved, ReviewedBy: publisher, Reason: "Synthetic approved test source",
	}); err != nil {
		t.Fatal(err)
	}
	preflight, err := publicationRepo.Preflight(ctx, networkID, officialID)
	if err != nil {
		t.Fatal(err)
	}
	if !preflight.ReadyForPreparation {
		t.Fatalf("fixture preflight blocked: %+v", preflight.Blockers)
	}
	build, err := publicationRepo.BuildPublication(ctx, publications.BuildInput{
		NetworkID: networkID, SourceVersionID: officialID,
		ExpectedFingerprint: preflight.PreparationFingerprint, RequestedBy: publisher,
	}, publications.DefaultDistancePolicy())
	if err != nil {
		t.Fatal(err)
	}
	effectiveID := build.EffectiveVersionID
	var sealed bool
	if err := tx.Raw(`
		SELECT count(*) = 1 FROM feed_versions
		WHERE id = ? AND network_id = ? AND kind = 'effective'
		  AND NOT active AND sealed_at IS NOT NULL
	`, effectiveID, networkID).Scan(&sealed).Error; err != nil || !sealed {
		t.Fatalf("expected sealed inactive effective release: sealed=%v err=%v", sealed, err)
	}

	const secret = "readonly-fixture-access-secret-for-tests"
	authSvc, err := auth.NewService(auth.NewRepository(tx), &config.Config{
		JWTAccessSecret: secret, JWTRefreshSecret: "readonly-fixture-refresh-secret-for-tests",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{
		Sub: editor, Typ: "access", JTI: "readonly-fixture-token",
		OperatorCode: "operator", DepotCode: "one", Iat: now, Exp: now + 900,
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewHandler(NewRepository(tx), authSvc).WithVersionCatalog(NewVersionCatalog(tx)).RegisterRoutes(router)

	request := func(method, versionID, suffix, body string) *httptest.ResponseRecorder {
		path := "/admin/networks/" + networkID + "/versions/" + versionID + suffix
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	checkStatus := func(t *testing.T, rec *httptest.ResponseRecorder, want int) {
		t.Helper()
		if rec.Code != want {
			t.Errorf("expected HTTP %d, got %d: %s", want, rec.Code, rec.Body.String())
		}
	}
	loadCircuit := func(t *testing.T, versionID string) VersionCircuit {
		t.Helper()
		rec := request(http.MethodGet, versionID, "/circuit?route_id=rge:R1&trip_id=rge:T1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("circuit request: %d %s", rec.Code, rec.Body.String())
		}
		var envelope struct {
			Data VersionCircuit `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Data.Active || len(envelope.Data.Stops) != 2 {
			t.Fatalf("invalid inactive circuit fixture: %+v", envelope.Data)
		}
		return envelope.Data
	}
	isolate := func(t *testing.T, name string) {
		t.Helper()
		if err := tx.SavePoint(name).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := tx.RollbackTo(name).Error; err != nil {
				t.Error(err)
			}
		})
	}

	t.Run("server_exposes_official_and_effective_kinds", func(t *testing.T) {
		versions, err := NewRepository(tx).Versions(ctx, networkID)
		if err != nil {
			t.Fatal(err)
		}
		kinds := make(map[string]models.FeedVersionKind)
		for _, version := range versions {
			kinds[version.ID] = version.Kind
		}
		if kinds[officialID] != models.FeedVersionOfficial || kinds[effectiveID] != models.FeedVersionEffective {
			t.Fatalf("unexpected kind metadata: %+v", kinds)
		}
		if loadCircuit(t, officialID).Kind != models.FeedVersionOfficial ||
			loadCircuit(t, effectiveID).Kind != models.FeedVersionEffective {
			t.Fatal("circuit kind must distinguish source and publication")
		}
	})

	t.Run("official_editable_effective_readonly", func(t *testing.T) {
		for _, stop := range loadCircuit(t, officialID).Stops {
			if !stop.CanEdit {
				t.Fatalf("official source must remain editable: %+v", stop)
			}
		}
		for _, stop := range loadCircuit(t, effectiveID).Stops {
			if stop.CanEdit {
				t.Errorf("effective stop must not be editable: %+v", stop)
			}
		}
	})

	const correction = `{"routeId":"rge:R1","tripId":"rge:T1","stopId":"rge:S1","lat":49,"lng":6.7021,"expectedRevision":0}`
	const assignment = `{"routeId":"rge:R1","operatorId":"readonly-operator","depotId":"readonly-depot-3"}`
	restore := fmt.Sprintf(`{"expectedRevision":%d,"reason":"Fixture restore"}`, revoked.Revision)
	tests := []struct {
		name, method, suffix, body, table string
		officialStatus                    int
	}{
		{"stop_correction", http.MethodPatch, "/circuit/stops/position", correction, "manual_overrides", http.StatusOK},
		{"assignment_creation", http.MethodPost, "/assignments", assignment, "network_route_assignments", http.StatusCreated},
		{"assignment_restore", http.MethodPost, "/assignments/" + revoked.ID + "/restore", restore, "network_route_assignments", http.StatusOK},
		{"reconciliation_generation", http.MethodPost, "/reconciliations", "", "gtfs_reconciliation_runs", http.StatusCreated},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t, fmt.Sprintf("readonly_%d", i))
			// Compare actual persisted state, not just the error response.
			snapshot := func() string {
				t.Helper()
				var value string
				query := "SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY r.id), '[]'::jsonb)::text FROM " + tc.table + " r WHERE network_id = ?"
				if err := tx.Raw(query, networkID).Scan(&value).Error; err != nil {
					t.Fatal(err)
				}
				return value
			}
			before := snapshot()
			checkStatus(t, request(tc.method, effectiveID, tc.suffix, tc.body), http.StatusConflict)
			if snapshot() != before {
				t.Error("effective version command modified the network draft state")
			}
			// Even on RED, reset the attempted write before the positive control.
			if err := tx.RollbackTo(fmt.Sprintf("readonly_%d", i)).Error; err != nil {
				t.Fatal(err)
			}
			rec := request(tc.method, officialID, tc.suffix, tc.body)
			checkStatus(t, rec, tc.officialStatus)
			if snapshot() == before {
				t.Error("official version positive control did not modify draft state")
			}
		})
	}

	t.Run("direct_correction_repository_refuses_effective", func(t *testing.T) {
		isolate(t, "readonly_direct_correction")
		correction, err := overrides.NewRepository(tx).SaveStopPosition(
			ctx, networkID, effectiveID, "rge:S1", editor, 0,
			overrides.Position{Lat: 49, Lon: 6.7021},
		)
		if correction != nil || !errors.Is(err, models.ErrFeedVersionReadOnly) {
			t.Fatalf("direct write should be blocked: %+v / %v", correction, err)
		}
		var count int64
		if err := tx.Model(&models.ManualOverride{}).Where("network_id = ?", networkID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("unexpected persisted corrections: count=%d err=%v", count, err)
		}
	})

	t.Run("previous_effective_reconciliation_cannot_be_mutated", func(t *testing.T) {
		isolate(t, "readonly_previous_report")
		// Simulate a report persisted before the fix. Reading it may be useful
		// for diagnosis, but decisions and applications must now fail closed.
		run := models.GTFSReconciliationRun{
			ID: "previous-effective-report", NetworkID: networkID,
			TargetVersionID: effectiveID, RequestedBy: editor,
		}
		if err := tx.Create(&run).Error; err != nil {
			t.Fatal(err)
		}
		repo := overrides.NewRepository(tx)
		if err := repo.ValidateReconciliationRun(ctx, networkID, run.ID); !errors.Is(err, models.ErrFeedVersionReadOnly) {
			t.Errorf("expected validation refusal, got %v", err)
		}
		decision, err := repo.RecordReconciliationDecision(
			ctx, networkID, run.ID, "previous-item", editor, 0, overrides.ChoiceKeepManual, nil,
		)
		if decision != nil || !errors.Is(err, models.ErrFeedVersionReadOnly) {
			t.Errorf("expected decision refusal: %+v / %v", decision, err)
		}
		application, err := repo.ApplyReconciliationRun(ctx, networkID, run.ID, editor, map[string]int64{})
		if application != nil || !errors.Is(err, models.ErrFeedVersionReadOnly) {
			t.Errorf("expected application refusal: %+v / %v", application, err)
		}
		var count int64
		if err := tx.Model(&models.GTFSReconciliationApplication{}).Where("run_id = ?", run.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("unexpected persisted application: count=%d err=%v", count, err)
		}
	})

	t.Run("effective_circuit_independent_of_later_draft_correction", func(t *testing.T) {
		isolate(t, "readonly_later_correction")
		before := loadCircuit(t, effectiveID)
		rec := request(http.MethodPatch, officialID, "/circuit/stops/position", correction)
		if rec.Code != http.StatusOK {
			t.Fatalf("official correction failed: %d %s", rec.Code, rec.Body.String())
		}
		after := loadCircuit(t, effectiveID)
		for i, stop := range after.Stops {
			original := before.Stops[i]
			if stop.CanEdit || stop.NeedsRebase || stop.Revision != 0 ||
				stop.Lat != original.Lat || stop.Lng != original.Lng {
				t.Errorf("effective snapshot must remain independent of live draft: %+v", stop)
			}
		}
	})
}
