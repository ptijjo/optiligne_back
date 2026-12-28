package networks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestAssignmentAPIIntegration(t *testing.T) {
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
		t.Fatal("tests must use optiligne_test")
	}

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	schema := "assignment_http_" + id.New()

	if err := tx.Exec(
		fmt.Sprintf("CREATE SCHEMA %q", schema),
	).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.Exec(
		fmt.Sprintf("SET LOCAL search_path TO %q", schema),
	).Error; err != nil {
		t.Fatal(err)
	}

	if err := tx.AutoMigrate(
		&models.Network{},
		&models.FeedVersion{},
		&models.Route{},
		&models.Operator{},
		&models.Depot{},
	); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateFeedPublicationProvenance(tx); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateNetworkRouteAssignments(tx); err != nil {
		t.Fatal(err)
	}

	if err := models.MigrateNetworkRouteAssignmentEvents(tx); err != nil {
		t.Fatal(err)
	}

	rge := "network-rge"

	fixtures := []any{
		&models.Network{
			ID:       rge,
			Code:     "rge",
			Name:     "Grand Est",
			Timezone: "Europe/Paris",
			Enabled:  true,
		},
		&models.Network{
			ID:       "network-casas",
			Code:     "casas",
			Name:     "CASAS",
			Timezone: "Europe/Paris",
			Enabled:  true,
		},
		&models.FeedVersion{
			ID:        "version-1",
			NetworkID: &rge,
			Checksum:  "checksum-1",
		},
		&models.Route{
			ID:            id.New(),
			FeedVersionID: "version-1",
			RouteID:       "rge:R1",
			ShortName:     "R1",
		},
		&models.Operator{
			ID:   "operator-1",
			Code: "operator1",
			Name: "Transporteur 1",
		},
		&models.Depot{
			ID:         "depot-1",
			OperatorID: "operator-1",
			Code:       "depot1",
			Name:       "Depot 1",
		},
	}

	for _, fixture := range fixtures {
		if err := tx.Create(fixture).Error; err != nil {
			t.Fatal(err)
		}
	}

	gin.SetMode(gin.TestMode)

	router := gin.New()

	g := router.Group("/admin/networks")

	g.Use(func(c *gin.Context) {
		var claims auth.Claims
		claims.Sub = "admin-1"

		c.Set("auth", claims)
		c.Next()
	})

	registerAssignmentRoutes(
		g,
		assignments.NewRepository(tx),
	)

	request := func(
		t *testing.T,
		method string,
		path string,
		body string,
		want int,
	) []byte {
		t.Helper()

		req := httptest.NewRequest(
			method,
			path,
			strings.NewReader(body),
		)

		req.Header.Set(
			"Content-Type",
			"application/json",
		)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != want {
			t.Fatalf(
				"expected %d, got %d: %s",
				want,
				rec.Code,
				rec.Body.String(),
			)
		}

		return rec.Body.Bytes()
	}

	const base = "/admin/networks/network-rge"

	const listPath = base + "/versions/version-1/assignments"

	t.Run("list_options", func(t *testing.T) {
		raw := request(
			t,
			http.MethodGet,
			base+"/assignment-options",
			"",
			http.StatusOK,
		)

		var out struct {
			Data assignments.AssignmentOptionsPage `json:"data"`
		}

		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}

		if len(out.Data.Items) != 1 {
			t.Fatal("expected one depot option")
		}

		item := out.Data.Items[0]

		if item.OperatorID != "operator-1" ||
			item.OperatorName != "Transporteur 1" ||
			item.DepotID != "depot-1" ||
			item.DepotName != "Depot 1" {
			t.Fatalf("unexpected option: %+v", item)
		}
	})

	t.Run("reject_unknown_network_options", func(t *testing.T) {
		request(
			t,
			http.MethodGet,
			"/admin/networks/unknown/assignment-options",
			"",
			http.StatusNotFound,
		)
	})

	var assignmentID string

	t.Run("create_assignment", func(t *testing.T) {
		raw := request(
			t,
			http.MethodPost,
			listPath,
			`{
				"routeId":"rge:R1",
				"operatorId":"operator-1",
				"depotId":"depot-1"
			}`,
			http.StatusCreated,
		)

		var out struct {
			Data assignmentResponse `json:"data"`
		}

		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}

		if out.Data.ID == "" ||
			out.Data.CreatedBy != "admin-1" ||
			out.Data.Revision != 1 {
			t.Fatal("unexpected created assignment")
		}

		assignmentID = out.Data.ID
	})

	if assignmentID == "" {
		t.Fatal("assignment creation failed")
	}

	revokePath := base +
		"/assignments/" +
		assignmentID +
		"/revoke"

	restorePath := listPath +
		"/" +
		assignmentID +
		"/restore"

	historyPath := base +
		"/assignments/" +
		assignmentID +
		"/history"

	t.Run("list_created_assignment", func(t *testing.T) {
		raw := request(
			t,
			http.MethodGet,
			listPath,
			"",
			http.StatusOK,
		)

		var out struct {
			Data assignmentPageResponse `json:"data"`
		}

		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}

		if len(out.Data.Items) != 1 ||
			!out.Data.Items[0].RoutePresent ||
			out.Data.Items[0].ID != assignmentID {
			t.Fatal("unexpected assignment listing")
		}
	})

	t.Run("revoke_assignment", func(t *testing.T) {
		request(
			t,
			http.MethodPost,
			revokePath,
			`{
				"expectedRevision":1,
				"reason":"Fin du contrat"
			}`,
			http.StatusOK,
		)

		var current models.NetworkRouteAssignment

		if err := tx.
			Where("id = ?", assignmentID).
			Take(&current).Error; err != nil {
			t.Fatal(err)
		}

		if current.Revision != 2 || current.RevokedAt == nil {
			t.Fatal("revocation not persisted")
		}
	})

	t.Run("reject_stale_revision", func(t *testing.T) {
		request(
			t,
			http.MethodPost,
			revokePath,
			`{
				"expectedRevision":1,
				"reason":"Ancienne revision"
			}`,
			http.StatusConflict,
		)
	})

	t.Run("restore_assignment", func(t *testing.T) {
		request(
			t,
			http.MethodPost,
			restorePath,
			`{
				"expectedRevision":2,
				"reason":"Nouveau contrat"
			}`,
			http.StatusOK,
		)

		var current models.NetworkRouteAssignment

		if err := tx.
			Where("id = ?", assignmentID).
			Take(&current).Error; err != nil {
			t.Fatal(err)
		}

		if current.Revision != 3 ||
			current.RevokedAt != nil ||
			current.RevokedBy != nil {
			t.Fatal("restoration not persisted")
		}
	})

	t.Run("read_complete_history", func(t *testing.T) {
		raw := request(
			t,
			http.MethodGet,
			historyPath,
			"",
			http.StatusOK,
		)

		var out struct {
			Data assignments.AssignmentHistoryPage `json:"data"`
		}

		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}

		events := out.Data.Items

		if len(events) != 3 ||
			events[0].Action != "restored" ||
			events[1].Action != "revoked" ||
			events[2].Action != "created" {
			t.Fatal("unexpected event history")
		}

		if events[0].Revision != 3 ||
			events[1].Revision != 2 ||
			events[2].Revision != 1 {
			t.Fatal("unexpected event revisions")
		}

		if events[1].Reason == nil ||
			*events[1].Reason != "Fin du contrat" {
			t.Fatal("revocation reason not preserved")
		}
	})

	t.Run("reject_history_from_other_network", func(t *testing.T) {
		request(
			t,
			http.MethodGet,
			"/admin/networks/network-casas/assignments/"+
				assignmentID+"/history",
			"",
			http.StatusNotFound,
		)
	})

	t.Run("reject_invalid_history_offset", func(t *testing.T) {
		request(
			t,
			http.MethodGet,
			historyPath+"?offset=-1",
			"",
			http.StatusBadRequest,
		)
	})

	t.Run("empty_history_page", func(t *testing.T) {
		raw := request(
			t,
			http.MethodGet,
			historyPath+"?offset=50",
			"",
			http.StatusOK,
		)

		var out struct {
			Data assignments.AssignmentHistoryPage `json:"data"`
		}

		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}

		if len(out.Data.Items) != 0 || out.Data.HasMore {
			t.Fatal("expected empty history page")
		}
	})
}
