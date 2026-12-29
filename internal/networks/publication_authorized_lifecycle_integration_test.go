package networks

import (
	"context"
	"encoding/json"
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
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"gorm.io/gorm"
)

// Exercise the real network router, JWT verification, grant administration,
// publication permissions and the complete operational lifecycle together.
// All simulated publications occur in optiligne_test in a rollback transaction.
func TestAuthorizedPublicationLifecycleAPIIntegration(t *testing.T) {
	tx := openPublicationSourceHTTPFixture(t)
	seedPublicationHTTPRoute(t, tx, "rge:1001")
	exec := func(query string, args ...any) {
		t.Helper()
		if err := tx.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	count := func(want int64, query string, args ...any) {
		t.Helper()
		var got int64
		if err := tx.Raw(query, args...).Scan(&got).Error; err != nil || got != want {
			t.Fatalf("%s: got %d want %d; %v", query, got, want, err)
		}
	}
	exec("ALTER TABLE networks ADD COLUMN enabled boolean NOT NULL DEFAULT true, ADD COLUMN timezone varchar(64) NOT NULL DEFAULT 'Europe/Paris'")
	exec("CREATE UNIQUE INDEX ux_activation_http_active ON feed_versions(network_id) WHERE network_id IS NOT NULL AND active")
	exec("UPDATE calendars SET start_date='20000101',end_date='20991231' WHERE feed_version_id='source-1'")
	exec(`INSERT INTO feed_versions(id,network_id,checksum,active) VALUES ('legacy',NULL,'legacy-checksum',true)`)
	for _, table := range []struct{ name, columns string }{
		{"agencies", "agency_id,name,timezone"},
		{"routes", "route_id,agency_id,short_name,long_name,route_type"},
		{"trips", "trip_id,route_id,service_id,shape_id,headsign,direction_id"},
		{"stops", "stop_id,name,lat,lon"},
		{"shapes", "shape_id,geom"},
		{"stop_times", "trip_id,stop_id,stop_sequence,arrival_sec,departure_sec,shape_dist"},
		{"stop_fracs", "trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name"},
		{"calendars", "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date"},
	} {
		exec(fmt.Sprintf("INSERT INTO %s(id,feed_version_id,%s) SELECT replace(gen_random_uuid()::text,'-',''),'legacy',%s FROM %s WHERE feed_version_id='source-1'",
			table.name, table.columns, table.columns, table.name))
	}
	exec("UPDATE routes SET route_id='1001' WHERE feed_version_id='legacy'")
	exec("UPDATE trips SET route_id='1001' WHERE feed_version_id='legacy'")
	exec(`INSERT INTO route_assignments(id,feed_version_id,operator_id,depot_id,route_id)
		VALUES ('legacy-assignment','legacy','operator-1','depot-1','1001')`)
	for _, migrate := range []func(*gorm.DB) error{models.MigrateFeedPublicationActivations, models.MigrateLegacyPublicationRecovery} {
		if err := migrate(tx); err != nil {
			t.Fatal(err)
		}
	}

	exec(`CREATE TABLE admin_users (
		id varchar(32) PRIMARY KEY,
		email varchar(255) UNIQUE,
		password_hash varchar(255),
		operator_code varchar(64),
		depot_code varchar(64),
		created_at timestamptz,
		updated_at timestamptz
	)`)
	for _, account := range []string{"operator", "publisher", "superadmin"} {
		exec("INSERT INTO admin_users(id,email,operator_code,depot_code) VALUES (?,?,?,?)",
			account, account+"@example.invalid", "same-operator", "same-depot")
	}
	for _, migrate := range []func(*gorm.DB) error{models.MigratePublicationAuthorization, models.MigratePublicationGrantEvents} {
		if err := migrate(tx); err != nil {
			t.Fatal(err)
		}
	}
	// The initial global administrator is provisioned out of band, not via HTTP.
	exec("INSERT INTO publication_superadmins VALUES ('superadmin')")

	const secret = "authorized-lifecycle-fixture-access-secret"
	svc, err := auth.NewService(auth.NewRepository(tx), &config.Config{
		JWTAccessSecret: secret, JWTRefreshSecret: "authorized-lifecycle-fixture-refresh-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewHandler(NewRepository(tx), svc).WithVersionCatalog(NewVersionCatalog(tx)).RegisterRoutes(router)
	tokens := make(map[string]string)
	for _, account := range []string{"operator", "publisher", "superadmin"} {
		now := time.Now().Unix()
		value, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{
			Sub: account, Typ: "access", JTI: "authorized-lifecycle-" + account,
			OperatorCode: "same-operator", DepotCode: "same-depot",
			Iat: now, Exp: now + 900,
		}).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		tokens[account] = value
	}
	actor := "superadmin"
	const path = "/admin/networks/network-rge/publications"
	const source = path + "/sources/source-1"
	request := func(method, url string, body any, want int) []byte {
		t.Helper()
		var raw []byte
		if body != nil {
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, url, strings.NewReader(string(raw)))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+tokens[actor])
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: expected %d, got %d: %s", method, url, want, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	state := func(want string, rev int64, active, legacy string) {
		t.Helper()
		var out struct {
			Data publications.PublicationState `json:"data"`
		}
		if err := json.Unmarshal(request(http.MethodGet, path, nil, 200), &out); err != nil {
			t.Fatal(err)
		}
		e := out.Data
		match := func(p *string, s string) bool { return (p == nil && s == "") || (p != nil && *p == s) }
		if e.Status != want || e.Revision != rev || !match(e.ActiveEffectiveVersionID, active) ||
			!match(e.GlobalActiveLegacyVersionID, legacy) || e.GlobalActiveLegacyRetired != (want == "legacy_recovery") {
			t.Fatalf("unexpected state: %+v", e)
		}
	}
	build := func() publicationBuildReceipt {
		t.Helper()
		var preflight struct {
			Data publicationPreflightResponse `json:"data"`
		}
		if err := json.Unmarshal(request(http.MethodGet, source+"/preflight", nil, 200), &preflight); err != nil {
			t.Fatal(err)
		}
		if !preflight.Data.ReadyForPreparation {
			t.Fatalf("fixture blocked: %+v", preflight.Data)
		}
		var out struct {
			Data publicationBuildReceipt `json:"data"`
		}
		if err := json.Unmarshal(request(http.MethodPost, source+"/build", map[string]any{
			"expectedFingerprint": preflight.Data.PreparationFingerprint,
		}, 200), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}
	command := func(build publicationBuildReceipt, rev int64) map[string]any {
		return map[string]any{"expectedFingerprint": build.Fingerprint, "expectedRevision": rev, "reason": "Reviewed operation", "confirmed": true}
	}
	action := func(build publicationBuildReceipt, operation string, body map[string]any, want int, revision int64, kind string) {
		t.Helper()
		raw := request(http.MethodPost, path+"/builds/"+build.EffectiveVersionID+"/"+operation, body, want)
		if want != 201 {
			return
		}
		var out struct {
			Data publications.PublicationEventView `json:"data"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		e := out.Data
		if e.ID == "" || e.NetworkID != "network-rge" || e.EffectiveVersionID != build.EffectiveVersionID ||
			e.Fingerprint != build.Fingerprint || e.Revision != revision || e.Action != kind || e.RequestedBy != actor {
			t.Fatalf("unexpected event: %s", raw)
		}
	}
	// Only the superadmin can delegate access. Existing JWTs acquire new
	// scoped rights without refresh or any global elevation.
	actor = "publisher"
	request(http.MethodGet, source, nil, 403)
	request(http.MethodPost, path+"/grants", map[string]any{
		"adminUserId": "publisher", "reason": "Self elevation",
	}, 403)
	actor = "operator"
	request(http.MethodGet, source, nil, 403)
	actor = "superadmin"
	state("unpublished", 0, "", "legacy")
	request(http.MethodPost, path+"/grants", map[string]any{
		"adminUserId": "publisher", "reason": "Operational delegation",
	}, 201)
	actor = "publisher"
	request(http.MethodGet, "/admin/networks/network-other/publications/sources/other-source", nil, 403)
	request(http.MethodPost, source+"/review", map[string]any{
		"expectedChecksum": "source-checksum", "status": "approved", "reason": "Provider verified",
	}, 201)
	first := build()
	if first.RequestedBy != "publisher" {
		t.Fatalf("unexpected build actor: %+v", first)
	}
	count(1, "SELECT count(*) FROM network_feed_source_reviews WHERE reviewed_by='publisher'")
	a := command(first, 0)
	a["expectedPreviousVersionId"] = nil
	a["confirmed"] = false
	action(first, "activate", a, 400, 0, "")
	a["confirmed"] = true
	a["expectedFingerprint"] = strings.Repeat("0", 64)
	action(first, "activate", a, 409, 0, "")
	a["expectedFingerprint"] = first.Fingerprint
	// A scoped publisher may publish this network while legacy stays active.
	// Roll back the isolated branch so the existing global recovery tests
	// still begin with an unpublished network.
	if err := tx.SavePoint("progressive_publisher").Error; err != nil {
		t.Fatal(err)
	}
	action(first, "activate", a, 201, 1, "activated")
	state("active", 1, first.EffectiveVersionID, "legacy")
	count(1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND active AND legacy_retired_at IS NULL")
	if err := tx.RollbackTo("progressive_publisher").Error; err != nil {
		t.Fatal(err)
	}
	a["retireLegacyVersionId"] = "legacy"
	action(first, "activate", a, 403, 0, "")
	actor = "operator"
	action(first, "activate", a, 403, 0, "")
	count(0, "SELECT count(*) FROM network_publication_events")
	actor = "superadmin"
	state("unpublished", 0, "", "legacy")
	action(first, "activate", a, 201, 1, "activated")
	state("active", 1, first.EffectiveVersionID, "")
	action(first, "activate", a, 409, 0, "")

	recover := command(first, 1)
	recover["legacyVersionId"] = "wrong-legacy"
	action(first, "restore-legacy", recover, 409, 0, "")
	recover["legacyVersionId"] = "legacy"
	actor = "publisher"
	action(first, "restore-legacy", recover, 403, 0, "")
	count(1, "SELECT count(*) FROM network_publication_events")
	actor = "superadmin"
	action(first, "restore-legacy", recover, 201, 2, "legacy_restored")
	state("legacy_recovery", 2, "", "legacy")
	count(1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND active AND legacy_retired_at IS NOT NULL")

	if _, err := assignments.NewRepository(tx).Revoke(context.Background(), "network-rge", "assignment-2", "admin-1", "Change reviewed draft", 1); err != nil {
		t.Fatal(err)
	}
	actor = "publisher"
	second := build()
	if second.RequestedBy != "publisher" {
		t.Fatalf("unexpected second build actor: %+v", second)
	}
	if second.EffectiveVersionID == first.EffectiveVersionID {
		t.Fatal("draft must create a new build")
	}
	resume := command(second, 2)
	resume["expectedPreviousVersionId"] = first.EffectiveVersionID
	action(second, "activate", resume, 409, 0, "")
	resume["resumeLegacyVersionId"] = "legacy"
	action(second, "activate", resume, 403, 0, "")
	count(2, "SELECT count(*) FROM network_publication_events")
	actor = "superadmin"
	action(second, "activate", resume, 201, 3, "activated")
	state("active", 3, second.EffectiveVersionID, "")

	back := command(first, 3)
	back["expectedCurrentVersionId"] = second.EffectiveVersionID
	// Revocation after a valid build and valid rollback context must stop the
	// same JWT from submitting the already-prepared command.
	request(http.MethodPost, path+"/grants/publisher/revoke", map[string]any{
		"reason": "Delegation expired",
	}, 200)
	actor = "publisher"
	action(first, "rollback", back, 403, 0, "")
	request(http.MethodGet, path, nil, 403)
	count(3, "SELECT count(*) FROM network_publication_events")
	actor = "superadmin"
	state("active", 3, second.EffectiveVersionID, "")
	request(http.MethodPost, path+"/grants", map[string]any{
		"adminUserId": "publisher", "reason": "Delegation renewed",
	}, 201)
	actor = "publisher"
	action(first, "rollback", back, 201, 4, "rolled_back")
	state("active", 4, first.EffectiveVersionID, "")
	action(first, "rollback", back, 409, 0, "")
	count(4, "SELECT count(*) FROM network_publication_events")
	count(3, "SELECT count(*) FROM network_publication_events WHERE requested_by='superadmin'")
	count(1, "SELECT count(*) FROM network_publication_events WHERE requested_by='publisher' AND action='rolled_back'")
	count(0, "SELECT count(*) FROM network_publication_events WHERE requested_by='operator'")
	count(3, "SELECT count(*) FROM network_publication_grant_events WHERE requested_by='superadmin' AND admin_user_id='publisher'")
	count(2, "SELECT count(*) FROM network_publication_grant_events WHERE action='granted'")
	count(1, "SELECT count(*) FROM network_publication_grant_events WHERE action='revoked'")
	count(2, "SELECT count(*) FROM network_publication_builds")
	count(1, "SELECT count(*) FROM feed_versions WHERE active")
	count(1, "SELECT count(*) FROM feed_versions WHERE id='legacy' AND NOT active AND legacy_retired_at IS NOT NULL")
	count(2, "SELECT count(*) FROM route_assignments WHERE feed_version_id=?", first.EffectiveVersionID)
	count(1, "SELECT count(*) FROM route_assignments WHERE feed_version_id=?", second.EffectiveVersionID)
	count(1, "SELECT count(*) FROM network_route_assignments WHERE id='assignment-2' AND revision=2 AND revoked_at IS NOT NULL")
	var history struct {
		Data publications.PublicationPage[publications.PublicationEventView] `json:"data"`
	}
	if err := json.Unmarshal(request(http.MethodGet, path+"/history", nil, 200), &history); err != nil {
		t.Fatal(err)
	}
	items := history.Data.Items
	if len(items) != 4 || items[0].Action != "rolled_back" || items[1].ResumedLegacyVersionID == nil ||
		*items[1].ResumedLegacyVersionID != "legacy" || items[2].RestoredLegacyVersionID == nil ||
		*items[2].RestoredLegacyVersionID != "legacy" || items[3].RetiredLegacyVersionID == nil ||
		*items[3].RetiredLegacyVersionID != "legacy" {
		t.Fatalf("incorrect audit trail: %+v", items)
	}
}
