package networks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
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
	"github.com/ptijjo/optiligne_back/internal/catalog"
	catalogdto "github.com/ptijjo/optiligne_back/internal/catalog/dto"
	"github.com/ptijjo/optiligne_back/internal/guidance"
	guidancedto "github.com/ptijjo/optiligne_back/internal/guidance/dto"
	"github.com/ptijjo/optiligne_back/internal/importer"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/publications"
)

// Continue the import workflow with two real GTFS imports, real HTTP
// publication commands, database activation guards and a single long-lived
// guidance service. Existing sessions must retain their original data even
// when newly started sessions resolve the active publication differently.
// The synthetic releases are approved only within the isolated test schema.
func TestNetworkPublicationGuidanceWorkflowAPIIntegration(t *testing.T) {
	tx := openNetworkImportWorkflowDB(t)
	ctx := context.Background()
	create := func(value any) {
		t.Helper()
		if err := tx.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	const networkID = "publication-workflow"
	const actor = "workflow-publisher"
	create(&models.Network{ID: networkID, Code: "rge", Name: "Workflow", Timezone: "Europe/Paris", Enabled: true})
	create(&models.AdminUser{ID: actor, Email: "publication-workflow@example.invalid", OperatorCode: "operator", DepotCode: "one"})
	create(&models.Operator{ID: "workflow-op", Code: "operator", Name: "Operator"})
	create(&models.Depot{ID: "workflow-depot", Code: "one", OperatorID: "workflow-op", Name: "Depot"})
	if err := tx.Exec("INSERT INTO publication_superadmins (admin_user_id) VALUES (?)", actor).Error; err != nil {
		t.Fatal(err)
	}

	const secret = "publication-workflow-fixture-access-secret"
	authSvc, err := auth.NewService(auth.NewRepository(tx), &config.Config{
		JWTAccessSecret: secret, JWTRefreshSecret: "publication-workflow-fixture-refresh-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{
		Sub: actor, Typ: "access", JTI: "publication-workflow-token",
		OperatorCode: "operator", DepotCode: "one", Iat: now, Exp: now + 900,
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewHandler(NewRepository(tx), authSvc).WithVersionCatalog(NewVersionCatalog(tx)).RegisterRoutes(router)
	catalog.NewHandler(catalog.NewService(catalog.NewRepository(tx), "")).RegisterRoutes(router)
	guide := guidance.NewService(tx, nil, 80, "")
	guidance.NewHandler(guide).RegisterRoutes(router)

	const base = "/admin/networks/" + networkID
	const path = base + "/publications"
	request := func(method, path string, body any, want int, data any) {
		t.Helper()
		var raw []byte
		if body != nil {
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		if strings.HasPrefix(path, "/admin/") {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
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
		request(http.MethodGet, path, nil, 200, data)
	}

	importRelease := func(label string, lon float64, hour int) string {
		t.Helper()
		dir := writePublicationWorkflowGTFS(t, label, lon, hour)
		result, err := importer.ImportNetwork(ctx, tx, networkID, dir)
		if err != nil || !result.Created || result.VersionID == "" {
			t.Fatalf("real GTFS import %s: %+v / %v", label, result, err)
		}
		return result.VersionID
	}
	build := func(sourceID string) publicationBuildReceipt {
		t.Helper()
		sourcePath := path + "/sources/" + sourceID
		var source publications.SourceView
		get(sourcePath, &source)
		if source.VersionID != sourceID || source.Kind != models.FeedVersionOfficial || source.Active ||
			source.ReviewStatus != models.FeedSourceUnverified || source.Checksum == "" {
			t.Fatalf("unexpected official source: %+v", source)
		}
		request(http.MethodPost, sourcePath+"/review", map[string]any{
			"expectedChecksum": source.Checksum, "status": "approved",
			"reason": "Synthetic release approved within isolated integration test",
		}, 201, nil)
		var preflight publicationPreflightResponse
		get(sourcePath+"/preflight", &preflight)
		if !preflight.ReadyForPreparation || len(preflight.PreparationFingerprint) != 64 {
			t.Fatalf("imported source blocked by preflight: %+v", preflight)
		}
		var receipt publicationBuildReceipt
		request(http.MethodPost, sourcePath+"/build", map[string]any{
			"expectedFingerprint": preflight.PreparationFingerprint,
		}, 200, &receipt)
		if receipt.EffectiveVersionID == "" || receipt.SourceVersionID != sourceID ||
			receipt.Fingerprint != preflight.PreparationFingerprint || receipt.RequestedBy != actor {
			t.Fatalf("unexpected build: %+v", receipt)
		}
		return receipt
	}
	command := func(receipt publicationBuildReceipt, revision int64) map[string]any {
		return map[string]any{
			"expectedFingerprint": receipt.Fingerprint, "expectedRevision": revision,
			"reason": "Publication workflow integration test", "confirmed": true,
		}
	}
	action := func(receipt publicationBuildReceipt, operation string, body map[string]any, want int, revision int64) {
		t.Helper()
		var event publications.PublicationEventView
		endpoint := path + "/builds/" + receipt.EffectiveVersionID + "/" + operation
		if want != 201 {
			request(http.MethodPost, endpoint, body, want, nil)
			return
		}
		request(http.MethodPost, endpoint, body, want, &event)
		expectedAction := "activated"
		if operation == "rollback" {
			expectedAction = "rolled_back"
		}
		if event.Revision != revision || event.Action != expectedAction || event.EffectiveVersionID != receipt.EffectiveVersionID ||
			event.Fingerprint != receipt.Fingerprint || event.RequestedBy != actor || event.NetworkID != networkID {
			t.Fatalf("unexpected event: %+v", event)
		}
	}
	assertActive := func(id string, revision int64) {
		t.Helper()
		var state publications.PublicationState
		get(path, &state)
		if state.Status != "active" || state.Revision != revision ||
			state.ActiveEffectiveVersionID == nil || *state.ActiveEffectiveVersionID != id {
			t.Fatalf("unexpected publication state: %+v", state)
		}
		var active []string
		if err := tx.Table("feed_versions").Where("network_id = ? AND active", networkID).Pluck("id", &active).Error; err != nil {
			t.Fatal(err)
		}
		if len(active) != 1 || active[0] != id {
			t.Fatalf("expected one active release %s, got %v", id, active)
		}
	}

	const scopeQuery = "operator_code=operator&depot_code=one"
	const serviceDate = "2026-12-28"
	const routeID = "rge:R1"
	const tripID = "rge:T1"
	startBody := guidancedto.StartRequest{TripID: tripID, Date: serviceDate, OperatorCode: "operator", DepotCode: "one"}
	assertCatalogue := func(label string, hour int) {
		t.Helper()
		var routes []catalogdto.Route
		get("/catalog/routes?"+scopeQuery, &routes)
		if len(routes) != 1 || routes[0].ID != routeID || routes[0].ShortName != label {
			t.Fatalf("wrong active routes for %s: %+v", label, routes)
		}
		var trips []catalogdto.Trip
		get("/catalog/routes/"+routeID+"/trips?"+scopeQuery+"&date="+serviceDate, &trips)
		if len(trips) != 1 || trips[0].ID != tripID || trips[0].Headsign != label ||
			trips[0].DepartureSec != hour*3600+30 {
			t.Fatalf("wrong active timetable for %s: %+v", label, trips)
		}
		var stops []catalogdto.Stop
		get("/catalog/trips/"+tripID+"/stops?"+scopeQuery, &stops)
		if len(stops) != 2 || stops[0].StopID != "rge:S1" || stops[0].Name != label+" first" ||
			stops[0].ArrivalSec != hour*3600 || stops[1].Name != label+" second" {
			t.Fatalf("wrong active stops for %s: %+v", label, stops)
		}
	}
	start := func(label string, lon float64, hour int) guidancedto.StartResponse {
		t.Helper()
		var session guidancedto.StartResponse
		request(http.MethodPost, "/guidance/sessions", startBody, 200, &session)
		if session.SessionID == "" || session.TripID != tripID || len(session.Stops) != 2 ||
			session.Stops[0].Name != label+" first" || session.Stops[1].Name != label+" second" ||
			session.Stops[0].ArrivalSec != hour*3600 ||
			math.Abs(session.Stops[0].Frac-0.2) > 1e-6 || math.Abs(session.Stops[1].Frac-0.8) > 1e-6 ||
			session.Shape.Type != "LineString" || len(session.Shape.Coordinates) < 2 ||
			len(session.Shape.Coordinates[0]) != 2 || math.Abs(session.Shape.Coordinates[0][0]-lon) > 1e-6 {
			t.Fatalf("wrong session data for %s: %+v", label, session)
		}
		return session
	}
	assertPosition := func(session guidancedto.StartResponse, label string, lon float64) {
		t.Helper()
		// Near the middle of the original shape. The other release's shape
		// is more than 10 km away, so resolving against the active feed
		// would give an incorrect offset and next stop.
		position, err := guide.Update(ctx, session.SessionID, 49, lon+0.005)
		if err != nil || position == nil || position.State != guidancedto.StateOnRoute ||
			position.OffsetM > 10 || math.Abs(position.Frac-0.5) > 1e-6 ||
			position.NextStop != label+" second" {
			t.Fatalf("session %s no longer follows %s: %+v / %v", session.SessionID, label, position, err)
		}
	}

	firstSource := importRelease("V1", 6.7, 8)
	var assignment assignmentResponse
	request(http.MethodPost, base+"/versions/"+firstSource+"/assignments", createAssignmentRequest{
		RouteID: routeID, OperatorID: "workflow-op", DepotID: "workflow-depot",
	}, 201, &assignment)
	if assignment.ID == "" || assignment.RouteID != routeID {
		t.Fatalf("missing draft assignment: %+v", assignment)
	}
	first := build(firstSource)
	var hidden []catalogdto.Route
	get("/catalog/routes?"+scopeQuery, &hidden)
	if len(hidden) != 0 {
		t.Fatalf("prepared publication visible before activation: %+v", hidden)
	}
	request(http.MethodPost, "/guidance/sessions", startBody, 404, nil)

	activateFirst := command(first, 0)
	activateFirst["expectedPreviousVersionId"] = nil
	action(first, "activate", activateFirst, 201, 1)
	assertActive(first.EffectiveVersionID, 1)
	assertCatalogue("V1", 8)
	old := start("V1", 6.7, 8)

	secondSource := importRelease("V2", 6.9, 9)
	second := build(secondSource)
	if second.SourceVersionID == first.SourceVersionID || second.EffectiveVersionID == first.EffectiveVersionID ||
		second.Fingerprint == first.Fingerprint {
		t.Fatal("the two different releases must create independent builds")
	}
	assertActive(first.EffectiveVersionID, 1)
	assertCatalogue("V1", 8)
	activateSecond := command(second, 1)
	activateSecond["expectedPreviousVersionId"] = first.EffectiveVersionID
	action(second, "activate", activateSecond, 201, 2)
	assertActive(second.EffectiveVersionID, 2)
	assertCatalogue("V2", 9)
	fresh := start("V2", 6.9, 9)
	assertPosition(old, "V1", 6.7)
	assertPosition(fresh, "V2", 6.9)

	stale := command(first, 1)
	stale["expectedCurrentVersionId"] = second.EffectiveVersionID
	action(first, "rollback", stale, 409, 0)
	assertActive(second.EffectiveVersionID, 2)
	assertCatalogue("V2", 9)

	back := command(first, 2)
	back["expectedCurrentVersionId"] = second.EffectiveVersionID
	action(first, "rollback", back, 201, 3)
	assertActive(first.EffectiveVersionID, 3)
	assertCatalogue("V1", 8)
	restored := start("V1", 6.7, 8)
	assertPosition(old, "V1", 6.7)
	assertPosition(fresh, "V2", 6.9)
	assertPosition(restored, "V1", 6.7)

	// A refused command creates no audit event; rollback reuses the already
	// sealed V1 instead of rebuilding or mutating either effective release.
	var history publications.PublicationPage[publications.PublicationEventView]
	get(path+"/history", &history)
	if len(history.Items) != 3 || history.Items[0].Action != "rolled_back" ||
		history.Items[0].EffectiveVersionID != first.EffectiveVersionID ||
		history.Items[0].Revision != 3 || history.Items[1].Revision != 2 || history.Items[2].Revision != 1 ||
		history.Items[1].EffectiveVersionID != second.EffectiveVersionID ||
		history.Items[2].EffectiveVersionID != first.EffectiveVersionID {
		t.Fatalf("unexpected history: %+v", history.Items)
	}
	for _, session := range []guidancedto.StartResponse{old, fresh, restored} {
		request(http.MethodDelete, "/guidance/sessions/"+session.SessionID, nil, 200, nil)
		if guide.SessionExists(session.SessionID) {
			t.Fatalf("session not ended: %s", session.SessionID)
		}
	}
	t.Log("both imported releases published, live sessions pinned, rollback restored V1")
}

// Explicitly controlled, tiny GTFS releases with identical external IDs and
// different stop names, timetables and geometries. Calendar coverage extends
// past the test date so real activation and rollback never need a clock bypass.
func writePublicationWorkflowGTFS(t *testing.T, label string, lon float64, hour int) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"agency.txt":     "agency_id,agency_name,agency_url,agency_timezone\nA1,Synthetic Agency,https://example.invalid,Europe/Paris\n",
		"routes.txt":     fmt.Sprintf("route_id,agency_id,route_short_name,route_long_name,route_type\nR1,A1,%s,%s line,3\n", label, label),
		"trips.txt":      fmt.Sprintf("route_id,service_id,trip_id,trip_headsign,direction_id,shape_id\nR1,WK,T1,%s,0,SH1\n", label),
		"stops.txt":      fmt.Sprintf("stop_id,stop_name,stop_lat,stop_lon\nS1,%s first,49,%.6f\nS2,%s second,49,%.6f\n", label, lon+0.002, label, lon+0.008),
		"stop_times.txt": fmt.Sprintf("trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\nT1,%02d:00:00,%02d:00:30,S1,1,146\nT1,%02d:05:00,%02d:05:30,S2,2,584\n", hour, hour, hour, hour),
		"shapes.txt":     fmt.Sprintf("shape_id,shape_pt_lat,shape_pt_lon,shape_pt_sequence,shape_dist_traveled\nSH1,49,%.6f,1,0\nSH1,49,%.6f,2,730\n", lon, lon+0.01),
		"calendar.txt":   "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\nWK,1,1,1,1,1,1,1,20000101,20991231\n",
		"feed_info.txt":  fmt.Sprintf("feed_publisher_name,feed_publisher_url,feed_lang,feed_start_date,feed_end_date,feed_version\nSynthetic Agency,https://example.invalid,fr,20000101,20991231,%s\n", label),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
