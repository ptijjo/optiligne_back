package networks

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/ptijjo/optiligne_back/config"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"gorm.io/gorm"
)

// Exercise the production router and signed JWTs, rather than injecting claims
// into the individual publication handlers. All SQL is in optiligne_test,
// inside the private schema and rollback transaction of the existing fixture.
func TestPublicationAuthorizationAPIIntegration(t *testing.T) {
	tx := openPublicationSourceHTTPFixture(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if err := tx.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec("ALTER TABLE networks ADD COLUMN enabled boolean NOT NULL DEFAULT true, ADD COLUMN timezone varchar(64) NOT NULL DEFAULT 'Europe/Paris'")
	exec("CREATE UNIQUE INDEX ux_publication_auth_active ON feed_versions(network_id) WHERE network_id IS NOT NULL AND active")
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

	// Run the actual production migration and ensure it is idempotent and
	// grants nothing to the pre-existing accounts.
	for i := 0; i < 2; i++ {
		if err := models.MigratePublicationAuthorization(tx); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"network_publication_grants", "publication_superadmins"} {
		var n int64
		if err := tx.Raw("SELECT count(*) FROM " + table).Scan(&n).Error; err != nil || n != 0 {
			t.Fatalf("migration must not grant privileges: %s: %d, %v", table, n, err)
		}
	}

	exec("INSERT INTO network_publication_grants VALUES ('publisher','network-rge')")
	exec("INSERT INTO publication_superadmins VALUES ('superadmin')")

	const secret = "publication-authorization-fixture-access-secret"
	svc, err := auth.NewService(auth.NewRepository(tx), &config.Config{
		JWTAccessSecret: secret, JWTRefreshSecret: "publication-authorization-fixture-refresh-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewHandler(NewRepository(tx), svc).WithVersionCatalog(NewVersionCatalog(tx)).RegisterRoutes(router)

	token := func(account string) string {
		t.Helper()
		now := time.Now().Unix()
		value, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.Claims{
			Sub: account, Typ: "access", JTI: "fixture-" + account,
			OperatorCode: "same-operator", DepotCode: "same-depot",
			Iat: now, Exp: now + 900,
		}).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	operator, publisher, superadmin, missing := token("operator"), token("publisher"), token("superadmin"), token("missing-account")
	request := func(t *testing.T, bearer, method, path, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s %s: expected %d, got %d: %s", method, path, want, rec.Code, rec.Body.String())
		}
	}
	count := func(t *testing.T, query string, want int64) {
		t.Helper()
		var got int64
		if err := tx.Raw(query).Scan(&got).Error; err != nil || got != want {
			t.Errorf("%s: got %d want %d; %v", query, got, want, err)
		}
	}

	const base = "/admin/networks/network-rge/publications"
	const other = "/admin/networks/network-other/publications"
	fingerprint := strings.Repeat("a", 64)
	lifecycle := fmt.Sprintf(`"expectedFingerprint":"%s","reason":"Authorization fixture","confirmed":true`, fingerprint)
	activate := "{" + lifecycle + `,"expectedRevision":0}`
	rollback := "{" + lifecycle + `,"expectedRevision":1,"expectedCurrentVersionId":"current"}`
	retire := "{" + lifecycle + `,"expectedRevision":0,"retireLegacyVersionId":"legacy"}`
	resume := "{" + lifecycle + `,"expectedRevision":2,"expectedPreviousVersionId":"current","resumeLegacyVersionId":"legacy"}`
	restore := "{" + lifecycle + `,"expectedRevision":1,"legacyVersionId":"legacy"}`
	review := func(checksum string) string {
		return fmt.Sprintf(`{"expectedChecksum":%q,"status":"approved","reason":"Authorization fixture"}`, checksum)
	}
	type route struct{ name, method, path, body string }
	routes := func(prefix, source, checksum string) []route {
		return []route{
			{"state", http.MethodGet, prefix, ""},
			{"history", http.MethodGet, prefix + "/history", ""},
			{"builds", http.MethodGet, prefix + "/builds", ""},
			{"sources", http.MethodGet, prefix + "/sources", ""},
			{"detail", http.MethodGet, prefix + "/sources/" + source, ""},
			{"preflight", http.MethodGet, prefix + "/sources/" + source + "/preflight", ""},
			{"review", http.MethodPost, prefix + "/sources/" + source + "/review", review(checksum)},
			{"build", http.MethodPost, prefix + "/sources/" + source + "/build", fmt.Sprintf(`{"expectedFingerprint":%q}`, fingerprint)},
			{"activate", http.MethodPost, prefix + "/builds/target/activate", activate},
			{"rollback", http.MethodPost, prefix + "/builds/target/rollback", rollback},
			{"retire-legacy", http.MethodPost, prefix + "/builds/target/activate", retire},
			{"resume-legacy", http.MethodPost, prefix + "/builds/target/activate", resume},
			{"restore-legacy", http.MethodPost, prefix + "/builds/target/restore-legacy", restore},
		}
	}

	// Roll back even unexpected successful writes so RED subtests remain
	// independent. Checking the database before rollback detects side effects.
	isolated := func(t *testing.T, run func()) {
		t.Helper()
		if err := tx.Exec("SAVEPOINT publication_auth_case").Error; err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := tx.Exec("ROLLBACK TO SAVEPOINT publication_auth_case").Error; err != nil {
				t.Error(err)
			}
			if err := tx.Exec("RELEASE SAVEPOINT publication_auth_case").Error; err != nil {
				t.Error(err)
			}
		}()
		run()
	}
	for _, role := range []struct {
		name, bearer, prefix, source, checksum string
		want                                  int
	}{
		{"anonymous", "", base, "source-1", "source-checksum", 401},
		{"operator", operator, base, "source-1", "source-checksum", 403},
		{"wrong-network", publisher, other, "other-source", "other-checksum", 403},
	} {
		t.Run(role.name, func(t *testing.T) {
			for _, endpoint := range routes(role.prefix, role.source, role.checksum) {
				t.Run(endpoint.name, func(t *testing.T) {
					isolated(t, func() {
						request(t, role.bearer, endpoint.method, endpoint.path, endpoint.body, role.want)
						count(t, "SELECT count(*) FROM network_feed_source_reviews", 0)
						count(t, "SELECT count(*) FROM feed_versions WHERE sealed_at IS NOT NULL OR active", 0)
						count(t, "SELECT count(*) FROM network_publication_builds", 0)
						count(t, "SELECT count(*) FROM network_publication_events", 0)
					})
				})
			}
		})
	}

	t.Run("publisher-own-network", func(t *testing.T) {
		for _, endpoint := range routes(base, "source-1", "source-checksum")[:6] {
			t.Run(endpoint.name, func(t *testing.T) {
				request(t, publisher, endpoint.method, endpoint.path, endpoint.body, 200)
			})
		}
		t.Run("review", func(t *testing.T) {
			isolated(t, func() {
				request(t, publisher, http.MethodPost, base+"/sources/source-1/review", review("source-checksum"), 201)
				count(t, "SELECT count(*) FROM network_feed_source_reviews WHERE reviewed_by='publisher'", 1)
			})
		})
		// Business validation still applies even when authorization succeeds.
		request(t, publisher, http.MethodPost, base+"/sources/source-1/build", fmt.Sprintf(`{"expectedFingerprint":%q}`, fingerprint), 409)
		request(t, publisher, http.MethodPost, base+"/builds/target/activate", activate, 404)
		request(t, publisher, http.MethodPost, base+"/builds/target/rollback", rollback, 409)
	})

	t.Run("publisher-no-global-operations", func(t *testing.T) {
		request(t, publisher, http.MethodPost, base+"/builds/target/activate", retire, 403)
		request(t, publisher, http.MethodPost, base+"/builds/target/activate", resume, 403)
		request(t, publisher, http.MethodPost, base+"/builds/target/restore-legacy", restore, 403)
	})
	t.Run("superadmin-global", func(t *testing.T) {
		request(t, superadmin, http.MethodGet, other+"/sources/other-source", "", 200)
		request(t, superadmin, http.MethodPost, base+"/builds/target/activate", retire, 404)
		request(t, superadmin, http.MethodPost, base+"/builds/target/activate", resume, 409)
		request(t, superadmin, http.MethodPost, base+"/builds/target/restore-legacy", restore, 409)
	})
	t.Run("unknown-account", func(t *testing.T) {
		request(t, missing, http.MethodGet, base+"/sources/source-1", "", 403)
	})
	t.Run("revoked-network-grant-same-token", func(t *testing.T) {
		isolated(t, func() {
			request(t, publisher, http.MethodGet, base+"/sources/source-1", "", 200)
			exec("DELETE FROM network_publication_grants WHERE admin_user_id='publisher'")
			request(t, publisher, http.MethodGet, base+"/sources/source-1", "", 403)
			request(t, publisher, http.MethodPost, base+"/builds/target/activate", activate, 403)
		})
	})
	t.Run("revoked-global-grant-same-token", func(t *testing.T) {
		isolated(t, func() {
			request(t, superadmin, http.MethodGet, other+"/sources/other-source", "", 200)
			exec("DELETE FROM publication_superadmins WHERE admin_user_id='superadmin'")
			request(t, superadmin, http.MethodGet, other+"/sources/other-source", "", 403)
			request(t, superadmin, http.MethodPost, base+"/builds/target/restore-legacy", restore, 403)
		})
	})
	t.Run("deleted-account-same-token", func(t *testing.T) {
		isolated(t, func() {
			exec("DELETE FROM admin_users WHERE id='publisher'")
			count(t, "SELECT count(*) FROM network_publication_grants WHERE admin_user_id='publisher'", 0)
			request(t, publisher, http.MethodGet, base+"/sources/source-1", "", 403)
		})
	})
	t.Run("authorization-storage-unavailable", func(t *testing.T) {
		isolated(t, func() {
			exec("DROP TABLE network_publication_grants")
			request(t, publisher, http.MethodGet, base+"/sources/source-1", "", 500)
		})
	})
}
