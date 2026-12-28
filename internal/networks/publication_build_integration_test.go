package networks

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/publications"
	"gorm.io/gorm"
)

func seedPublicationHTTPRoute(t *testing.T, tx *gorm.DB, routeID string) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if err := tx.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Real, minimal assigned route. Two depots let the draft change while
	// remaining ready, so an old fingerprint must conflict rather than reuse.
	for _, statement := range []string{
		`INSERT INTO operators(id,code,name) VALUES ('operator-1','operator','Operator')`,
		`INSERT INTO depots(id,code,operator_id,name) VALUES
			('depot-1','one','operator-1','Depot One'),
			('depot-2','two','operator-1','Depot Two')`,
		`INSERT INTO agencies(id,feed_version_id,agency_id,name,timezone) VALUES
			('agency-1','source-1','A1','Test Agency','Europe/Paris')`,
		`INSERT INTO routes(id,feed_version_id,route_id,agency_id,short_name,long_name,route_type) VALUES
			('route-1','source-1','R1','A1','L1','Assigned line',3)`,
		`INSERT INTO trips(id,feed_version_id,trip_id,route_id,service_id,shape_id,headsign,direction_id) VALUES
			('trip-1','source-1','T1','R1','WK','SH1','Destination',0)`,
		`INSERT INTO stops(id,feed_version_id,stop_id,name,lat,lon) VALUES
			('stop-1','source-1','S1','First stop',49.0,6.702),
			('stop-2','source-1','S2','Second stop',49.0,6.708)`,
		`INSERT INTO shapes(id,feed_version_id,shape_id,geom) VALUES
			('shape-1','source-1','SH1',ST_GeomFromText('LINESTRING(6.7 49,6.71 49)',4326))`,
		`INSERT INTO stop_times(id,feed_version_id,trip_id,stop_id,stop_sequence,arrival_sec,departure_sec,shape_dist) VALUES
			('time-1','source-1','T1','S1',1,90000,90030,100),
			('time-2','source-1','T1','S2',2,90100,90110,500)`,
		`INSERT INTO stop_fracs(id,feed_version_id,trip_id,stop_id,stop_sequence,frac,arrival_sec,stop_name) VALUES
			('frac-1','source-1','T1','S1',1,0.2,90000,'First stop'),
			('frac-2','source-1','T1','S2',2,0.8,90100,'Second stop')`,
		`INSERT INTO calendars(id,feed_version_id,service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date) VALUES
			('calendar-1','source-1','WK',true,true,true,true,true,false,false,'20261201','20271231')`,
		`INSERT INTO network_route_assignments(
			id,network_id,route_id,operator_id,depot_id,created_by,created_at,updated_at,revision,revoked_at,revoked_by
		) VALUES
			('assignment-1','network-rge','R1','operator-1','depot-1','admin-1',now(),now(),1,NULL,NULL),
			('assignment-2','network-rge','R1','operator-1','depot-2','admin-1',now(),now(),1,NULL,NULL)`,
	} {
		exec(strings.ReplaceAll(statement, "'R1'", "'"+routeID+"'"))
	}
}

