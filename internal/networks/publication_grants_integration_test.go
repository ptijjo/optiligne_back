package networks

import (
	"encoding/json"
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
)

// RED: real production router, signed JWTs and private optiligne_test schema.
// No global privileges can be created or removed through these endpoints.
func TestPublicationGrantManagementAPIIntegration(t *testing.T) {
	tx := openPublicationSourceHTTPFixture(t)
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if err := tx.Exec(sql, args...).Error; err != nil {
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
	for _, account := range []string{"operator", "publisher", "superadmin", "candidate"} {
		exec(t, "INSERT INTO admin_users(id,email,password_hash,operator_code,depot_code) VALUES (?,?,?,'same-operator','same-depot')",
			account, account+"@example.invalid", "fixture-private-hash")
	}
	if err := models.MigratePublicationAuthorization(tx); err != nil {
		t.Fatal(err)
	}
	exec(t, "INSERT INTO network_publication_grants VALUES ('publisher','network-rge')")
	exec(t, "INSERT INTO publication_superadmins VALUES ('superadmin')")
	// Run the actual production migration (twice for idempotence).
	for i := 0; i < 2; i++ {
		if err := models.MigratePublicationGrantEvents(tx); err != nil {
			t.Fatal(err)
		}
	}


	const secret = "publication-grant-management-fixture-access-secret"
	svc, err := auth.NewService(auth.NewRepository(tx), &config.Config{
		JWTAccessSecret: secret, JWTRefreshSecret: "publication-grant-management-fixture-refresh-secret",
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
			Sub: account, Typ: "access", JTI: "grant-test-" + account,
			OperatorCode: "same-operator", DepotCode: "same-depot",
			Iat: now, Exp: now + 900,
		}).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	operator, publisher, superadmin, candidate := token("operator"), token("publisher"), token("superadmin"), token("candidate")
	missing := token("missing-account")
	const base = "/admin/networks/network-rge/publications"
	const other = "/admin/networks/network-other/publications"
	const grants = base + "/grants"
	const grantBody = `{"adminUserId":"candidate","reason":"Operational delegation"}`
	const revokeBody = `{"reason":"Delegation expired"}`
	request := func(t *testing.T, bearer, method, path, body string, want int) *httptest.ResponseRecorder {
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
		exec(t, "SAVEPOINT publication_grant_case")
		defer func() {
			if err := tx.Exec("ROLLBACK TO SAVEPOINT publication_grant_case").Error; err != nil {
				t.Error(err)
			}
			if err := tx.Exec("RELEASE SAVEPOINT publication_grant_case").Error; err != nil {
				t.Error(err)
			}
		}()
		run()
	}
	capabilities := func(t *testing.T, bearer, prefix string, publish, global bool) {
		t.Helper()
		rec := request(t, bearer, http.MethodGet, prefix+"/permissions", "", 200)
		if rec.Code != 200 {
			return
		}
		var response struct {
			Data struct {
				CanPublish       *bool `json:"canPublish"`
				CanManageGrants  *bool `json:"canManageGrants"`
				CanManageLegacy  *bool `json:"canManageLegacy"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		d := response.Data
		if d.CanPublish == nil || d.CanManageGrants == nil || d.CanManageLegacy == nil ||
			*d.CanPublish != publish || *d.CanManageGrants != global || *d.CanManageLegacy != global {
			t.Errorf("unexpected capabilities: %s", rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Error("capabilities must not be cached")
		}
	}
	t.Run("effective-permissions", func(t *testing.T) {
		capabilities(t, operator, base, false, false)
		capabilities(t, publisher, base, true, false)
		capabilities(t, publisher, other, false, false)
		capabilities(t, superadmin, base, true, true)
		capabilities(t, superadmin, other, true, true)
		request(t, "", http.MethodGet, base+"/permissions", "", 401)
		request(t, missing, http.MethodGet, base+"/permissions", "", 403)
	})
	t.Run("only-superadmin-manages-grants", func(t *testing.T) {
		for _, role := range []struct {
			name, bearer string
			want         int
		}{
			{"anonymous", "", 401},
			{"operator", operator, 403},
			{"publisher", publisher, 403},
			{"missing", missing, 403},
		} {
			t.Run(role.name, func(t *testing.T) {
				isolated(t, func() {
					request(t, role.bearer, http.MethodGet, grants, "", role.want)
					request(t, role.bearer, http.MethodPost, grants, grantBody, role.want)
					request(t, role.bearer, http.MethodPost, grants+"/publisher/revoke", revokeBody, role.want)
					count(t, "SELECT count(*) FROM network_publication_grants WHERE admin_user_id='publisher'", 1)
					count(t, "SELECT count(*) FROM network_publication_grants WHERE admin_user_id='candidate'", 0)
					count(t, "SELECT count(*) FROM network_publication_grant_events", 0)
					count(t, "SELECT count(*) FROM publication_superadmins", 1)
				})
			})
		}
	})

	t.Run("scoped-grant-and-revoke-with-same-jwt", func(t *testing.T) {
		isolated(t, func() {
			request(t, candidate, http.MethodGet, base+"/sources/source-1", "", 403)
			request(t, superadmin, http.MethodPost, grants, grantBody, 201)
			count(t, "SELECT count(*) FROM network_publication_grants WHERE admin_user_id='candidate' AND network_id='network-rge'", 1)
			count(t, "SELECT count(*) FROM network_publication_grant_events WHERE action='granted' AND requested_by='superadmin' AND admin_user_id='candidate' AND network_id='network-rge' AND reason='Operational delegation'", 1)
			capabilities(t, candidate, base, true, false)
			capabilities(t, candidate, other, false, false)
			request(t, candidate, http.MethodGet, base+"/sources/source-1", "", 200)
			request(t, candidate, http.MethodGet, other+"/sources/other-source", "", 403)
			request(t, candidate, http.MethodPost, grants, grantBody, 403)
			rec := request(t, superadmin, http.MethodGet, grants, "", 200)
			if rec.Code == 200 {
				var envelope struct {
					Data struct {
						Items []struct {
							AdminUserID string `json:"adminUserId"`
						} `json:"items"`
					} `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
					t.Fatal(err)
				}
				if len(envelope.Data.Items) != 2 || !strings.Contains(rec.Body.String(), "candidate") ||
					!strings.Contains(rec.Body.String(), "publisher") || strings.Contains(rec.Body.String(), "fixture-private-hash") {
					t.Errorf("incorrect or unsafe grants projection: %s", rec.Body.String())
				}
			}
			otherList := request(t, superadmin, http.MethodGet, other+"/grants", "", 200)
			if otherList.Code == 200 && (strings.Contains(otherList.Body.String(), "candidate") || strings.Contains(otherList.Body.String(), "publisher")) {
				t.Errorf("cross-network grant disclosure: %s", otherList.Body.String())
			}
			request(t, superadmin, http.MethodGet, grants+"?offset=-1", "", 400)
			request(t, superadmin, http.MethodPost, grants, grantBody, 409)
			request(t, superadmin, http.MethodPost, other+"/grants/candidate/revoke", revokeBody, 409)
			request(t, superadmin, http.MethodPost, grants+"/candidate/revoke", revokeBody, 200)
			count(t, "SELECT count(*) FROM network_publication_grants WHERE admin_user_id='candidate'", 0)
			count(t, "SELECT count(*) FROM network_publication_grant_events WHERE action='revoked' AND requested_by='superadmin' AND admin_user_id='candidate' AND network_id='network-rge' AND reason='Delegation expired'", 1)
			request(t, superadmin, http.MethodPost, grants+"/candidate/revoke", revokeBody, 409)
			count(t, "SELECT count(*) FROM network_publication_grant_events", 2)
			capabilities(t, candidate, base, false, false)
			request(t, candidate, http.MethodGet, base+"/sources/source-1", "", 403)
		})
	})
	t.Run("no-global-escalation-or-invalid-input", func(t *testing.T) {
		isolated(t, func() {
			for _, body := range []string{
				`{"adminUserId":"candidate","reason":"x","superadmin":true}`,
				`{"adminUserId":"candidate","reason":"x","requestedBy":"publisher"}`,
				`{"adminUserId":"candidate","adminUserId":"operator","reason":"x"}`,
				`{"adminUserId":"candidate","reason":"   "}`,
				`{"adminUserId":"candidate","reason":"` + strings.Repeat("x", 501) + `"}`,
				`{"adminUserId":"candidate","reason":"x"} {}`,
			} {
				request(t, superadmin, http.MethodPost, grants, body, 400)
			}
			request(t, superadmin, http.MethodPost, grants, `{"adminUserId":"missing","reason":"x"}`, 404)
			request(t, superadmin, http.MethodPost, "/admin/networks/missing/publications/grants", grantBody, 404)
			request(t, superadmin, http.MethodPost, grants, `{"adminUserId":"superadmin","reason":"x"}`, 409)
			request(t, superadmin, http.MethodPost, grants+"/publisher/revoke", `{"reason":" "}`, 400)
			count(t, "SELECT count(*) FROM network_publication_grants", 1)
			count(t, "SELECT count(*) FROM publication_superadmins", 1)
			count(t, "SELECT count(*) FROM network_publication_grant_events", 0)
		})
	})
	t.Run("revoked-superadmin-same-token", func(t *testing.T) {
		isolated(t, func() {
			exec(t, "DELETE FROM publication_superadmins WHERE admin_user_id='superadmin'")
			request(t, superadmin, http.MethodGet, grants, "", 403)
			request(t, superadmin, http.MethodPost, grants, grantBody, 403)
			request(t, superadmin, http.MethodPost, grants+"/publisher/revoke", revokeBody, 403)
			capabilities(t, superadmin, base, false, false)
			count(t, "SELECT count(*) FROM network_publication_grant_events", 0)
		})
	})
	t.Run("audit-append-only", func(t *testing.T) {
		isolated(t, func() {
			request(t, superadmin, http.MethodPost, grants, grantBody, 201)
			for _, statement := range []string{
				"UPDATE network_publication_grant_events SET reason='rewritten'",
				"DELETE FROM network_publication_grant_events",
				"TRUNCATE network_publication_grant_events",
			} {
				exec(t, "SAVEPOINT grant_immutable_check")
				err := tx.Exec(statement).Error
				exec(t, "ROLLBACK TO SAVEPOINT grant_immutable_check")
				exec(t, "RELEASE SAVEPOINT grant_immutable_check")
				if err == nil {
					t.Errorf("audit history was mutable: %s", statement)
				}
			}
			count(t, "SELECT count(*) FROM network_publication_grant_events WHERE reason='Operational delegation'", 1)
			// A repeated migration must preserve existing audit receipts.
			if err := models.MigratePublicationGrantEvents(tx); err != nil {
				t.Fatal(err)
			}
			count(t, "SELECT count(*) FROM network_publication_grant_events", 1)
		})
	})

	t.Run("audit-failure-rollback", func(t *testing.T) {
		isolated(t, func() {
			// Force audit INSERT failure. Both writes must roll back, leaving
			// the surrounding test transaction usable.
			exec(t, "ALTER TABLE network_publication_grant_events ADD CONSTRAINT fixture_reject_audit CHECK (false) NOT VALID")
			request(t, superadmin, http.MethodPost, grants, grantBody, 500)
			count(t, "SELECT count(*) FROM network_publication_grants WHERE admin_user_id='candidate'", 0)
			request(t, superadmin, http.MethodPost, grants+"/publisher/revoke", revokeBody, 500)
			count(t, "SELECT count(*) FROM network_publication_grants WHERE admin_user_id='publisher'", 1)
			count(t, "SELECT count(*) FROM network_publication_grant_events", 0)
		})
	})
}
