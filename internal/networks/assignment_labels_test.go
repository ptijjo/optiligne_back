package networks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/pkg/id"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestAssignmentReadLabels(t *testing.T) {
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

	schema := "assignment_labels_" + id.New()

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

	network := models.Network{
		ID:       "network-rge",
		Code:     "rge",
		Name:     "Grand Est",
		Timezone: "Europe/Paris",
		Enabled:  true,
	}

	fixtures := []any{
		&network,

		&models.FeedVersion{
			ID:        "version-1",
			NetworkID: &network.ID,
			Checksum:  "checksum-1",
		},

		&models.FeedVersion{
			ID:        "version-2",
			NetworkID: &network.ID,
			Checksum:  "checksum-2",
		},

		&models.FeedVersion{
			ID:        "version-3",
			NetworkID: &network.ID,
			Checksum:  "checksum-3",
		},

		&models.Operator{
			ID:   "operator-1",
			Code: "transavold",
			Name: "Transavold",
		},

		&models.Depot{
			ID:         "depot-1",
			OperatorID: "operator-1",
			Code:       "fluo57",
			Name:       "FLUO 57",
		},

		&models.Route{
			ID:            "route-row-1",
			FeedVersionID: "version-1",
			RouteID:       "rge:R1",
			ShortName:     "57R004",
			LongName:      "Ancienne destination",
			RouteType:     3,
		},

		&models.Route{
			ID:            "route-row-2",
			FeedVersionID: "version-2",
			RouteID:       "rge:R1",
			ShortName:     "57R004",
			LongName:      "Nouvelle destination",
			RouteType:     3,
		},
	}

	for _, fixture := range fixtures {
		if err := tx.Create(fixture).Error; err != nil {
			t.Fatal(err)
		}
	}

	repo := assignments.NewRepository(tx)

	created, err := repo.Create(
		context.Background(),
		assignments.CreateInput{
			NetworkID:  network.ID,
			VersionID:  "version-1",
			RouteID:    "rge:R1",
			OperatorID: "operator-1",
			DepotID:    "depot-1",
			CreatedBy:  "admin-1",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	router := gin.New()

	registerAssignmentRoutes(
		router.Group("/admin/networks"),
		repo,
	)

	type item struct {
		ID             string `json:"id"`
		RouteID        string `json:"routeId"`
		RoutePresent   bool   `json:"routePresent"`
		RouteShortName string `json:"routeShortName"`
		RouteLongName  string `json:"routeLongName"`
		OperatorCode   string `json:"operatorCode"`
		OperatorName   string `json:"operatorName"`
		DepotCode      string `json:"depotCode"`
		DepotName      string `json:"depotName"`
	}

	tests := []struct {
		name      string
		versionID string
		present   bool
		shortName string
		longName  string
	}{
		{
			name:      "original_version",
			versionID: "version-1",
			present:   true,
			shortName: "57R004",
			longName:  "Ancienne destination",
		},
		{
			name:      "updated_version",
			versionID: "version-2",
			present:   true,
			shortName: "57R004",
			longName:  "Nouvelle destination",
		},
		{
			name:      "missing_route",
			versionID: "version-3",
			present:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := "/admin/networks/network-rge/versions/" +
				tt.versionID + "/assignments"

			req := httptest.NewRequest(
				http.MethodGet,
				path,
				nil,
			)

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf(
					"unexpected status %d: %s",
					rec.Code,
					rec.Body.String(),
				)
			}

			var result struct {
				Data struct {
					Items []item `json:"items"`
				} `json:"data"`
			}

			if err := json.Unmarshal(
				rec.Body.Bytes(),
				&result,
			); err != nil {
				t.Fatal(err)
			}

			if len(result.Data.Items) != 1 {
				t.Fatalf(
					"expected one assignment, got %d",
					len(result.Data.Items),
				)
			}

			got := result.Data.Items[0]

			if got.ID != created.ID ||
				got.RouteID != "rge:R1" ||
				got.RoutePresent != tt.present ||
				got.RouteShortName != tt.shortName ||
				got.RouteLongName != tt.longName ||
				got.OperatorCode != "transavold" ||
				got.OperatorName != "Transavold" ||
				got.DepotCode != "fluo57" ||
				got.DepotName != "FLUO 57" {
				t.Fatalf("unexpected assignment: %+v", got)
			}
		})
	}
}