func TestPublicationBuildAPIIntegration(t *testing.T) {
	tx := openPublicationSourceHTTPFixture(t)
	count := func(want int64, query string, args ...any) {
		t.Helper()
		var got int64
		if err := tx.Raw(query, args...).Scan(&got).Error; err != nil || got != want {
			t.Fatalf("%s: got %d want %d; %v", query, got, want, err)
		}
	}
	seedPublicationHTTPRoute(t, tx, "R1")
	gin.SetMode(gin.TestMode)
	router := gin.New()
	g := router.Group("/admin/networks")
	g.Use(func(c *gin.Context) {
		var claims auth.Claims
		claims.Sub = "admin-1"
		c.Set("auth", claims)
		c.Next()
	})
	repo := publications.NewRepository(tx)
	registerPublicationSourceRoutes(g, repo)
	registerPublicationBuildRoutes(g, repo)
	const path = "/admin/networks/network-rge/publications/sources/source-1"
	request := func(method, url, body string, want int) string {
		t.Helper()
		rec := publicationSourceRequest(router, method, url, body)
		if rec.Code != want {
			t.Fatalf("%s %s: expected %d, got %d: %s", method, url, want, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	buildBody := func(fp string) string { return `{"expectedFingerprint":"` + fp + `"}` }
	fake := strings.Repeat("a", 64)
	preflight := func() string {
		t.Helper()
		raw := request(http.MethodGet, path+"/preflight", "", 200)
		var envelope struct {
			Data publicationPreflightResponse `json:"data"`
		}
		if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
			t.Fatal(err)
		}
		if !envelope.Data.ReadyForPreparation || len(envelope.Data.PreparationFingerprint) != 64 {
			t.Fatalf("fixture should be ready: %s", raw)
		}
		return envelope.Data.PreparationFingerprint
	}
	build := func(fp string) publicationBuildReceipt {
		t.Helper()
		raw := request(http.MethodPost, path+"/build", buildBody(fp), 200)
		var envelope struct {
			Data publicationBuildReceipt `json:"data"`
		}
		if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
			t.Fatal(err)
		}
		out := envelope.Data
		if out.EffectiveVersionID == "" || out.SourceVersionID != "source-1" ||
			out.NetworkID != "network-rge" || out.Fingerprint != fp || out.RequestedBy != "admin-1" ||
			strings.Contains(raw, `"manifest"`) {
			t.Fatalf("unexpected receipt: %s", raw)
		}
		return out
	}

	// An unreviewed source must fail before any effective version is created.
	request(http.MethodPost, path+"/build", buildBody(fake), 409)
	count(0, "SELECT count(*) FROM network_publication_builds")
	request(http.MethodPost, path+"/review",
		`{"expectedChecksum":"source-checksum","status":"approved","reason":"Provider verified"}`, 201)
	fp := preflight()
	request(http.MethodPost, "/admin/networks/network-other/publications/sources/source-1/build", buildBody(fp), 404)
	request(http.MethodPost, path+"/build", buildBody(fake), 409)
	const synthetic = "/admin/networks/network-rge/publications/sources/source-test"
	request(http.MethodPost, synthetic+"/review",
		`{"expectedChecksum":"test-checksum","status":"test","reason":"Synthetic fixture"}`, 201)
	request(http.MethodPost, synthetic+"/build", buildBody(fake), 409)
	count(0, "SELECT count(*) FROM network_publication_builds")

	first := build(fp)
	count(1, "SELECT count(*) FROM network_publication_builds")
	count(1, "SELECT count(*) FROM feed_versions WHERE id=? AND sealed_at IS NOT NULL AND NOT active", first.EffectiveVersionID)
	count(2, "SELECT count(*) FROM route_assignments WHERE feed_version_id=?", first.EffectiveVersionID)
	count(2, "SELECT count(*) FROM stop_fracs WHERE feed_version_id=?", first.EffectiveVersionID)
	again := build(fp)
	if again.EffectiveVersionID != first.EffectiveVersionID || !again.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("idempotent build returned a different receipt: %+v vs %+v", again, first)
	}
	count(1, "SELECT count(*) FROM network_publication_builds")

	if _, err := assignments.NewRepository(tx).Revoke(context.Background(), "network-rge", "assignment-2",
		"admin-1", "Change reviewed draft", 1); err != nil {
		t.Fatal(err)
	}
	raw := request(http.MethodPost, path+"/build", buildBody(fp), 409)
	if !strings.Contains(raw, `"preparation_stale"`) {
		t.Fatalf("obsolete fingerprint should return stale conflict: %s", raw)
	}
	count(1, "SELECT count(*) FROM network_publication_builds")
	fp2 := preflight()
	if fp == fp2 {
		t.Fatal("draft change must change fingerprint")
	}
	second := build(fp2)
	if second.EffectiveVersionID == first.EffectiveVersionID {
		t.Fatal("changed snapshot must create a distinct build")
	}
	count(2, "SELECT count(*) FROM network_publication_builds")
	count(2, "SELECT count(*) FROM route_assignments WHERE feed_version_id=?", first.EffectiveVersionID)
	count(1, "SELECT count(*) FROM route_assignments WHERE feed_version_id=?", second.EffectiveVersionID)
	count(2, "SELECT count(*) FROM stops WHERE feed_version_id='source-1'")
	count(0, "SELECT count(*) FROM feed_versions WHERE active")
	count(2, "SELECT count(*) FROM feed_versions WHERE kind='effective' AND sealed_at IS NOT NULL AND NOT active")
}
