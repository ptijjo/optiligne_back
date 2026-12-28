package admin_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/admin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/gorm"
)

// Count calls instead of contacting any real OSRM service.
type legacyAuthorizationRouter struct {
	calls int
}

func (r *legacyAuthorizationRouter) Route(_ context.Context, coords [][2]float64) ([][]float64, error) {
	r.calls++
	out := make([][]float64, 0, len(coords))
	for _, p := range coords {
		out = append(out, []float64{p[0], p[1]})
	}
	return out, nil
}

func (r *legacyAuthorizationRouter) Match(ctx context.Context, coords [][2]float64) ([][]float64, error) {
	return r.Route(ctx, coords)
}

// Simulate a revocation immediately after the real HTTP permission check,
// before the repository begins the mutation transaction.
type legacyRevocationAfterCheck struct {
	*admin.Repository
	revoke func() error
}

func (s *legacyRevocationAfterCheck) CheckLegacySuperadmin(ctx context.Context, actor string) error {
	if err := s.Repository.CheckLegacySuperadmin(ctx, actor); err != nil {
		return err
	}
	return s.revoke()
}

// Exercise the production handler registration with a real repository, live
// grants and signed access tokens. The existing fixture refuses any database
// other than optiligne_test and cleans up its private schema. No external
// routing service or existing GTFS directory is touched.
func TestLegacyAdminAuthorizationAPIIntegration(t *testing.T) {
	db := legacyEditorFixture(t)
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if err := db.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec(t, `CREATE TABLE admin_users (
		id varchar(32) PRIMARY KEY,
		email varchar(255) UNIQUE,
		password_hash varchar(255),
		operator_code varchar(64),
		depot_code varchar(64),
		created_at timestamptz,
		updated_at timestamptz
	)`)
	exec(t, "CREATE TABLE networks (id varchar(32) PRIMARY KEY, code varchar(64), name varchar(255))")
	exec(t, "INSERT INTO networks VALUES ('network-rge','rge','Grand Est')")
	for _, account := range []string{"operator", "editor", "publisher", "both", "superadmin", "revoked", "deleted", "racing"} {
		exec(t, "INSERT INTO admin_users(id,email,operator_code,depot_code) VALUES (?,?,?,?)",
			account, account+"@example.invalid", "transavold", "fluo57")
	}
	if err := models.MigratePublicationAuthorization(db); err != nil {
		t.Fatal(err)
	}
	if err := models.MigrateNetworkEditorAuthorization(db); err != nil {
		t.Fatal(err)
	}
	for _, account := range []string{"editor", "both", "revoked"} {
		exec(t, "INSERT INTO network_editor_grants VALUES (?, 'network-rge')", account)
	}
	for _, account := range []string{"publisher", "both", "revoked"} {
		exec(t, "INSERT INTO network_publication_grants VALUES (?, 'network-rge')", account)
	}
	for _, account := range []string{"superadmin", "revoked", "deleted", "racing"} {
		exec(t, "INSERT INTO publication_superadmins VALUES (?)", account)
	}

	const secret = "legacy-admin-authorization-test-access-secret"
	authSvc, err := auth.NewService(auth.NewRepository(db), &config.Config{
		JWTAccessSecret: secret, JWTRefreshSecret: "legacy-admin-authorization-test-refresh-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	token := func(account string) string {
		t.Helper()
		now := time.Now().Unix()
		value, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{
			Sub: account, Typ: "access", JTI: "legacy-auth-" + account,
			OperatorCode: "transavold", DepotCode: "fluo57",
			Iat: now, Exp: now + 900,
		}).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	// All writes target an actual temporary GTFS CSV, not a production volume.
	dir := t.TempDir()
	routesFile := filepath.Join(dir, "routes.txt")
	initial := "route_id,agency_id,route_short_name,route_long_name,route_type\nR1,AG1,R1,Route legacy,712\n"
	if err := os.WriteFile(routesFile, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	osrm := &legacyAuthorizationRouter{}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	admin.NewHandler(admin.NewService(admin.NewRepository(db), osrm, admin.NewGTFSFiles(dir), nil, ""), authSvc).
		RegisterRoutes(router)

	type endpoint struct {
		name, method, path, body string
		superadminStatus         int
	}
	const scope = "?operator_code=transavold&depot_code=fluo57"
	const recalc = `{"operatorCode":"transavold","depotCode":"fluo57","tripId":"T1","stops":[{"stopId":"S1","lat":49,"lng":6.7},{"stopId":"S2","lat":49.1,"lng":6.8}]}`
	const match = `{"operatorCode":"transavold","depotCode":"fluo57","tripId":"T1","shape":{"type":"LineString","coordinates":[[6.7,49],[6.8,49.1]]}}`
	// Four deliberately malformed payloads also prove authorization precedes
	// JSON binding. The route-type mutation and both OSRM previews are valid.
	endpoints := []endpoint{
		{"search-stops", http.MethodGet, "/admin/stops?q=Stop", "", 200},
		{"load-draft", http.MethodGet, "/admin/routes/R1" + scope, "", 200},
		{"create-route", http.MethodPost, "/admin/routes", "{", 400},
		{"patch-stop", http.MethodPatch, "/admin/routes/R1/stops", "{", 400},
		{"patch-type", http.MethodPatch, "/admin/routes/R1/type", "", 200},
		{"recalculate", http.MethodPost, "/admin/routes/R1/recalculate", recalc, 200},
		{"match", http.MethodPost, "/admin/routes/R1/match", match, 200},
		{"save", http.MethodPost, "/admin/routes/R1/save", "{", 400},
		{"patch-stop-times", http.MethodPatch, "/admin/routes/R1/trips/T1/stop-times", "{", 400},
	}

	readType := func(t *testing.T) int {
		t.Helper()
		var value int
		result := db.Raw("SELECT route_type FROM routes WHERE feed_version_id='legacy' AND route_id='R1'").Scan(&value)
		if result.Error != nil || result.RowsAffected != 1 {
			t.Fatalf("read fixture route type: rows=%d, err=%v", result.RowsAffected, result.Error)
		}
		return value
	}
	readFile := func(t *testing.T) string {
		t.Helper()
		raw, err := os.ReadFile(routesFile)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	check := func(t *testing.T, bearer string, e endpoint, want int) {
		t.Helper()
		beforeType, beforeFile, beforeCalls := readType(t), readFile(t), osrm.calls
		targetType := 713
		if beforeType == targetType {
			targetType = 204
		}
		body := e.body
		if e.name == "patch-type" && body == "" {
			// Always request an actual change, even after a failing RED case.
			body = fmt.Sprintf(`{"operatorCode":"transavold","depotCode":"fluo57","routeType":%d}`, targetType)
		}
		req := httptest.NewRequest(e.method, e.path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s %s: expected %d, got %d: %s", e.method, e.path, want, rec.Code, rec.Body.String())
		}

		afterType, afterFile, afterCalls := readType(t), readFile(t), osrm.calls
		if want == http.StatusOK && e.name == "patch-type" {
			if afterType != targetType || !strings.Contains(afterFile, fmt.Sprintf(",%d\n", targetType)) {
				t.Errorf("authorized mutation did not persist to both DB and temporary GTFS: type=%d file=%q", afterType, afterFile)
			}
		} else if afterType != beforeType || afterFile != beforeFile {
			t.Errorf("unexpected DB or GTFS mutation: type %d -> %d; GTFS changed=%t", beforeType, afterType, afterFile != beforeFile)
		}
		wantCalls := beforeCalls
		if want == http.StatusOK && (e.name == "recalculate" || e.name == "match") {
			wantCalls++
		}
		if afterCalls != wantCalls {
			t.Errorf("unexpected OSRM calls: got %d, want %d", afterCalls-beforeCalls, wantCalls-beforeCalls)
		}
	}

	// Test every registered route with the same operator/depot scope. Network
	// editor and publisher rights (including both together) are insufficient.
	for _, actor := range []struct {
		name, bearer string
		want         int
	}{
		{"anonymous", "", 401},
		{"invalid-token", "invalid", 401},
		{"operator", token("operator"), 403},
		{"editor", token("editor"), 403},
		{"publisher", token("publisher"), 403},
		{"both-network-grants", token("both"), 403},
		{"missing-account", token("missing"), 403},
	} {
		t.Run(actor.name, func(t *testing.T) {
			for _, e := range endpoints {
				t.Run(e.name, func(t *testing.T) {
					check(t, actor.bearer, e, actor.want)
				})
			}
		})
	}

	t.Run("superadmin", func(t *testing.T) {
		bearer := token("superadmin")
		for _, e := range endpoints {
			t.Run(e.name, func(t *testing.T) {
				check(t, bearer, e, e.superadminStatus)
			})
		}
	})
	t.Run("authorization-before-json-binding", func(t *testing.T) {
		e := endpoints[4]
		e.body = "{"
		check(t, token("operator"), e, 403)
	})
	t.Run("revoked-superadmin-same-token", func(t *testing.T) {
		bearer := token("revoked")
		check(t, bearer, endpoints[1], 200)
		exec(t, "DELETE FROM publication_superadmins WHERE admin_user_id='revoked'")
		// Both network grants remain. Reusing the unexpired JWT is insufficient.
		check(t, bearer, endpoints[1], 403)
		check(t, bearer, endpoints[4], 403)
		check(t, bearer, endpoints[5], 403)
	})
	t.Run("deleted-superadmin-same-token", func(t *testing.T) {
		bearer := token("deleted")
		check(t, bearer, endpoints[1], 200)
		exec(t, "DELETE FROM admin_users WHERE id='deleted'")
		check(t, bearer, endpoints[1], 403)
		check(t, bearer, endpoints[4], 403)
	})
	t.Run("authorization-storage-error-fails-closed", func(t *testing.T) {
		// Break the authorizing column only in the isolated fixture schema.
		exec(t, "ALTER TABLE publication_superadmins RENAME COLUMN admin_user_id TO unavailable_admin_user_id")
		defer exec(t, "ALTER TABLE publication_superadmins RENAME COLUMN unavailable_admin_user_id TO admin_user_id")
		bearer := token("superadmin")
		check(t, bearer, endpoints[1], 500)
		check(t, bearer, endpoints[4], 500)
		check(t, bearer, endpoints[5], 500)
	})
	t.Run("revoked-between-http-check-and-transaction", func(t *testing.T) {
		checked := false
		wrapped := &legacyRevocationAfterCheck{
			Repository: admin.NewRepository(db),
			revoke: func() error {
				checked = true
				return db.Exec("DELETE FROM publication_superadmins WHERE admin_user_id='racing'").Error
			},
		}
		// Reuse the same HTTP and side-effect assertions with the wrapped
		// real repository. The authorization gate itself must have succeeded.
		original := router
		defer func() { router = original }()
		router = gin.New()
		admin.NewHandler(admin.NewService(wrapped, osrm, admin.NewGTFSFiles(dir), nil, ""), authSvc).
			RegisterRoutes(router)
		check(t, token("racing"), endpoints[4], 403)
		if !checked {
			t.Error("did not revoke the grant after successful HTTP authorization")
		}
	})
	t.Run("superadmin-grant-locked-during-file-sync", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		files := &blockingLegacyFiles{entered: make(chan struct{}), release: make(chan struct{})}
		lockRouter := gin.New()
		admin.NewHandler(admin.NewService(admin.NewRepository(db), osrm, files, nil, ""), authSvc).
			RegisterRoutes(lockRouter)

		// Keep the fixture data unchanged; the write still reaches file sync.
		body := fmt.Sprintf(`{"operatorCode":"transavold","depotCode":"fluo57","routeType":%d}`, readType(t))
		req := httptest.NewRequest(http.MethodPatch, endpoints[4].path, strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token("superadmin"))
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			lockRouter.ServeHTTP(rec, req)
		}()
		released := false
		defer func() {
			if !released {
				close(files.release)
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Error("legacy request did not finish")
			}
		}()
		select {
		case <-files.entered:
		case <-done:
			t.Fatalf("request exited before file sync: %d %s", rec.Code, rec.Body.String())
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}

		// Independent transactions must not acquire either authorizing row
		// while the editor is still writing its legacy GTFS files.
		queries := []string{
			"SELECT id FROM admin_users WHERE id='superadmin' FOR UPDATE NOWAIT",
			"SELECT admin_user_id FROM publication_superadmins WHERE admin_user_id='superadmin' FOR UPDATE NOWAIT",
		}
		for _, query := range queries {
			err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				return tx.Exec(query).Error
			})
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
				t.Errorf("authorization row was not protected during file sync: %s: %v", query, err)
			}
		}
		close(files.release)
		released = true
		select {
		case <-done:
			if rec.Code != http.StatusOK {
				t.Fatalf("authorized write failed: %d %s", rec.Code, rec.Body.String())
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		for _, query := range queries {
			err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				return tx.Exec(query).Error
			})
			if err != nil {
				t.Errorf("authorization row remained locked after commit: %s: %v", query, err)
			}
		}
	})
	t.Run("retired-legacy-still-read-only-for-superadmin", func(t *testing.T) {
		exec(t, "ALTER TABLE feed_versions ADD COLUMN legacy_retired_at timestamptz")
		exec(t, "UPDATE feed_versions SET legacy_retired_at=now() WHERE id='legacy'")
		bearer := token("superadmin")
		check(t, bearer, endpoints[1], 200)
		check(t, bearer, endpoints[4], 409)
	})
}
