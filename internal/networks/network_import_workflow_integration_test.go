package networks

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/catalog"
	"github.com/ptijjo/optiligne_back/internal/catalog/dto"
	"github.com/ptijjo/optiligne_back/internal/importjobs"
	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// Exercise the actual HTTP upload, archive storage, queue, worker, GTFS
// importer and both catalogues. No publication or activation is simulated.
func TestNetworkImportWorkflowAPIIntegration(t *testing.T) {
	tx := openNetworkImportWorkflowDB(t)
	create := func(value any) {
		t.Helper()
		if err := tx.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	create(&models.Network{ID: "workflow-network", Code: "rge", Name: "Workflow", Timezone: "Europe/Paris", Enabled: true})
	create(&models.AdminUser{ID: "workflow-editor", Email: "workflow-editor@example.invalid", OperatorCode: "operator", DepotCode: "one"})
	if err := tx.Exec("INSERT INTO network_editor_grants (admin_user_id, network_id) VALUES (?, ?)", "workflow-editor", "workflow-network").Error; err != nil {
		t.Fatal(err)
	}
	create(&models.Operator{ID: "workflow-op", Code: "operator", Name: "Operator"})
	create(&models.Depot{ID: "workflow-depot", Code: "one", OperatorID: "workflow-op", Name: "Depot"})

	// Positive control: an existing operational route remains visible
	// while a real network draft is uploaded, imported and assigned.
	create(&models.FeedVersion{ID: "workflow-legacy", Checksum: "workflow-legacy-checksum", Active: true})
	create(&models.Route{ID: "legacy-route-row", FeedVersionID: "workflow-legacy", RouteID: "L1", ShortName: "Legacy", RouteType: 3})
	create(&models.RouteAssignment{ID: "legacy-assignment-row", FeedVersionID: "workflow-legacy", OperatorID: "workflow-op", DepotID: "workflow-depot", RouteID: "L1"})

	const secret = "import-workflow-fixture-access-secret"
	svc, err := auth.NewService(auth.NewRepository(tx), &config.Config{
		JWTAccessSecret: secret, JWTRefreshSecret: "import-workflow-fixture-refresh-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{
		Sub: "workflow-editor", Typ: "access", JTI: "workflow-token",
		OperatorCode: "operator", DepotCode: "one", Iat: now, Exp: now + 900,
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	storage, err := importjobs.NewArchiveStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := importjobs.NewRepository(tx)
	worker := importjobs.NewWorker(repo, importjobs.NewProcessor(tx, storage))
	gin.SetMode(gin.TestMode)
	router := gin.New()
	importjobs.NewHandler(repo, storage, svc).RegisterRoutes(router)
	NewHandler(NewRepository(tx), svc).WithVersionCatalog(NewVersionCatalog(tx)).RegisterRoutes(router)
	catalog.NewHandler(catalog.NewService(catalog.NewRepository(tx), "")).RegisterRoutes(router)

	const base = "/admin/networks/workflow-network"
	request := func(method, path, contentType string, body []byte, want int, data any) {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: expected %d, got %d: %s", method, path, want, rec.Code, rec.Body.String())
		}
		if data != nil {
			var envelope struct {
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if len(envelope.Data) == 0 || bytes.Equal(envelope.Data, []byte("null")) {
				t.Fatalf("%s %s: missing data: %s", method, path, rec.Body.String())
			}
			if err := json.Unmarshal(envelope.Data, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	get := func(path string, data any) {
		t.Helper()
		request(http.MethodGet, path, "", nil, http.StatusOK, data)
	}
	upload := func(archive []byte) importjobs.JobResponse {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("file", "workflow.zip")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(archive); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		var job importjobs.JobResponse
		request(http.MethodPost, base+"/imports", writer.FormDataContentType(), body.Bytes(), http.StatusAccepted, &job)
		if job.ID == "" || job.NetworkID != "workflow-network" || job.RequestedBy != "workflow-editor" ||
			job.Status != models.ImportPending || job.VersionID != nil || job.Attempts != 0 ||
			job.ArchiveName != "workflow.zip" || job.ArchiveBytes != int64(len(archive)) {
			t.Fatalf("unexpected queued job: %+v", job)
		}
		return job
	}
	process := func(jobID string) importjobs.JobResponse {
		t.Helper()
		processed, err := worker.RunOnce(context.Background())
		if err != nil || !processed {
			t.Fatalf("expected a processed job, got %t: %v", processed, err)
		}
		var job importjobs.JobResponse
		get(base+"/imports/"+jobID, &job)
		if job.ID != jobID || job.Attempts != 1 || job.StartedAt == nil || job.FinishedAt == nil {
			t.Fatalf("unexpected terminal job: %+v", job)
		}
		return job
	}
	assertOperationalLegacy := func() {
		t.Helper()
		var routes []dto.Route
		get("/catalog/routes?operator_code=operator&depot_code=one", &routes)
		if len(routes) != 1 || routes[0].ID != "L1" {
			t.Fatalf("driver catalogue must contain only the existing legacy route: %+v", routes)
		}
	}
	versions := func() []VersionSummary {
		t.Helper()
		var out []VersionSummary
		get(base+"/versions", &out)
		return out
	}

	assertOperationalLegacy()
	archive := networkImportWorkflowZIP(t)
	pending := upload(archive)
	if got := versions(); len(got) != 0 {
		t.Fatalf("queued import must not create a version: %+v", got)
	}
	first := process(pending.ID)
	if first.Status != models.ImportSucceeded || first.ErrorCode != "" || first.VersionID == nil ||
		*first.VersionID == "" || first.CreatedNew == nil || !*first.CreatedNew {
		t.Fatalf("expected a successful new version: %+v", first)
	}
	versionID := *first.VersionID
	t.Logf("real import succeeded: %s", versionID)
	out := versions()
	if len(out) != 1 || out[0].ID != versionID || out[0].Active || out[0].RouteCount != 3 ||
		out[0].TripCount == 0 || out[0].StopCount == 0 || out[0].ShapeCount == 0 {
		t.Fatalf("unexpected draft versions: %+v", out)
	}
	var provenance struct {
		Kind            models.FeedVersionKind
		Active          bool
		SourceVersionID *string
		SealedAt        *time.Time
	}
	if err := tx.Table("feed_versions").Select("kind,active,source_version_id,sealed_at").
		Where("id = ?", versionID).Take(&provenance).Error; err != nil {
		t.Fatal(err)
	}
	if provenance.Kind != models.FeedVersionOfficial || provenance.Active ||
		provenance.SourceVersionID != nil || provenance.SealedAt != nil {
		t.Fatalf("import must produce an inactive, unsealed official source: %+v", provenance)
	}

	versionPath := base + "/versions/" + versionID
	var routes CatalogPage[VersionRoute]
	get(versionPath+"/routes", &routes)
	if len(routes.Items) != 3 {
		t.Fatalf("expected 3 imported catalogue routes: %+v", routes)
	}
	var routeID string
	for _, route := range routes.Items {
		if !strings.HasPrefix(route.RouteID, "rge:") {
			t.Fatalf("unscoped route: %+v", route)
		}
		if routeID == "" && route.TripCount > 0 {
			routeID = route.RouteID
		}
	}
	if routeID == "" {
		t.Fatal("expected an imported route with trips")
	}
	var trips CatalogPage[VersionTrip]
	get(versionPath+"/trips?route_id="+url.QueryEscape(routeID), &trips)
	if len(trips.Items) == 0 || !strings.HasPrefix(trips.Items[0].TripID, "rge:") {
		t.Fatalf("expected imported trips: %+v", trips)
	}
	assertOperationalLegacy()

	// Assign the actual imported route through the editor API; assigning
	// a draft is not an implicit operational publication.
	body, err := json.Marshal(createAssignmentRequest{RouteID: routeID, OperatorID: "workflow-op", DepotID: "workflow-depot"})
	if err != nil {
		t.Fatal(err)
	}
	var assignment assignmentResponse
	request(http.MethodPost, versionPath+"/assignments", "application/json", body, http.StatusCreated, &assignment)
	if assignment.ID == "" || assignment.RouteID != routeID || !assignment.RoutePresent {
		t.Fatalf("expected a draft assignment: %+v", assignment)
	}
	assertOperationalLegacy()

	// A repeated upload is a separate job but reuses the same version.
	repeated := upload(archive)
	if repeated.ID == first.ID {
		t.Fatal("each upload must have its own job")
	}
	duplicate := process(repeated.ID)
	if duplicate.Status != models.ImportSucceeded || duplicate.VersionID == nil ||
		*duplicate.VersionID != versionID || duplicate.CreatedNew == nil || *duplicate.CreatedNew {
		t.Fatalf("expected idempotent import: %+v", duplicate)
	}

	bad := process(upload([]byte("not a ZIP archive")).ID)
	if bad.Status != models.ImportFailed || bad.ErrorCode != "invalid_archive" ||
		bad.VersionID != nil || bad.CreatedNew != nil {
		t.Fatalf("expected a failed invalid archive job: %+v", bad)
	}
	out = versions()
	if len(out) != 1 || out[0].ID != versionID || out[0].Active || out[0].RouteCount != 3 {
		t.Fatalf("duplicate or invalid import altered the draft versions: %+v", out)
	}
	var jobs []importjobs.JobResponse
	get(base+"/imports", &jobs)
	if len(jobs) != 3 {
		t.Fatalf("expected all three import jobs in history: %+v", jobs)
	}
	assertOperationalLegacy()
	processed, err := worker.RunOnce(context.Background())
	if err != nil || processed {
		t.Fatalf("terminal jobs must not be replayed: %t, %v", processed, err)
	}
}

// Use the same real GTFS fixture as TestImportNetwork_Versioning, with
// only the root files accepted by the archive extractor.
func networkImportWorkflowZIP(t *testing.T) []byte {
	t.Helper()
	dir := filepath.Join("..", "..", "test", "fixtures", "gtfs")
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, name := range []string{
		"agency.txt", "routes.txt", "trips.txt", "stops.txt",
		"stop_times.txt", "shapes.txt", "calendar.txt", "feed_info.txt", "calendar_dates.txt",
	} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if name == "calendar_dates.txt" && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func openNetworkImportWorkflowDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	var databaseName string
	if err := db.Raw("SELECT current_database()").Scan(&databaseName).Error; err != nil {
		t.Fatal(err)
	}
	if databaseName != "optiligne_test" {
		t.Fatalf("refusing to test on database %q", databaseName)
	}
	var publicTables int64
	if err := db.Raw(`
		SELECT COUNT(*) FROM pg_tables
		WHERE schemaname = 'public' AND tablename <> 'spatial_ref_sys'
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
	t.Cleanup(func() {
		if err := tx.Rollback().Error; err != nil {
			t.Error(err)
		}
	})
	schema := fmt.Sprintf("import_workflow_%d", time.Now().UnixNano())
	if err := tx.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec("SET LOCAL search_path TO " + schema + ", public").Error; err != nil {
		t.Fatal(err)
	}
	if err := models.AutoMigrate(tx); err != nil {
		t.Fatal(err)
	}
	return tx
}
