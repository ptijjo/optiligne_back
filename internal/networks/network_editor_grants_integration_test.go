package networks

import (
	"context"
	"encoding/json"
	"errors"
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

// Real router, JWTs, PostgreSQL, private transaction. Editor delegation
// must never create or revoke any publication or global privilege.
func TestNetworkEditorGrantManagementAPIIntegration(t *testing.T) {
	tx := openPublicationSourceHTTPFixture(t)
	seedPublicationHTTPRoute(t, tx, "R1")
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if err := tx.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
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
	for _, account := range []string{"operator", "publisher", "editor", "superadmin", "candidate"} {
		exec(t, "INSERT INTO admin_users(id,email,password_hash,operator_code,depot_code) VALUES (?,?,?,'same-operator','same-depot')",
			account, account+"@example.invalid", "fixture-private-hash")
	}
	if err := models.MigratePublicationAuthorization(tx); err != nil {
		t.Fatal(err)
	}
	exec(t, "INSERT INTO network_publication_grants VALUES ('publisher','network-rge')")
	exec(t, "INSERT INTO publication_superadmins VALUES ('superadmin')")
	if err := models.MigratePublicationGrantEvents(tx); err != nil {
		t.Fatal(err)
	}
	if err := models.MigrateNetworkEditorAuthorization(tx); err != nil {
		t.Fatal(err)
	}
	exec(t, "INSERT INTO network_editor_grants VALUES ('editor','network-rge')")
	// Run the actual production migration twice. No initial grant mutation or
	// audit backfill is performed.
	for i := 0; i < 2; i++ {
		if err := models.MigrateNetworkEditorGrantEvents(tx); err != nil {
			t.Fatal(err)
		}
	}
	var initialEvents int64
	if err := tx.Raw("SELECT count(*) FROM network_editor_grant_events").Scan(&initialEvents).Error; err != nil || initialEvents != 0 {
		t.Fatalf("migration unexpectedly created editor grant events: %d; %v", initialEvents, err)
	}

	const secret = "editor-grant-management-fixture-access-secret"
	svc, err := auth.NewService(auth.NewRepository(tx), &config.Config{
		JWTAccessSecret: secret, JWTRefreshSecret: "editor-grant-management-fixture-refresh-secret",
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
			Sub: account, Typ: "access", JTI: "editor-grant-test-" + account,
			OperatorCode: "same-operator", DepotCode: "same-depot",
			Iat: now, Exp: now + 900,
		}).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	operator, publisher, editor, superadmin, candidate := token("operator"), token("publisher"), token("editor"), token("superadmin"), token("candidate")
	missing := token("missing-account")
	const base = "/admin/networks/network-rge"
	const other = "/admin/networks/network-other"
	const grants = base + "/editor-grants"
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
		exec(t, "SAVEPOINT editor_grant_case")
		defer func() {
			if err := tx.Exec("ROLLBACK TO SAVEPOINT editor_grant_case").Error; err != nil {
				t.Error(err)
			}
			if err := tx.Exec("RELEASE SAVEPOINT editor_grant_case").Error; err != nil {
				t.Error(err)
			}
		}()
		run()
	}
	// An authenticated account can inspect its own capabilities even if it
	// has no grant. No operator/depot claim confers any permissions.
	capabilities := func(t *testing.T, bearer, prefix string, read, edit, publish, manage bool) {
		t.Helper()
		rec := request(t, bearer, http.MethodGet, prefix+"/permissions", "", 200)
		if rec.Code != 200 {
			return
		}
		var envelope struct {
			Data struct {
				CanRead               *bool `json:"canRead"`
				CanEdit               *bool `json:"canEdit"`
				CanPublish            *bool `json:"canPublish"`
				CanManageEditorGrants *bool `json:"canManageEditorGrants"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		d := envelope.Data
		if d.CanRead == nil || d.CanEdit == nil || d.CanPublish == nil || d.CanManageEditorGrants == nil ||
			*d.CanRead != read || *d.CanEdit != edit || *d.CanPublish != publish || *d.CanManageEditorGrants != manage {
			t.Errorf("unexpected network capabilities: %s", rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Error("capabilities must not be cached")
		}
	}
	publicationUnchanged := func(t *testing.T) {
		t.Helper()
		count(t, "SELECT count(*) FROM network_publication_grants", 1)
		count(t, "SELECT count(*) FROM network_publication_grants WHERE admin_user_id='publisher' AND network_id='network-rge'", 1)
		count(t, "SELECT count(*) FROM network_publication_grant_events", 0)
		count(t, "SELECT count(*) FROM publication_superadmins WHERE admin_user_id='superadmin'", 1)
		count(t, "SELECT count(*) FROM publication_superadmins", 1)
	}
	editorUnchanged := func(t *testing.T) {
		t.Helper()
		count(t, "SELECT count(*) FROM network_editor_grants", 1)
		count(t, "SELECT count(*) FROM network_editor_grants WHERE admin_user_id='editor' AND network_id='network-rge'", 1)
		count(t, "SELECT count(*) FROM network_editor_grant_events", 0)
	}
	const correctionPath = base + "/versions/source-1/circuit/stops/position"
	const correction = `{"routeId":"R1","tripId":"T1","stopId":"S1","lat":49.0,"lng":6.703,"expectedRevision":0}`

	t.Run("effective-permissions", func(t *testing.T) {
		capabilities(t, operator, base, false, false, false, false)
		capabilities(t, candidate, base, false, false, false, false)
		capabilities(t, publisher, base, true, false, true, false)
		capabilities(t, publisher, other, false, false, false, false)
		capabilities(t, editor, base, true, true, false, false)
		capabilities(t, editor, other, false, false, false, false)
		capabilities(t, superadmin, base, true, true, true, true)
		capabilities(t, superadmin, other, true, true, true, true)
		request(t, "", http.MethodGet, base+"/permissions", "", 401)
		request(t, missing, http.MethodGet, base+"/permissions", "", 403)
		request(t, editor, http.MethodGet, base+"/permissions?adminUserId=superadmin", "", 400)
	})

	t.Run("only-superadmin-manages-editor-grants", func(t *testing.T) {
		for _, test := range []struct {
			name, bearer string
			want         int
		}{
			{"anonymous", "", 401},
			{"operator", operator, 403},
			{"editor", editor, 403},
			{"publisher", publisher, 403},
			{"deleted-account", missing, 403},
		} {
			t.Run(test.name, func(t *testing.T) {
				isolated(t, func() {
					request(t, test.bearer, http.MethodGet, grants, "", test.want)
					request(t, test.bearer, http.MethodPost, grants, grantBody, test.want)
					request(t, test.bearer, http.MethodPost, grants+"/editor/revoke", revokeBody, test.want)
					// Authorization precedes payload validation.
					request(t, test.bearer, http.MethodPost, grants, "{", test.want)
					editorUnchanged(t)
					publicationUnchanged(t)
				})
			})
		}
	})

	t.Run("grant-revoke-same-token-and-audit", func(t *testing.T) {
		isolated(t, func() {
			request(t, candidate, http.MethodGet, base+"/versions", "", 403)
			request(t, candidate, http.MethodPatch, correctionPath, correction, 403)
			rec := request(t, superadmin, http.MethodPost, grants, grantBody, 201)
			if rec.Code == 201 {
				var envelope struct {
					Data struct {
						ID          string `json:"id"`
						NetworkID   string `json:"networkId"`
						AdminUserID string `json:"adminUserId"`
						Action      string `json:"action"`
						RequestedBy string `json:"requestedBy"`
						Reason      string `json:"reason"`
					} `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
					t.Fatal(err)
				}
				d := envelope.Data
				if d.ID == "" || d.NetworkID != "network-rge" || d.AdminUserID != "candidate" || d.Action != "granted" || d.RequestedBy != "superadmin" || d.Reason != "Operational delegation" {
					t.Errorf("invalid audit receipt: %s", rec.Body.String())
				}
			}
			count(t, "SELECT count(*) FROM network_editor_grants WHERE admin_user_id='candidate' AND network_id='network-rge'", 1)
			count(t, "SELECT count(*) FROM network_editor_grant_events WHERE action='granted' AND requested_by='superadmin' AND admin_user_id='candidate' AND network_id='network-rge' AND reason='Operational delegation'", 1)
			capabilities(t, candidate, base, true, true, false, false)
			capabilities(t, candidate, other, false, false, false, false)
			request(t, candidate, http.MethodGet, base+"/versions", "", 200)
			request(t, candidate, http.MethodGet, other+"/versions", "", 403)
			request(t, candidate, http.MethodPatch, correctionPath, correction, 200)
			count(t, "SELECT count(*) FROM manual_overrides WHERE requested_by='candidate'", 1)
			request(t, candidate, http.MethodGet, base+"/publications/sources/source-1", "", 403)
			request(t, candidate, http.MethodPost, grants, grantBody, 403)

			list := request(t, superadmin, http.MethodGet, grants, "", 200)
			if list.Code == 200 {
				var envelope struct {
					Data struct {
						Items []struct {
							AdminUserID string `json:"adminUserId"`
							Email       string `json:"email"`
						} `json:"items"`
					} `json:"data"`
				}
				if err := json.Unmarshal(list.Body.Bytes(), &envelope); err != nil {
					t.Fatal(err)
				}
				seen := map[string]string{}
				for _, item := range envelope.Data.Items {
					seen[item.AdminUserID] = item.Email
				}
				if len(envelope.Data.Items) != 2 || seen["editor"] != "editor@example.invalid" || seen["candidate"] != "candidate@example.invalid" || strings.Contains(list.Body.String(), "fixture-private-hash") {
					t.Errorf("unsafe or incorrect grant listing: %s", list.Body.String())
				}
				if list.Header().Get("Cache-Control") != "no-store" {
					t.Error("grant listing must not be cached")
				}
			}
			otherList := request(t, superadmin, http.MethodGet, other+"/editor-grants", "", 200)
			if otherList.Code == 200 && (strings.Contains(otherList.Body.String(), "candidate") || strings.Contains(otherList.Body.String(), "editor@example.invalid")) {
				t.Errorf("cross-network grant disclosure: %s", otherList.Body.String())
			}
			request(t, superadmin, http.MethodGet, grants+"?offset=-1", "", 400)
			request(t, superadmin, http.MethodGet, grants+"?offset=0&offset=1", "", 400)
			request(t, superadmin, http.MethodGet, grants+"?networkId=network-other", "", 400)
			request(t, superadmin, http.MethodPost, grants, grantBody, 409)
			request(t, superadmin, http.MethodPost, other+"/editor-grants/candidate/revoke", revokeBody, 409)
			request(t, superadmin, http.MethodPost, grants+"/candidate/revoke", revokeBody, 200)
			count(t, "SELECT count(*) FROM network_editor_grants WHERE admin_user_id='candidate'", 0)
			count(t, "SELECT count(*) FROM network_editor_grant_events WHERE action='revoked' AND requested_by='superadmin' AND admin_user_id='candidate' AND network_id='network-rge' AND reason='Delegation expired'", 1)
			request(t, superadmin, http.MethodPost, grants+"/candidate/revoke", revokeBody, 409)
			count(t, "SELECT count(*) FROM network_editor_grant_events", 2)
			capabilities(t, candidate, base, false, false, false, false)
			request(t, candidate, http.MethodGet, base+"/versions", "", 403)
			request(t, candidate, http.MethodPatch, correctionPath, `{"routeId":"R1","tripId":"T1","stopId":"S1","lat":49.0,"lng":6.704,"expectedRevision":1}`, 403)
			count(t, "SELECT count(*) FROM manual_overrides WHERE requested_by='candidate'", 1)
			publicationUnchanged(t)
		})
	})

	t.Run("editor-and-publisher-grants-independent", func(t *testing.T) {
		isolated(t, func() {
			request(t, publisher, http.MethodPatch, correctionPath, correction, 403)
			request(t, superadmin, http.MethodPost, grants, `{"adminUserId":"publisher","reason":"Temporary edition"}`, 201)
			capabilities(t, publisher, base, true, true, true, false)
			request(t, publisher, http.MethodPatch, correctionPath, correction, 200)
			request(t, publisher, http.MethodGet, base+"/publications/sources/source-1", "", 200)
			request(t, superadmin, http.MethodPost, grants+"/publisher/revoke", revokeBody, 200)
			capabilities(t, publisher, base, true, false, true, false)
			request(t, publisher, http.MethodGet, base+"/versions", "", 200)
			request(t, publisher, http.MethodPatch, correctionPath, correction, 403)
			request(t, publisher, http.MethodGet, base+"/publications/sources/source-1", "", 200)
			publicationUnchanged(t)
		})
	})

	t.Run("revocation-affects-only-selected-network", func(t *testing.T) {
		isolated(t, func() {
			request(t, superadmin, http.MethodPost, grants, grantBody, 201)
			request(t, superadmin, http.MethodPost, other+"/editor-grants", grantBody, 201)
			capabilities(t, candidate, base, true, true, false, false)
			capabilities(t, candidate, other, true, true, false, false)
			request(t, superadmin, http.MethodPost, grants+"/candidate/revoke", revokeBody, 200)
			capabilities(t, candidate, base, false, false, false, false)
			capabilities(t, candidate, other, true, true, false, false)
			request(t, candidate, http.MethodGet, base+"/versions", "", 403)
			request(t, candidate, http.MethodGet, other+"/versions", "", 200)
			count(t, "SELECT count(*) FROM network_editor_grants WHERE admin_user_id='candidate' AND network_id='network-other'", 1)
			count(t, "SELECT count(*) FROM network_editor_grant_events", 3)
			publicationUnchanged(t)
		})
	})

	t.Run("account-deletion-preserves-audit-history", func(t *testing.T) {
		isolated(t, func() {
			request(t, superadmin, http.MethodPost, grants, grantBody, 201)
			exec(t, "DELETE FROM admin_users WHERE id='candidate'")
			count(t, "SELECT count(*) FROM network_editor_grants WHERE admin_user_id='candidate'", 0)
			count(t, "SELECT count(*) FROM network_editor_grant_events WHERE admin_user_id='candidate' AND requested_by='superadmin' AND action='granted'", 1)
			request(t, candidate, http.MethodGet, base+"/permissions", "", 403)
			request(t, candidate, http.MethodGet, base+"/versions", "", 403)
			publicationUnchanged(t)
		})
	})

	t.Run("no-global-escalation-or-invalid-input", func(t *testing.T) {
		isolated(t, func() {
			for _, body := range []string{
				`{"adminUserId":"candidate","reason":"x","superadmin":true}`,
				`{"adminUserId":"candidate","reason":"x","canPublish":true}`,
				`{"adminUserId":"candidate","reason":"x","requestedBy":"publisher"}`,
				`{"adminUserId":"candidate","reason":"x","networkId":"network-other"}`,
				`{"adminUserId":"candidate","adminUserId":"operator","reason":"x"}`,
				`{"adminUserId":"candidate","reason":"   "}`,
				`{"adminUserId":"candidate","reason":"` + strings.Repeat("x", 501) + `"}`,
				`{"adminUserId":"candidate","reason":"x"} {}`,
			} {
				request(t, superadmin, http.MethodPost, grants, body, 400)
			}
			request(t, superadmin, http.MethodPost, grants+"?networkId=network-other", grantBody, 400)
			request(t, superadmin, http.MethodPost, grants, `{"adminUserId":"missing","reason":"x"}`, 404)
			request(t, superadmin, http.MethodGet, "/admin/networks/missing/editor-grants", "", 404)
			request(t, superadmin, http.MethodPost, "/admin/networks/missing/editor-grants", grantBody, 404)
			request(t, superadmin, http.MethodPost, grants, `{"adminUserId":"superadmin","reason":"x"}`, 409)
			request(t, superadmin, http.MethodPost, grants+"/superadmin/revoke", revokeBody, 409)
			request(t, superadmin, http.MethodPost, grants+"/editor/revoke", `{"reason":" "}`, 400)
			editorUnchanged(t)
			publicationUnchanged(t)
		})
	})

	t.Run("revoked-superadmin-same-token", func(t *testing.T) {
		isolated(t, func() {
			exec(t, "DELETE FROM publication_superadmins WHERE admin_user_id='superadmin'")
			// A stale early permission check must not authorize the transaction.
			repo := editorGrantRepository{db: tx}
			if _, err := repo.change(context.Background(), "superadmin", "network-rge", "candidate", "Stale request", true); !errors.Is(err, errPublicationForbidden) {
				t.Errorf("transactional grant guard did not reject revoked actor: %v", err)
			}
			if _, err := repo.change(context.Background(), "superadmin", "network-rge", "editor", "Stale request", false); !errors.Is(err, errPublicationForbidden) {
				t.Errorf("transactional revoke guard did not reject revoked actor: %v", err)
			}
			request(t, superadmin, http.MethodGet, grants, "", 403)
			request(t, superadmin, http.MethodPost, grants, grantBody, 403)
			request(t, superadmin, http.MethodPost, grants+"/editor/revoke", revokeBody, 403)
			capabilities(t, superadmin, base, false, false, false, false)
			editorUnchanged(t)
		})
	})

	t.Run("audit-append-only", func(t *testing.T) {
		isolated(t, func() {
			request(t, superadmin, http.MethodPost, grants, grantBody, 201)
			for _, statement := range []string{
				"UPDATE network_editor_grant_events SET reason='rewritten'",
				"DELETE FROM network_editor_grant_events",
				"TRUNCATE network_editor_grant_events",
			} {
				exec(t, "SAVEPOINT editor_audit_immutable")
				err := tx.Exec(statement).Error
				exec(t, "ROLLBACK TO SAVEPOINT editor_audit_immutable")
				exec(t, "RELEASE SAVEPOINT editor_audit_immutable")
				if err == nil {
					t.Errorf("audit history was mutable: %s", statement)
				}
			}
			count(t, "SELECT count(*) FROM network_editor_grant_events WHERE reason='Operational delegation'", 1)
			if err := models.MigrateNetworkEditorGrantEvents(tx); err != nil {
				t.Fatal(err)
			}
			count(t, "SELECT count(*) FROM network_editor_grant_events WHERE reason='Operational delegation'", 1)
		})
	})

	t.Run("audit-failure-rollback", func(t *testing.T) {
		isolated(t, func() {
			exec(t, "ALTER TABLE network_editor_grant_events ADD CONSTRAINT fixture_reject_editor_audit CHECK (false) NOT VALID")
			request(t, superadmin, http.MethodPost, grants, grantBody, 500)
			request(t, superadmin, http.MethodPost, grants+"/editor/revoke", revokeBody, 500)
			editorUnchanged(t)
			publicationUnchanged(t)
		})
	})
}
