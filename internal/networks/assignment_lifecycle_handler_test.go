package networks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
)

func TestAssignmentLifecycleHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const revokePath = "/admin/networks/network-rge/assignments/assignment-1/revoke"

	const restorePath = "/admin/networks/network-rge/versions/version-1/assignments/assignment-1/restore"

	const validBody = `{
		"expectedRevision":1,
		"reason":"Fin du contrat"
	}`

	newRouter := func(
		store *stubAssignmentStore,
		authenticated bool,
	) *gin.Engine {
		router := gin.New()

		g := router.Group("/admin/networks")

		if authenticated {
			g.Use(func(c *gin.Context) {
				var claims auth.Claims
				claims.Sub = "admin-1"

				c.Set("auth", claims)
				c.Next()
			})
		}

		registerAssignmentRoutes(g, store)

		return router
	}

	request := func(
		router *gin.Engine,
		path string,
		body string,
	) *httptest.ResponseRecorder {
		req := httptest.NewRequest(
			http.MethodPost,
			path,
			strings.NewReader(body),
		)

		req.Header.Set(
			"Content-Type",
			"application/json",
		)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		return rec
	}

	t.Run("revoke_assignment", func(t *testing.T) {
		now := time.Now().UTC()
		actor := "admin-1"

		store := &stubAssignmentStore{
			out: &models.NetworkRouteAssignment{
				ID:        "assignment-1",
				Revision:  2,
				RevokedAt: &now,
				RevokedBy: &actor,
			},
		}

		rec := request(
			newRouter(store, true),
			revokePath,
			validBody,
		)

		if rec.Code != http.StatusOK {
			t.Fatal(rec.Body.String())
		}

		if store.operation != "revoke" ||
			store.actor != "admin-1" ||
			store.networkID != "network-rge" ||
			store.assignmentID != "assignment-1" ||
			store.expectedRevision != 1 ||
			store.reason != "Fin du contrat" {
			t.Fatal("incorrect repository arguments")
		}

		var envelope struct {
			Data assignmentLifecycleResponse `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&envelope,
		); err != nil {
			t.Fatal(err)
		}

		if envelope.Data.Revision != 2 ||
			envelope.Data.RevokedAt == nil {
			t.Fatal("unexpected revocation response")
		}
	})

	t.Run("restore_assignment", func(t *testing.T) {
		store := &stubAssignmentStore{
			out: &models.NetworkRouteAssignment{
				ID:       "assignment-1",
				Revision: 3,
			},
		}

		rec := request(
			newRouter(store, true),
			restorePath,
			`{
				"expectedRevision":2,
				"reason":"Nouveau contrat"
			}`,
		)

		if rec.Code != http.StatusOK {
			t.Fatal(rec.Body.String())
		}

		if store.operation != "restore" ||
			store.versionID != "version-1" ||
			store.expectedRevision != 2 ||
			store.actor != "admin-1" {
			t.Fatal("incorrect restoration arguments")
		}

		var envelope struct {
			Data assignmentLifecycleResponse `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&envelope,
		); err != nil {
			t.Fatal(err)
		}

		if envelope.Data.Revision != 3 ||
			envelope.Data.RevokedAt != nil ||
			envelope.Data.RevokedBy != nil {
			t.Fatal("unexpected restoration response")
		}
	})

	invalidTests := []struct {
		name          string
		body          string
		authenticated bool
		want          int
	}{
		{
			"missing_reason",
			`{"expectedRevision":1}`,
			true,
			http.StatusBadRequest,
		},
		{
			"blank_reason",
			`{"expectedRevision":1,"reason":"   "}`,
			true,
			http.StatusBadRequest,
		},
		{
			"missing_revision",
			`{"reason":"Test"}`,
			true,
			http.StatusBadRequest,
		},
		{
			"zero_revision",
			`{"expectedRevision":0,"reason":"Test"}`,
			true,
			http.StatusBadRequest,
		},
		{
			"reason_too_long",
			`{"expectedRevision":1,"reason":"` +
				strings.Repeat("x", 501) + `"}`,
			true,
			http.StatusBadRequest,
		},
		{
			"reject_actor_injection",
			`{"expectedRevision":1,"reason":"Test","actor":"fake"}`,
			true,
			http.StatusBadRequest,
		},
		{
			"requires_authentication",
			validBody,
			false,
			http.StatusUnauthorized,
		},
	}

	for _, tc := range invalidTests {
		t.Run(tc.name, func(t *testing.T) {
			store := &stubAssignmentStore{}

			rec := request(
				newRouter(store, tc.authenticated),
				revokePath,
				tc.body,
			)

			if rec.Code != tc.want {
				t.Fatalf(
					"expected %d, got %d: %s",
					tc.want,
					rec.Code,
					rec.Body.String(),
				)
			}

			if store.calls != 0 {
				t.Fatal("repository must not be called")
			}
		})
	}

	errorTests := []struct {
		name string
		path string
		err  error
		want int
	}{
		{
			"stale_revision",
			revokePath,
			assignments.ErrRevisionConflict,
			http.StatusConflict,
		},
		{
			"invalid_state",
			revokePath,
			assignments.ErrAssignmentState,
			http.StatusConflict,
		},
		{
			"unknown_assignment",
			revokePath,
			assignments.ErrAssignmentNotFound,
			http.StatusNotFound,
		},
		{
			"missing_route",
			restorePath,
			assignments.ErrRouteNotFound,
			http.StatusNotFound,
		},
		{
			"active_version",
			restorePath,
			assignments.ErrActiveVersion,
			http.StatusConflict,
		},
	}

	for _, tc := range errorTests {
		t.Run(tc.name, func(t *testing.T) {
			store := &stubAssignmentStore{
				err: tc.err,
			}

			rec := request(
				newRouter(store, true),
				tc.path,
				validBody,
			)

			if rec.Code != tc.want {
				t.Fatalf(
					"expected %d, got %d",
					tc.want,
					rec.Code,
				)
			}
		})
	}
}
