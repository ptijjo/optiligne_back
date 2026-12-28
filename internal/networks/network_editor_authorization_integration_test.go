package networks

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	t.Run("authorized-network-foreign-resource-identifiers", func(t *testing.T) {
		isolated(t, func() {
			// Real foreign resources, not invented missing IDs. Distinct GTFS
			// identifiers also verify scoping when the URL version is local.
			for _, sql := range []string{
				`INSERT INTO feed_versions(id,network_id,checksum,active) VALUES
					('other-target','network-other','other-target-checksum',false)`,
				`INSERT INTO routes(id,feed_version_id,route_id,agency_id,short_name,long_name,route_type) VALUES
					('other-route','other-source','R-OTHER','A1','Other','Foreign line',3)`,
				`INSERT INTO trips(id,feed_version_id,trip_id,route_id,service_id,shape_id,headsign,direction_id) VALUES
					('other-trip','other-source','T-OTHER','R-OTHER','WK','SH-OTHER','Foreign destination',0)`,
				`INSERT INTO stops(id,feed_version_id,stop_id,name,lat,lon) VALUES
					('foreign-stop-1','other-source','S-OTHER','Foreign stop',49.0,6.702),
					('foreign-stop-2','other-source','S-OTHER2','Foreign stop 2',49.0,6.708),
					('foreign-target-stop','other-target','S-OTHER','Foreign changed stop',49.8,6.8),
					('own-target-stop','source-test','S1','Own changed stop',49.8,6.8)`,
				`INSERT INTO shapes(id,feed_version_id,shape_id,geom) VALUES
					('other-shape','other-source','SH-OTHER',ST_GeomFromText('LINESTRING(6.7 49,6.71 49)',4326))`,
				`INSERT INTO stop_times(id,feed_version_id,trip_id,stop_id,stop_sequence,arrival_sec,departure_sec,shape_dist) VALUES
					('other-time-1','other-source','T-OTHER','S-OTHER',1,90000,90030,100),
					('other-time-2','other-source','T-OTHER','S-OTHER2',2,90100,90110,500)`,
				`INSERT INTO network_route_assignments
					(id,network_id,route_id,operator_id,depot_id,created_by,created_at,updated_at,revision,revoked_at,revoked_by)
					VALUES
					('assignment-other','network-other','R-OTHER','operator-1','depot-1','fixture',now(),now(),1,NULL,NULL),
					('assignment-other-revoked','network-other','R-OTHER','operator-1','depot-2','fixture',now(),now(),2,now(),'fixture')`,
			} {
				exec(t, sql)
			}
			const foreignCorrection = `{"routeId":"R-OTHER","tripId":"T-OTHER","stopId":"S-OTHER","lat":49.0,"lng":6.703,"expectedRevision":0}`
			const restoreChange = `{"expectedRevision":2,"reason":"Scope fixture restore"}`
			const foreignAssignment = `{"routeId":"R-OTHER","operatorId":"operator-1","depotId":"depot-3"}`
			const absentAssignment = `{"routeId":"R-MISSING","operatorId":"operator-1","depotId":"depot-3"}`
			const foreignStop = `{"routeId":"R1","tripId":"T1","stopId":"S-OTHER","lat":49.0,"lng":6.703,"expectedRevision":0}`
			const absentStop = `{"routeId":"R1","tripId":"T1","stopId":"S-MISSING","lat":49.0,"lng":6.703,"expectedRevision":0}`
			const applyEmpty = `{"expectedDecisions":[]}`

			// Positive controls: foreign resources really are accessible to a
			// global actor using the correct network URL.
			request(t, superadmin, "GET", otherSrc+"/routes", "", 200)
			request(t, superadmin, "GET", otherSrc+"/trips?route_id=R-OTHER", "", 200)
			request(t, superadmin, "GET", otherSrc+"/circuit?route_id=R-OTHER&trip_id=T-OTHER", "", 200)
			request(t, superadmin, "GET", other+"/assignments/assignment-other/history", "", 200)
			request(t, superadmin, "GET", other+"/imports/job-other", "", 200)

			// Prepare actual conflicts in both networks through the production
			// HTTP write gates, then obtain their real run/item identifiers.
			request(t, editor, "PATCH", src+"/circuit/stops/position", correction, 200)
			request(t, superadmin, "PATCH", otherSrc+"/circuit/stops/position", foreignCorrection, 200)
			request(t, editor, "POST", base+"/versions/source-test/reconciliations", "", 201)
			request(t, superadmin, "POST", other+"/versions/other-target/reconciliations", "", 201)
			request(t, editor, "POST", base+"/assignments/assignment-2/revoke", change, 200)
			conflict := func(networkID, versionID string) (models.GTFSReconciliationRun, models.GTFSReconciliationItem) {
				t.Helper()
				var r models.GTFSReconciliationRun
				var item models.GTFSReconciliationItem
				if err := tx.Where("network_id = ? AND target_version_id = ?", networkID, versionID).Take(&r).Error; err != nil {
					t.Fatal(err)
				}
				if err := tx.Where("network_id = ? AND run_id = ?", networkID, r.ID).Take(&item).Error; err != nil {
					t.Fatal(err)
				}
				if item.Status != string(overrides.ReconciliationConflict) {
					t.Fatalf("expected a real conflict in %s, got %s", networkID, item.Status)
				}
				return r, item
			}
			localRun, localItem := conflict("network-rge", "source-test")
			foreignRun, foreignItem := conflict("network-other", "other-target")
			localReport := base + "/reconciliations/" + localRun.ID
			foreignReport := base + "/reconciliations/" + foreignRun.ID
			absentReport := base + "/reconciliations/missing-run"
			request(t, superadmin, "GET", other+"/reconciliations/"+foreignRun.ID, "", 200)

			// Snapshot complete rows, not just counts: revisions, ownership and
			// attribution must remain unchanged after every rejected request.
			snapshot := func(t *testing.T) string {
				t.Helper()
				var state strings.Builder
				for _, table := range []string{
					"feed_versions", "stops", "manual_overrides",
					"network_route_assignments", "network_route_assignment_events",
					"gtfs_reconciliation_runs", "gtfs_reconciliation_items",
					"gtfs_reconciliation_decisions", "gtfs_reconciliation_applications",
					"gtfs_reconciliation_application_items", "gtfs_import_jobs",
				} {
					var rows string
					query := "SELECT COALESCE(jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x)::text), '[]'::jsonb)::text FROM " + table + " x"
					if err := tx.Raw(query).Scan(&rows).Error; err != nil {
						t.Fatal(err)
					}
					state.WriteString(table)
					state.WriteString(rows)
				}
				return state.String()
			}
			before := snapshot(t)
			noMutation := func(t *testing.T) {
				t.Helper()
				if after := snapshot(t); after != before {
					t.Error("rejected cross-scope command changed fixture rows")
				}
				entries, err := os.ReadDir(archiveRoot)
				if err != nil || len(entries) != 0 {
					t.Errorf("rejected request created archive data: %d entries, %v", len(entries), err)
				}
			}

			wrongVersion := base + "/versions/other-source"
			missingVersion := base + "/versions/missing-version"
			type probe struct {
				name, method, foreignPath, absentPath, foreignBody, absentBody string
			}
			probes := []probe{
				{"foreign-version-routes", "GET", wrongVersion + "/routes", missingVersion + "/routes", "", ""},
				{"foreign-version-trips", "GET", wrongVersion + "/trips?route_id=R-OTHER", missingVersion + "/trips?route_id=R-OTHER", "", ""},
				{"foreign-version-circuit", "GET", wrongVersion + "/circuit?route_id=R-OTHER&trip_id=T-OTHER", missingVersion + "/circuit?route_id=R-OTHER&trip_id=T-OTHER", "", ""},
				{"foreign-version-assignments", "GET", wrongVersion + "/assignments", missingVersion + "/assignments", "", ""},
				{"foreign-version-reconciliations", "GET", wrongVersion + "/reconciliations", missingVersion + "/reconciliations", "", ""},
				{"foreign-route", "GET", src + "/trips?route_id=R-OTHER", src + "/trips?route_id=R-MISSING", "", ""},
				{"foreign-trip", "GET", src + "/circuit?route_id=R1&trip_id=T-OTHER", src + "/circuit?route_id=R1&trip_id=T-MISSING", "", ""},
				{"foreign-assignment-history", "GET", base + "/assignments/assignment-other/history", base + "/assignments/missing-assignment/history", "", ""},
				{"foreign-run", "GET", foreignReport, absentReport, "", ""},
				{"foreign-import", "GET", base + "/imports/job-other", base + "/imports/missing-job", "", ""},
				{"foreign-version-correction", "PATCH", wrongVersion + "/circuit/stops/position", missingVersion + "/circuit/stops/position", foreignCorrection, foreignCorrection},
				{"foreign-stop-correction", "PATCH", src + "/circuit/stops/position", src + "/circuit/stops/position", foreignStop, absentStop},
				{"foreign-version-create-assignment", "POST", wrongVersion + "/assignments", missingVersion + "/assignments", foreignAssignment, foreignAssignment},
				{"foreign-route-create-assignment", "POST", src + "/assignments", src + "/assignments", foreignAssignment, absentAssignment},
				{"foreign-assignment-revoke", "POST", base + "/assignments/assignment-other/revoke", base + "/assignments/missing-assignment/revoke", change, change},
				{"foreign-assignment-restore", "POST", src + "/assignments/assignment-other-revoked/restore", src + "/assignments/missing-assignment/restore", restoreChange, restoreChange},
				{"foreign-version-restore", "POST", wrongVersion + "/assignments/assignment-2/restore", missingVersion + "/assignments/assignment-2/restore", restoreChange, restoreChange},
				{"foreign-version-create-run", "POST", wrongVersion + "/reconciliations", missingVersion + "/reconciliations", "", ""},
				{"foreign-run-decision", "POST", foreignReport + "/items/" + foreignItem.ID + "/decisions", absentReport + "/items/" + foreignItem.ID + "/decisions", decision, decision},
				{"foreign-item-decision", "POST", localReport + "/items/" + foreignItem.ID + "/decisions", localReport + "/items/missing-item/decisions", decision, decision},
				{"foreign-run-apply", "POST", foreignReport + "/apply", absentReport + "/apply", applyEmpty, applyEmpty},
			}
			for _, e := range probes {
				t.Run(e.name, func(t *testing.T) {
					bearers := []string{editor, superadmin}
					if e.method == "GET" {
						bearers = append(bearers, publisher)
					}
					for _, bearer := range bearers {
						foreignResponse := request(t, bearer, e.method, e.foreignPath, e.foreignBody, 404)
						absentResponse := request(t, bearer, e.method, e.absentPath, e.absentBody, 404)
						if foreignResponse.Body.String() != absentResponse.Body.String() {
							t.Errorf("foreign resource existence leaked: %s vs %s", foreignResponse.Body.String(), absentResponse.Body.String())
						}
						noMutation(t)
					}
				})
			}

			t.Run("editor-can-decide-and-apply-own-conflict", func(t *testing.T) {
				request(t, editor, "POST", localReport+"/items/"+localItem.ID+"/decisions", decision, 201)
				var recorded models.GTFSReconciliationDecision
				if err := tx.Where("network_id = ? AND run_id = ? AND item_id = ?", "network-rge", localRun.ID, localItem.ID).
					Take(&recorded).Error; err != nil || recorded.RequestedBy != "editor" || recorded.Revision != 1 {
					t.Fatalf("own decision was not recorded by editor: %+v, %v", recorded, err)
				}
				before = snapshot(t)
				foreignChoice := fmt.Sprintf(`{"expectedDecisions":[{"itemId":%q,"revision":1}]}`, foreignItem.ID)
				absentChoice := `{"expectedDecisions":[{"itemId":"missing-item","revision":1}]}`
				foreignResponse := request(t, editor, "POST", localReport+"/apply", foreignChoice, 409)
				absentResponse := request(t, editor, "POST", localReport+"/apply", absentChoice, 409)
				if foreignResponse.Body.String() != absentResponse.Body.String() {
					t.Error("foreign application decision leaked existence")
				}
				noMutation(t)

				validChoice := fmt.Sprintf(`{"expectedDecisions":[{"itemId":%q,"revision":1}]}`, localItem.ID)
				request(t, editor, "POST", localReport+"/apply", validChoice, 201)
				var application models.GTFSReconciliationApplication
				if err := tx.Where("network_id = ? AND run_id = ?", "network-rge", localRun.ID).Take(&application).Error; err != nil ||
					application.RequestedBy != "editor" {
					t.Fatalf("own application was not recorded by editor: %+v, %v", application, err)
				}
				count(t, "SELECT count(*) FROM manual_overrides WHERE network_id='network-rge' AND base_version_id='source-test' AND revision=2 AND requested_by='editor'", 1)
				count(t, "SELECT count(*) FROM manual_overrides WHERE network_id='network-other'", 1)
				count(t, "SELECT count(*) FROM gtfs_reconciliation_decisions WHERE network_id='network-other'", 0)
				count(t, "SELECT count(*) FROM gtfs_reconciliation_applications WHERE network_id='network-other'", 0)
			})
		})
	})
}
