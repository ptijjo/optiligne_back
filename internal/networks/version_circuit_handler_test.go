package networks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/gorm"
)

func TestVersionCircuit_RequiresAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)

	handler := NewHandler(&stubReader{}, nil).
		WithVersionCatalog(NewVersionCatalog(nil))

	router := gin.New()
	handler.RegisterRoutes(router)

	base := "/admin/networks/network-rge/versions/version-1/circuit"

	cases := []struct {
		method string
		path   string
	}{
		{
			method: http.MethodGet,
			path:   base + "?route_id=rge:R1&trip_id=rge:T1",
		},
		{
			method: http.MethodPatch,
			path:   base + "/stops/position",
		},
	}

	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()

			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d: %s",
					rec.Code, rec.Body.String())
			}
		})
	}
}

func testVersionCircuitHTTP(
	t *testing.T,
	tx *gorm.DB,
	repo *VersionCatalog,
) {
	t.Helper()

	gin.SetMode(gin.TestMode)

	handler := NewHandler(&stubReader{}, nil).
		WithVersionCatalog(repo)

	router := gin.New()

	// Simule une session déjà authentifiée.
	router.Use(func(c *gin.Context) {
		var claims auth.Claims
		claims.Sub = "admin-http"

		c.Set("auth", claims)
		c.Next()
	})

	base := "/admin/networks/:networkId/versions/:versionId/circuit"

	router.GET(base, handler.loadVersionCircuit)
	router.PATCH(base+"/stops/position", handler.saveCircuitStopPosition)

	version1 := "/admin/networks/network-rge/versions/version-1/circuit"
	version2 := "/admin/networks/network-rge/versions/version-2/circuit"

	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(
			method,
			path,
			strings.NewReader(body),
		)

		req.Header.Set("Content-Type", "application/json")

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		return rec
	}

	t.Run("read_circuit", func(t *testing.T) {
		rec := request(
			http.MethodGet,
			version1+"?route_id=rge:R1&trip_id=rge:T1",
			"",
		)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s",
				rec.Code, rec.Body.String())
		}

		var result struct {
			Data VersionCircuit `json:"data"`
		}

		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}

		if len(result.Data.Stops) != 1 {
			t.Fatal("expected one stop")
		}

		if result.Data.Stops[0].Revision != 1 {
			t.Fatal("expected existing revision 1")
		}
	})

	t.Run("reject_missing_revision", func(t *testing.T) {
		rec := request(
			http.MethodPatch,
			version1+"/stops/position",
			`{
				"routeId": "rge:R1",
				"tripId": "rge:T1",
				"stopId": "rge:S1",
				"lat": 49.2,
				"lng": 6.2
			}`,
		)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s",
				rec.Code, rec.Body.String())
		}
	})

	t.Run("save_correction", func(t *testing.T) {
		rec := request(
			http.MethodPatch,
			version1+"/stops/position",
			`{
				"routeId": "rge:R1",
				"tripId": "rge:T1",
				"stopId": "rge:S1",
				"lat": 49.2,
				"lng": 6.2,
				"expectedRevision": 1
			}`,
		)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s",
				rec.Code, rec.Body.String())
		}

		var result struct {
			Data struct {
				Revision int64 `json:"revision"`
			} `json:"data"`
		}

		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}

		if result.Data.Revision != 2 {
			t.Fatal("expected revision 2")
		}

		var correction models.ManualOverride

		err := tx.
			Where("network_id = ?", "network-rge").
			Where("entity_kind = ?", "stop").
			Where("entity_id = ?", "rge:S1").
			Where("field = ?", "position").
			Order("revision DESC").
			First(&correction).Error

		if err != nil {
			t.Fatal(err)
		}

		if correction.RequestedBy != "admin-http" {
			t.Fatalf("unexpected author: %s", correction.RequestedBy)
		}

		if correction.Revision != 2 {
			t.Fatal("expected persisted revision 2")
		}
	})

	t.Run("reject_stale_revision", func(t *testing.T) {
		rec := request(
			http.MethodPatch,
			version1+"/stops/position",
			`{
				"routeId": "rge:R1",
				"tripId": "rge:T1",
				"stopId": "rge:S1",
				"lat": 49.3,
				"lng": 6.3,
				"expectedRevision": 1
			}`,
		)

		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409, got %d: %s",
				rec.Code, rec.Body.String())
		}
	})

	t.Run("reject_active_version", func(t *testing.T) {
		rec := request(
			http.MethodPatch,
			version2+"/stops/position",
			`{
				"routeId": "rge:R1",
				"tripId": "rge:T2",
				"stopId": "rge:S1",
				"lat": 49.3,
				"lng": 6.3,
				"expectedRevision": 2
			}`,
		)

		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409, got %d: %s",
				rec.Code, rec.Body.String())
		}
	})

	t.Run("reject_wrong_network", func(t *testing.T) {
		rec := request(
			http.MethodGet,
			"/admin/networks/network-casas/versions/version-1/circuit"+
				"?route_id=rge:R1&trip_id=rge:T1",
			"",
		)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d: %s",
				rec.Code, rec.Body.String())
		}
	})
}
