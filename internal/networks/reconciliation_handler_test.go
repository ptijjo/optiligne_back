package networks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"

	"gorm.io/gorm"
)

func testReconciliationHTTP(
	t *testing.T,
	tx *gorm.DB,
	catalog *VersionCatalog,
	networkID string,
	versionID string,
) {
	t.Helper()

	gin.SetMode(gin.TestMode)

	migrations := []func(*gorm.DB) error{
		models.MigrateGTFSReconciliation,
		models.MigrateGTFSReconciliationDecisions,
		models.MigrateGTFSReconciliationApplications,
	}

	for _, migrate := range migrations {
		if err := migrate(tx); err != nil {
			t.Fatal(err)
		}
	}

	handler := NewHandler(nil, nil).
		WithVersionCatalog(catalog)

	router := gin.New()

	// Authentification simulée uniquement pour
	// les tests fonctionnels des handlers.
	router.Use(func(c *gin.Context) {
		var claims auth.Claims
		claims.Sub = "admin-test"
		c.Set("auth", claims)
		c.Next()
	})

	router.POST(
		"/admin/networks/:networkId/versions/:versionId/reconciliations",
		handler.createReconciliationRun,
	)

	router.GET(
		"/admin/networks/:networkId/versions/:versionId/reconciliations",
		handler.listReconciliationRuns,
	)

	router.GET(
		"/admin/networks/:networkId/reconciliations/:runId",
		handler.getReconciliationRun,
	)

	request := func(method string, path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, nil)
		router.ServeHTTP(recorder, req)
		return recorder
	}

	baseURL := "/admin/networks/" + networkID +
		"/versions/" + versionID +
		"/reconciliations"

	var runID string

	t.Run("create_report", func(t *testing.T) {
		rec := request(http.MethodPost, baseURL)

		if rec.Code != http.StatusCreated {
			t.Fatalf(
				"expected 201, got %d: %s",
				rec.Code,
				rec.Body.String(),
			)
		}

		var body struct {
			Data struct {
				ID          string `json:"id"`
				RequestedBy string `json:"requestedBy"`
			} `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&body,
		); err != nil {
			t.Fatal(err)
		}

		runID = body.Data.ID

		if runID == "" || body.Data.RequestedBy != "admin-test" {
			t.Fatal("incorrect report identity")
		}
	})

	t.Run("list_reports", func(t *testing.T) {
		rec := request(http.MethodGet, baseURL)

		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected status: %d", rec.Code)
		}

		var body struct {
			Data overrides.ReconciliationRunPage `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&body,
		); err != nil {
			t.Fatal(err)
		}

		if len(body.Data.Items) != 1 ||
			body.Data.Items[0].ID != runID {
			t.Fatalf("unexpected reports: %+v", body.Data)
		}
	})

	detailURL := "/admin/networks/" +
		networkID + "/reconciliations/" + runID

	t.Run("read_report_details", func(t *testing.T) {
		rec := request(http.MethodGet, detailURL)

		if rec.Code != http.StatusOK {
			t.Fatalf(
				"unexpected status: %d: %s",
				rec.Code,
				rec.Body.String(),
			)
		}

		var body struct {
			Data overrides.ReconciliationRunDetails `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&body,
		); err != nil {
			t.Fatal(err)
		}

		if body.Data.Run.ID != runID ||
			body.Data.Run.Total != 1 ||
			len(body.Data.Items) != 1 {
			t.Fatalf(
				"unexpected reconciliation details: %+v",
				body.Data,
			)
		}

		item := body.Data.Items[0]

		if item.StopID != "rge:S1" ||
			item.Incoming == nil ||
			item.StopName == "" {
			t.Fatal("incorrect reconciliation item")
		}
	})

	t.Run("reject_wrong_network", func(t *testing.T) {
		rec := request(
			http.MethodGet,
			"/admin/networks/network-casas/reconciliations/"+runID,
		)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	})

	t.Run("reject_invalid_offset", func(t *testing.T) {
		rec := request(
			http.MethodGet,
			detailURL+"?offset=-1",
		)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})

	t.Run("empty_page", func(t *testing.T) {
		rec := request(
			http.MethodGet,
			detailURL+"?offset=50",
		)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}

		var body struct {
			Data overrides.ReconciliationRunDetails `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&body,
		); err != nil {
			t.Fatal(err)
		}

		if body.Data.Items == nil ||
			len(body.Data.Items) != 0 ||
			body.Data.HasMore {
			t.Fatal("expected an empty page")
		}
	})

	t.Run("requires_authentication", func(t *testing.T) {
		protected := gin.New()

		handler.RegisterRoutes(protected)

		cases := []struct {
			method string
			path   string
		}{
			{http.MethodPost, baseURL},
			{http.MethodGet, baseURL},
			{http.MethodGet, detailURL},
		}

		for _, tc := range cases {
			rec := httptest.NewRecorder()

			req := httptest.NewRequest(
				tc.method,
				tc.path,
				nil,
			)

			protected.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf(
					"%s %s: expected 401, got %d",
					tc.method,
					tc.path,
					rec.Code,
				)
			}
		}
	})

	t.Run("reconciliation_mutations", func(t *testing.T) {
		testReconciliationMutationHTTP(
			t,
			tx,
			catalog,
			networkID,
		)
	})
}
