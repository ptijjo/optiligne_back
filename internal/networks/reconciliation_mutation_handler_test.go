package networks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/gorm"
)

func testReconciliationMutationHTTP(
	t *testing.T,
	tx *gorm.DB,
	catalog *VersionCatalog,
	networkID string,
) {
	t.Helper()

	ctx := context.Background()

	target := models.FeedVersion{
		ID:        "version-http-conflict",
		NetworkID: &networkID,
		Checksum:  "checksum-http-reconciliation-conflict",
		Active:    false,
	}

	if err := tx.Create(&target).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.Exec(`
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
		target.ID,
		"rge:S1",
		"Arrêt A",
		49.8,
		6.8,
	).Error; err != nil {
		t.Fatal(err)
	}

	repo := overrides.NewRepository(tx)

	run, err := repo.CreateReconciliationRun(
		ctx,
		networkID,
		target.ID,
		"admin-test",
	)
	if err != nil {
		t.Fatal(err)
	}

	var item models.GTFSReconciliationItem

	if err := tx.Where(
		"network_id = ? AND run_id = ? AND entity_id = ?",
		networkID,
		run.ID,
		"rge:S1",
	).Take(&item).Error; err != nil {
		t.Fatal(err)
	}

	if item.Status != string(overrides.ReconciliationConflict) {
		t.Fatalf("expected conflict, got %s", item.Status)
	}

	gin.SetMode(gin.TestMode)

	handler := NewHandler(nil, nil).
		WithVersionCatalog(catalog)

	router := gin.New()

	router.Use(func(c *gin.Context) {
		var claims auth.Claims
		claims.Sub = "admin-http"
		c.Set("auth", claims)
		c.Next()
	})

	router.POST(
		"/admin/networks/:networkId/reconciliations/:runId/items/:itemId/decisions",
		handler.recordReconciliationDecision,
	)

	router.POST(
		"/admin/networks/:networkId/reconciliations/:runId/apply",
		handler.applyReconciliationRun,
	)

	baseURL := "/admin/networks/" +
		networkID + "/reconciliations/" + run.ID

	decisionURL := baseURL +
		"/items/" + item.ID + "/decisions"

	applyURL := baseURL + "/apply"

	request := func(
		path string,
		body string,
	) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()

		req := httptest.NewRequest(
			http.MethodPost,
			path,
			strings.NewReader(body),
		)

		req.Header.Set("Content-Type", "application/json")

		router.ServeHTTP(recorder, req)

		return recorder
	}

	expectStatus := func(
		t *testing.T,
		rec *httptest.ResponseRecorder,
		expected int,
	) {
		t.Helper()

		if rec.Code != expected {
			t.Fatalf(
				"expected %d, got %d: %s",
				expected,
				rec.Code,
				rec.Body.String(),
			)
		}
	}

	t.Run("reject_unresolved_report", func(t *testing.T) {
		rec := request(
			applyURL,
			`{"expectedDecisions":[]}`,
		)

		expectStatus(t, rec, http.StatusConflict)
	})

	t.Run("reject_missing_revision", func(t *testing.T) {
		rec := request(
			decisionURL,
			`{"action":"keep_manual"}`,
		)

		expectStatus(t, rec, http.StatusBadRequest)
	})

	t.Run("reject_incomplete_coordinates", func(t *testing.T) {
		rec := request(
			decisionURL,
			`{
                "action":"custom_position",
                "expectedRevision":0,
                "customPosition":{"lat":49.6}
            }`,
		)

		expectStatus(t, rec, http.StatusBadRequest)
	})

	t.Run("reject_unknown_json_field", func(t *testing.T) {
		rec := request(
			decisionURL,
			`{
                "action":"keep_manual",
                "expectedRevision":0,
                "requestedBy":"other-admin"
            }`,
		)

		expectStatus(t, rec, http.StatusBadRequest)
	})

	t.Run("reject_oversized_body", func(t *testing.T) {
		rec := request(
			decisionURL,
			strings.Repeat(" ", 5000)+
				`{"action":"keep_manual","expectedRevision":0}`,
		)

		expectStatus(
			t,
			rec,
			http.StatusRequestEntityTooLarge,
		)
	})

	t.Run("record_custom_decision", func(t *testing.T) {
		rec := request(
			decisionURL,
			`{
                "action":"custom_position",
                "expectedRevision":0,
                "customPosition":{
                    "lat":49.6,
                    "lon":6.6
                }
            }`,
		)

		expectStatus(t, rec, http.StatusCreated)

		var body struct {
			Data overrides.ReconciliationDecisionView `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&body,
		); err != nil {
			t.Fatal(err)
		}

		if body.Data.Revision != 1 ||
			body.Data.RequestedBy != "admin-http" ||
			body.Data.SelectedValue == nil ||
			body.Data.SelectedValue.Lat != 49.6 ||
			body.Data.SelectedValue.Lon != 6.6 {
			t.Fatalf("incorrect decision: %+v", body.Data)
		}
	})

	t.Run("reject_stale_decision", func(t *testing.T) {
		rec := request(
			decisionURL,
			`{
                "action":"use_official",
                "expectedRevision":0
            }`,
		)

		expectStatus(t, rec, http.StatusConflict)
	})

	t.Run("reject_duplicate_expected_item", func(t *testing.T) {
		body := fmt.Sprintf(
			`{"expectedDecisions":[
                {"itemId":%q,"revision":1},
                {"itemId":%q,"revision":1}
            ]}`,
			item.ID,
			item.ID,
		)

		expectStatus(
			t,
			request(applyURL, body),
			http.StatusBadRequest,
		)
	})

	t.Run("reject_missing_expected_decisions", func(t *testing.T) {
		expectStatus(
			t,
			request(applyURL, `{}`),
			http.StatusBadRequest,
		)
	})

	t.Run("reject_wrong_decision_revision", func(t *testing.T) {
		body := fmt.Sprintf(
			`{"expectedDecisions":[
                {"itemId":%q,"revision":2}
            ]}`,
			item.ID,
		)

		expectStatus(
			t,
			request(applyURL, body),
			http.StatusConflict,
		)
	})

	t.Run("reject_other_network", func(t *testing.T) {
		body := fmt.Sprintf(
			`{"expectedDecisions":[
                {"itemId":%q,"revision":1}
            ]}`,
			item.ID,
		)

		rec := request(
			"/admin/networks/network-casas/reconciliations/"+
				run.ID+"/apply",
			body,
		)

		expectStatus(t, rec, http.StatusNotFound)
	})

	validApplication := fmt.Sprintf(
		`{"expectedDecisions":[
            {"itemId":%q,"revision":1}
        ]}`,
		item.ID,
	)

	t.Run("apply_report", func(t *testing.T) {
		rec := request(applyURL, validApplication)

		expectStatus(t, rec, http.StatusCreated)

		details, err := repo.GetReconciliationRun(
			ctx,
			networkID,
			run.ID,
			0,
		)
		if err != nil {
			t.Fatal(err)
		}

		if details.Run.AppliedAt == nil ||
			details.Run.AppliedBy == nil ||
			*details.Run.AppliedBy != "admin-http" ||
			details.Run.Unresolved != 0 {
			t.Fatal("incorrect application summary")
		}

		if len(details.Items) != 1 ||
			details.Items[0].NewOverrideID == nil {
			t.Fatal("missing applied correction")
		}

		var correction models.ManualOverride

		if err := tx.Where(
			"id = ?",
			*details.Items[0].NewOverrideID,
		).Take(&correction).Error; err != nil {
			t.Fatal(err)
		}

		var desired overrides.Position

		if err := json.Unmarshal(
			[]byte(correction.DesiredValue),
			&desired,
		); err != nil {
			t.Fatal(err)
		}

		if desired.Lat != 49.6 ||
			desired.Lon != 6.6 ||
			correction.BaseVersionID != target.ID {
			t.Fatal("incorrect applied correction")
		}
	})

	t.Run("reject_double_application", func(t *testing.T) {
		expectStatus(
			t,
			request(applyURL, validApplication),
			http.StatusConflict,
		)
	})

	t.Run("reject_decision_after_application", func(t *testing.T) {
		rec := request(
			decisionURL,
			`{
                "action":"use_official",
                "expectedRevision":1
            }`,
		)

		expectStatus(t, rec, http.StatusConflict)
	})

	t.Run("requires_authentication", func(t *testing.T) {
		protected := gin.New()
		handler.RegisterRoutes(protected)

		for _, path := range []string{
			decisionURL,
			applyURL,
		} {
			recorder := httptest.NewRecorder()

			req := httptest.NewRequest(
				http.MethodPost,
				path,
				strings.NewReader("{}"),
			)

			protected.ServeHTTP(recorder, req)

			expectStatus(
				t,
				recorder,
				http.StatusUnauthorized,
			)
		}
	})
}
