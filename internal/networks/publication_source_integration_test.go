package networks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// Each caller uses an isolated schema rolled back at test cleanup.
func openPublicationSourceHTTPFixture(t *testing.T) *gorm.DB {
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
	t.Cleanup(func() { pool.Close() })
	var database string
	if err := db.Raw("SELECT current_database()").Scan(&database).Error; err != nil {
		t.Fatal(err)
	}
	if database != "optiligne_test" {
		t.Fatalf("refusing database %q", database)
	}
	var installed bool
	if err := db.Raw(`SELECT EXISTS (SELECT 1 FROM pg_extension e JOIN pg_namespace n
		ON n.oid=e.extnamespace WHERE e.extname='postgis' AND n.nspname='public')`).Scan(&installed).Error; err != nil {
		t.Fatal(err)
	}
	if !installed {
		t.Fatal("PostGIS must already be installed in public of optiligne_test")
	}
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	t.Cleanup(func() { tx.Rollback() })
	exec := func(query string, args ...any) {
		t.Helper()
		if err := tx.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	schema := "publication_source_http_" + id.New()
	exec(fmt.Sprintf("CREATE SCHEMA %q", schema))
	exec(fmt.Sprintf("SET LOCAL search_path TO %q, public", schema))
	base, err := os.ReadFile("../../migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range strings.Split(string(base), ";") {
		if strings.TrimSpace(statement) != "" {
			exec(statement)
		}
	}
	exec(`CREATE TABLE networks (
		id varchar(32) PRIMARY KEY,
		code varchar(64) NOT NULL UNIQUE,
		name varchar(255) NOT NULL
	)`)
	exec("ALTER TABLE feed_versions ADD COLUMN network_id varchar(32)")
	exec("CREATE UNIQUE INDEX ux_source_http_feed_scope ON feed_versions(network_id,id)")
	for _, migrate := range []func(*gorm.DB) error{
		models.MigrateManualOverrides,
		models.MigrateGTFSReconciliation,
		models.MigrateGTFSReconciliationDecisions,
		models.MigrateGTFSReconciliationApplications,
		models.MigrateNetworkRouteAssignments,
		models.MigrateNetworkRouteAssignmentEvents,
		models.MigrateFeedPublicationProvenance,
		models.MigrateFeedPublicationBuilds,
	} {
		if err := migrate(tx); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO networks VALUES
		('network-rge','rge','Grand Est'),
		('network-other','other','Other network')`)
	exec(`INSERT INTO feed_versions(id,network_id,checksum,active) VALUES
		('source-1','network-rge','source-checksum',false),
		('source-test','network-rge','test-checksum',false),
		('other-source','network-other','other-checksum',false)`)
	return tx
}

// Exercise the actual HTTP mapping and database sealing, without publishing
// anything or using an existing operational database.
func TestPublicationSourceAPIIntegration(t *testing.T) {
	tx := openPublicationSourceHTTPFixture(t)
	gin.SetMode(gin.TestMode)
	router := publicationSourceTestRouter(publications.NewRepository(tx), true)
	const path = "/admin/networks/network-rge/publications/sources/source-1"
	request := func(method, url, body string, want int) string {
		t.Helper()
		rec := publicationSourceRequest(router, method, url, body)
		if rec.Code != want {
			t.Fatalf("%s %s: expected %d, got %d: %s", method, url, want, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	request(http.MethodGet, "/admin/networks/network-other/publications/sources/source-1", "", 404)
	request(http.MethodPost, "/admin/networks/network-other/publications/sources/source-1/review",
		`{"expectedChecksum":"source-checksum","status":"approved","reason":"Wrong network"}`, 404)
	request(http.MethodPost, path+"/review",
		`{"expectedChecksum":"wrong","status":"approved","reason":"Wrong checksum"}`, 409)
	before := request(http.MethodGet, path+"/preflight", "", 200)
	if !strings.Contains(before, `"code":"source_unverified"`) || strings.Contains(before, `"preparationFingerprint"`) {
		t.Fatalf("unverified source should be blocked: %s", before)
	}
	request(http.MethodPost, path+"/review",
		`{"expectedChecksum":"source-checksum","status":"approved","reason":"Provider verified"}`, 201)
	request(http.MethodPost, path+"/review",
		`{"expectedChecksum":"source-checksum","status":"test","reason":"Attempted reclassification"}`, 409)
	after := request(http.MethodGet, path+"/preflight", "", 200)
	var envelope struct {
		Data publicationPreflightResponse `json:"data"`
	}
	if err := json.Unmarshal([]byte(after), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Source.ReviewStatus != models.FeedSourceApproved ||
		envelope.Data.Source.ReviewedBy == nil || *envelope.Data.Source.ReviewedBy != "admin-1" ||
		envelope.Data.ReadyForPreparation || envelope.Data.PreparationFingerprint != "" ||
		envelope.Data.DistancePolicy != publications.DefaultDistancePolicy() ||
		!strings.Contains(after, `"code":"no_assignments"`) ||
		strings.Contains(after, `"code":"source_unverified"`) {
		t.Fatalf("approved source with no assignments should remain blocked: %s", after)
	}
	const synthetic = "/admin/networks/network-rge/publications/sources/source-test"
	request(http.MethodPost, synthetic+"/review",
		`{"expectedChecksum":"test-checksum","status":"test","reason":"Synthetic fixture"}`, 201)
	blocked := request(http.MethodGet, synthetic+"/preflight", "", 200)
	if !strings.Contains(blocked, `"code":"source_is_test"`) || strings.Contains(blocked, `"preparationFingerprint"`) {
		t.Fatalf("test source should never produce a fingerprint: %s", blocked)
	}

	for _, check := range []struct {
		query string
		want  int64
	}{
		{"SELECT count(*) FROM network_feed_source_reviews", 2},
		{"SELECT count(*) FROM network_feed_source_reviews WHERE reviewed_by='admin-1'", 2},
		{"SELECT count(*) FROM feed_versions WHERE sealed_at IS NOT NULL", 2},
		{"SELECT count(*) FROM feed_versions WHERE active", 0},
		{"SELECT count(*) FROM network_publication_builds", 0},
	} {
		var got int64
		if err := tx.Raw(check.query).Scan(&got).Error; err != nil || got != check.want {
			t.Fatalf("%s: got %d want %d; %v", check.query, got, check.want, err)
		}
	}
}
