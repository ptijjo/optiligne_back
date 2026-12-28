package networks

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/importjobs"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"gorm.io/gorm"
)

// Editor and publisher are independent, explicit network entitlements.
// Exercise the same Gin route registrations used by the app. No worker is
// started; import archives live only in t.TempDir, and SQL is rolled back in
// the private optiligne_test schema.
func TestNetworkEditorAuthorizationAPIIntegration(t *testing.T) {
	tx := openPublicationSourceHTTPFixture(t)
	seedPublicationHTTPRoute(t, tx, "R1")
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if err := tx.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec(t, "INSERT INTO depots(id,code,operator_id,name) VALUES ('depot-3','three','operator-1','Depot Three')")
	exec(t, "ALTER TABLE networks ADD COLUMN enabled boolean NOT NULL DEFAULT true, ADD COLUMN timezone varchar(64) NOT NULL DEFAULT 'Europe/Paris'")
	exec(t, `CREATE TABLE admin_users (
		id varchar(32) PRIMARY KEY,
		email varchar(255) UNIQUE,
		password_hash varchar(255),
		operator_code varchar(64),
		depot_code varchar(64),
		created_at timestamptz,
		updated_at timestamptz
	)`)
	for _, account := range []string{"operator", "publisher", "editor", "superadmin"} {
		exec(t, "INSERT INTO admin_users(id,email,operator_code,depot_code) VALUES (?,?,?,?)",
			account, account+"@example.invalid", "same-operator", "same-depot")
	}
	if err := models.MigratePublicationAuthorization(tx); err != nil {
		t.Fatal(err)
	}
	if err := models.MigratePublicationGrantEvents(tx); err != nil {
		t.Fatal(err)
	}
	// Exercise the real migration (twice) and verify that it grants nobody.
	for i := 0; i < 2; i++ {
		if err := models.MigrateNetworkEditorAuthorization(tx); err != nil {
			t.Fatal(err)
		}
	}
	var initialGrants int64
	if err := tx.Raw("SELECT count(*) FROM network_editor_grants").Scan(&initialGrants).Error; err != nil || initialGrants != 0 {
		t.Fatalf("migration unexpectedly granted editor rights: %d; %v", initialGrants, err)
	}
	exec(t, "INSERT INTO network_publication_grants VALUES ('publisher','network-rge')")
	exec(t, "INSERT INTO network_editor_grants VALUES ('editor','network-rge')")
	exec(t, "INSERT INTO publication_superadmins VALUES ('superadmin')")

	// Install the exact import job SQL in the enclosing private transaction.
	rawMigration, err := os.ReadFile("../../migrations/0003_gtfs_import_jobs.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range strings.Split(string(rawMigration), ";") {
		statement = strings.TrimSpace(statement)
		if statement != "" && statement != "BEGIN" && statement != "COMMIT" {
			exec(t, statement)
		}
	}
	for _, job := range []struct{ id, network string }{{"job-rge", "network-rge"}, {"job-other", "network-other"}} {
		exec(t, `INSERT INTO gtfs_import_jobs
			(id,network_id,requested_by,archive_name,archive_bytes,status,created_at,updated_at)
			VALUES (?,?, 'superadmin','old.zip',1,'failed',now(),now())`, job.id, job.network)
	}
	// A real run provides a valid target for read/decision/apply authorization.
	run, err := overrides.NewRepository(tx).CreateReconciliationRun(context.Background(), "network-rge", "source-1", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	otherRun, err := overrides.NewRepository(tx).CreateReconciliationRun(context.Background(), "network-other", "other-source", "fixture")
	if err != nil {
		t.Fatal(err)
	}

	const secret = "network-editor-authorization-fixture-access-secret"
	svc, err := auth.NewService(auth.NewRepository(tx), &config.Config{
		JWTAccessSecret: secret, JWTRefreshSecret: "network-editor-authorization-fixture-refresh-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewHandler(NewRepository(tx), svc).WithVersionCatalog(NewVersionCatalog(tx)).RegisterRoutes(router)
	archiveRoot := t.TempDir()
	storage, err := importjobs.NewArchiveStore(archiveRoot)
	if err != nil {
		t.Fatal(err)
	}
	importjobs.NewHandler(importjobs.NewRepository(tx), storage, svc).RegisterRoutes(router)

	token := func(account string) string {
		t.Helper()
		now := time.Now().Unix()
		value, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{
			Sub: account, Typ: "access", JTI: "network-editor-" + account,
			OperatorCode: "same-operator", DepotCode: "same-depot",
			Iat: now, Exp: now + 900,
		}).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	operator, publisher, editor, superadmin, missing := token("operator"), token("publisher"), token("editor"), token("superadmin"), token("missing-account")

	request := func(t *testing.T, bearer, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if body == "<fixture-zip>" {
			var archive bytes.Buffer
			zw := zip.NewWriter(&archive)
			entry, err := zw.Create("agency.txt")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write([]byte("agency_id,agency_name\nfixture,Fixture\n")); err != nil {
				t.Fatal(err)
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}
			var multipartBody bytes.Buffer
			writer := multipart.NewWriter(&multipartBody)
			part, err := writer.CreateFormFile("file", "fixture.zip")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write(archive.Bytes()); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			req = httptest.NewRequest(method, path, &multipartBody)
			req.Header.Set("Content-Type", writer.FormDataContentType())
		} else {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s %s: expected %d, got %d: %s", method, path, want, rec.Code, rec.Body.String())
		}
		return rec
	}
	count := func(t *testing.T, sql string, want int64) {
		t.Helper()
		var got int64
		if err := tx.Raw(sql).Scan(&got).Error; err != nil || got != want {
			t.Errorf("%s: got %d want %d; %v", sql, got, want, err)
		}
	}
	isolated := func(t *testing.T, run func()) {
		t.Helper()
		exec(t, "SAVEPOINT editor_auth_case")
		defer func() {
			if err := tx.Exec("ROLLBACK TO SAVEPOINT editor_auth_case").Error; err != nil {
				t.Error(err)
			}
			if err := tx.Exec("RELEASE SAVEPOINT editor_auth_case").Error; err != nil {
				t.Error(err)
			}
			entries, err := os.ReadDir(archiveRoot)
			if err != nil {
				t.Error(err)
				return
			}
			for _, entry := range entries {
				if err := os.RemoveAll(filepath.Join(archiveRoot, entry.Name())); err != nil {
					t.Error(err)
				}
			}
		}()
		run()
	}
	unchanged := func(t *testing.T) {
		t.Helper()
		count(t, "SELECT count(*) FROM manual_overrides", 0)
		count(t, "SELECT count(*) FROM gtfs_reconciliation_runs", 2)
		count(t, "SELECT count(*) FROM gtfs_reconciliation_decisions", 0)
		count(t, "SELECT count(*) FROM gtfs_reconciliation_applications", 0)
		count(t, "SELECT count(*) FROM network_route_assignment_events", 0)
		count(t, "SELECT count(*) FROM network_route_assignments WHERE revision <> 1 OR revoked_at IS NOT NULL", 0)
		count(t, "SELECT count(*) FROM network_route_assignments", 2)
		count(t, "SELECT count(*) FROM gtfs_import_jobs", 2)
		count(t, "SELECT count(*) FROM feed_versions WHERE active", 0)
		entries, err := os.ReadDir(archiveRoot)
		if err != nil || len(entries) != 0 {
			t.Errorf("forbidden request created archive data: %d entries, %v", len(entries), err)
		}
	}

	const base = "/admin/networks/network-rge"
	const other = "/admin/networks/network-other"
	const src = base + "/versions/source-1"
	const otherSrc = other + "/versions/other-source"
	const correction = `{"routeId":"R1","tripId":"T1","stopId":"S1","lat":49.0,"lng":6.703,"expectedRevision":0}`
	const change = `{"expectedRevision":1,"reason":"Scope fixture"}`
	const assignment = `{"routeId":"R1","operatorId":"operator-1","depotId":"depot-3"}`
	const decision = `{"action":"keep_manual","expectedRevision":0}`

	type endpoint struct{ name, method, path, body string }
	reads := func(prefix, versionPath, runID, jobID string) []endpoint {
		return []endpoint{
			{"versions", "GET", prefix + "/versions", ""},
			{"routes", "GET", versionPath + "/routes", ""},
			{"trips", "GET", versionPath + "/trips?route_id=R1", ""},
			{"circuit", "GET", versionPath + "/circuit?route_id=R1&trip_id=T1", ""},
			{"assignments", "GET", versionPath + "/assignments", ""},
			{"assignment-options", "GET", prefix + "/assignment-options", ""},
			{"assignment-history", "GET", prefix + "/assignments/assignment-1/history", ""},
			{"reconciliations", "GET", versionPath + "/reconciliations", ""},
			{"reconciliation-detail", "GET", prefix + "/reconciliations/" + runID, ""},
			{"imports", "GET", prefix + "/imports", ""},
			{"import-detail", "GET", prefix + "/imports/" + jobID, ""},
		}
	}
	writes := func(prefix, versionPath, runID string) []endpoint {
		return []endpoint{
			{"correction", "PATCH", versionPath + "/circuit/stops/position", correction},
			{"create-assignment", "POST", versionPath + "/assignments", assignment},
			{"revoke-assignment", "POST", prefix + "/assignments/assignment-1/revoke", change},
			{"restore-assignment", "POST", versionPath + "/assignments/assignment-1/restore", change},
			{"create-reconciliation", "POST", versionPath + "/reconciliations", ""},
			{"decision", "POST", prefix + "/reconciliations/" + runID + "/items/missing-item/decisions", decision},
			{"apply", "POST", prefix + "/reconciliations/" + runID + "/apply", `{"expectedDecisions":[]}`},
			{"import-upload", "POST", prefix + "/imports", "<fixture-zip>"},
		}
	}

	t.Run("network-list-scope", func(t *testing.T) {
		for _, role := range []struct {
			name, bearer string
			want         int
			ids          []string
		}{
			{"anonymous", "", 401, nil},
			{"operator", operator, 200, nil},
			{"publisher", publisher, 200, []string{"network-rge"}},
			{"editor", editor, 200, []string{"network-rge"}},
			{"superadmin", superadmin, 200, []string{"network-rge", "network-other"}},
			{"missing-account", missing, 403, nil},
		} {
			t.Run(role.name, func(t *testing.T) {
				rec := request(t, role.bearer, "GET", "/admin/networks", "", role.want)
				if rec.Code != 200 || role.want != 200 {
					return
				}
				var envelope struct {
					Data []NetworkSummary `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
					t.Fatal(err)
				}
				if len(envelope.Data) != len(role.ids) {
					t.Errorf("expected networks %v, got %s", role.ids, rec.Body.String())
				}
				for _, item := range envelope.Data {
					found := false
					for _, allowed := range role.ids {
						found = found || item.ID == allowed
					}
					if !found {
						t.Errorf("network outside authorized scope: %s", item.ID)
					}
				}
			})
		}
	})

	for _, role := range []struct {
		name, bearer, prefix, version, runID, jobID string
		want                                        int
		denyReads                                   bool
	}{
		{"anonymous", "", base, src, run.ID, "job-rge", 401, true},
		{"operator", operator, base, src, run.ID, "job-rge", 403, true},
		{"publisher-no-draft-writes", publisher, base, src, run.ID, "job-rge", 403, false},
		{"publisher-wrong-network", publisher, other, otherSrc, otherRun.ID, "job-other", 403, true},
		{"editor-wrong-network", editor, other, otherSrc, otherRun.ID, "job-other", 403, true},
		{"missing-account", missing, base, src, run.ID, "job-rge", 403, true},
	} {
		t.Run(role.name, func(t *testing.T) {
			endpoints := writes(role.prefix, role.version, role.runID)
			if role.denyReads {
				endpoints = append(reads(role.prefix, role.version, role.runID, role.jobID), endpoints...)
			}
			for _, e := range endpoints {
				t.Run(e.name, func(t *testing.T) {
					isolated(t, func() {
						request(t, role.bearer, e.method, e.path, e.body, role.want)
						unchanged(t)
					})
				})
			}
		})
	}

	t.Run("publisher-and-editor-read-own-network", func(t *testing.T) {
		for _, bearer := range []string{publisher, editor, superadmin} {
			for _, e := range reads(base, src, run.ID, "job-rge") {
				// The catalog history may be empty, but access is authorized.
				request(t, bearer, e.method, e.path, e.body, 200)
			}
		}
		request(t, superadmin, "GET", other+"/versions", "", 200)
		request(t, superadmin, "GET", other+"/imports/job-other", "", 200)
	})
	t.Run("circuit-editability-matches-grant", func(t *testing.T) {
		for _, test := range []struct {
			bearer  string
			canEdit bool
		}{{publisher, false}, {editor, true}, {superadmin, true}} {
			rec := request(t, test.bearer, "GET", src+"/circuit?route_id=R1&trip_id=T1", "", 200)
			if rec.Code != 200 {
				continue
			}
			var envelope struct {
				Data VersionCircuit `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if len(envelope.Data.Stops) != 2 {
				t.Fatalf("expected two circuit stops, got %d", len(envelope.Data.Stops))
			}
			for _, stop := range envelope.Data.Stops {
				if stop.CanEdit != test.canEdit {
					t.Errorf("stop %s: canEdit=%v want %v", stop.StopID, stop.CanEdit, test.canEdit)
				}
			}
		}
	})
	t.Run("editor-is-not-publisher", func(t *testing.T) {
		request(t, editor, "GET", base+"/publications/sources/source-1", "", 403)
		request(t, publisher, "GET", base+"/publications/sources/source-1", "", 200)
	})
	t.Run("editor-allowed-mutations", func(t *testing.T) {
		isolated(t, func() {
			request(t, editor, "PATCH", src+"/circuit/stops/position", correction, 200)
			count(t, "SELECT count(*) FROM manual_overrides", 1)
			request(t, editor, "POST", base+"/assignments/assignment-1/revoke", change, 200)
			count(t, "SELECT count(*) FROM network_route_assignments WHERE id='assignment-1' AND revoked_by='editor'", 1)
			request(t, editor, "POST", src+"/assignments/assignment-1/restore", `{"expectedRevision":2,"reason":"Scope fixture restore"}`, 200)
			count(t, "SELECT count(*) FROM network_route_assignments WHERE id='assignment-1' AND revision=3 AND revoked_at IS NULL", 1)
			request(t, editor, "POST", src+"/assignments", assignment, 201)
			count(t, "SELECT count(*) FROM network_route_assignments WHERE depot_id='depot-3' AND created_by='editor'", 1)
			request(t, editor, "POST", src+"/reconciliations", "", 201)
			count(t, "SELECT count(*) FROM gtfs_reconciliation_runs WHERE requested_by='editor'", 1)
			request(t, editor, "POST", base+"/imports", "<fixture-zip>", 202)
			count(t, "SELECT count(*) FROM gtfs_import_jobs WHERE requested_by='editor' AND status='pending'", 1)
		})
	})
	t.Run("superadmin-allowed-cross-network-import", func(t *testing.T) {
		isolated(t, func() {
			request(t, superadmin, "POST", other+"/imports", "<fixture-zip>", 202)
			count(t, "SELECT count(*) FROM gtfs_import_jobs WHERE requested_by='superadmin' AND network_id='network-other' AND status='pending'", 1)
		})
	})
	t.Run("revoked-editor-same-token", func(t *testing.T) {
		isolated(t, func() {
			request(t, editor, "GET", base+"/versions", "", 200)
			exec(t, "DELETE FROM network_editor_grants WHERE admin_user_id='editor'")
			// Simulate a request that passed the early gate before revocation.
			called := false
			_, err := networkaccess.EditorWrite(context.Background(), tx, "editor", "network-rge", func(*gorm.DB) (*bool, error) {
				called = true
				value := true
				return &value, nil
			})
			if !errors.Is(err, networkaccess.ErrForbidden) || called {
				t.Fatalf("transactional guard failed: called=%v err=%v", called, err)
			}
			request(t, editor, "GET", base+"/versions", "", 403)
			request(t, editor, "PATCH", src+"/circuit/stops/position", correction, 403)
			request(t, editor, "POST", base+"/imports", "<fixture-zip>", 403)
			unchanged(t)
		})
	})
}
