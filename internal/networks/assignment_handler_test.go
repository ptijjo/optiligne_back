package networks

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
)

type stubAssignmentStore struct {
	page             *assignments.AssignmentPage
	out              *models.NetworkRouteAssignment
	err              error
	calls            int
	networkID        string
	versionID        string
	offset           int
	createInput      assignments.CreateInput
	assignmentID     string
	actor            string
	reason           string
	expectedRevision int64
	operation        string
}

func (s *stubAssignmentStore) ListForVersion(
	_ context.Context,
	networkID string,
	versionID string,
	offset int,
) (*assignments.AssignmentPage, error) {
	s.calls++

	s.networkID = networkID
	s.versionID = versionID
	s.offset = offset

	return s.page, s.err
}

func (s *stubAssignmentStore) Create(
	_ context.Context,
	in assignments.CreateInput,
) (*models.NetworkRouteAssignment, error) {
	s.calls++
	s.createInput = in

	return s.out, s.err
}

func TestAssignmentHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const path = "/admin/networks/network-rge/versions/version-1/assignments"

	validBody := `{
		"routeId":"rge:R1",
		"operatorId":"operator-1",
		"depotId":"depot-1"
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
		method string,
		url string,
		body string,
	) *httptest.ResponseRecorder {
		req := httptest.NewRequest(
			method,
			url,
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

	t.Run("list_assignments", func(t *testing.T) {
		store := &stubAssignmentStore{
			page: &assignments.AssignmentPage{
				Items: []assignments.AssignmentView{
					{
						NetworkRouteAssignment: models.NetworkRouteAssignment{
							ID:         "assignment-1",
							NetworkID:  "network-rge",
							RouteID:    "rge:R1",
							OperatorID: "operator-1",
							DepotID:    "depot-1",
							Revision:   1,
						},
						RoutePresent: true,
					},
				},
				Offset: 100,
			},
		}

		rec := request(
			newRouter(store, true),
			http.MethodGet,
			path+"?offset=100",
			"",
		)

		if rec.Code != http.StatusOK {
			t.Fatal(rec.Body.String())
		}

		if store.networkID != "network-rge" ||
			store.versionID != "version-1" ||
			store.offset != 100 {
			t.Fatal("incorrect repository arguments")
		}

		var envelope struct {
			Data assignmentPageResponse `json:"data"`
		}

		if err := json.Unmarshal(
			rec.Body.Bytes(),
			&envelope,
		); err != nil {
			t.Fatal(err)
		}

		if len(envelope.Data.Items) != 1 ||
			!envelope.Data.Items[0].RoutePresent ||
			envelope.Data.Items[0].RouteID != "rge:R1" {
			t.Fatal("unexpected response")
		}
	})

	t.Run("create_assignment", func(t *testing.T) {
		store := &stubAssignmentStore{
			out: &models.NetworkRouteAssignment{
				ID:         "assignment-1",
				NetworkID:  "network-rge",
				RouteID:    "rge:R1",
				OperatorID: "operator-1",
				DepotID:    "depot-1",
				CreatedBy:  "admin-1",
				Revision:   1,
			},
		}

		rec := request(
			newRouter(store, true),
			http.MethodPost,
			path,
			validBody,
		)

		if rec.Code != http.StatusCreated {
			t.Fatal(rec.Body.String())
		}

		if store.createInput.CreatedBy != "admin-1" ||
			store.createInput.NetworkID != "network-rge" ||
			store.createInput.VersionID != "version-1" ||
			store.createInput.RouteID != "rge:R1" ||
			store.createInput.OperatorID != "operator-1" ||
			store.createInput.DepotID != "depot-1" {
			t.Fatal("incorrect repository arguments")
		}
	})

	tests := []struct {
		name          string
		method        string
		url           string
		body          string
		authenticated bool
		want          int
	}{
		{
			"reject_negative_offset",
			http.MethodGet,
			path + "?offset=-1",
			"",
			true,
			http.StatusBadRequest,
		},
		{
			"reject_invalid_offset",
			http.MethodGet,
			path + "?offset=abc",
			"",
			true,
			http.StatusBadRequest,
		},
		{
			"reject_unauthenticated_creation",
			http.MethodPost,
			path,
			validBody,
			false,
			http.StatusUnauthorized,
		},
		{
			"reject_actor_injection",
			http.MethodPost,
			path,
			`{"createdBy":"other-admin"}`,
			true,
			http.StatusBadRequest,
		},
		{
			"reject_multiple_json_objects",
			http.MethodPost,
			path,
			validBody + `{}`,
			true,
			http.StatusBadRequest,
		},
		{
			"reject_large_body",
			http.MethodPost,
			path,
			`{"routeId":"` + strings.Repeat("x", 9000) + `"}`,
			true,
			http.StatusRequestEntityTooLarge,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &stubAssignmentStore{}

			rec := request(
				newRouter(store, tc.authenticated),
				tc.method,
				tc.url,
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
		err  error
		want int
	}{
		{
			"duplicate_assignment",
			assignments.ErrAlreadyAssigned,
			http.StatusConflict,
		},
		{
			"unknown_route",
			assignments.ErrRouteNotFound,
			http.StatusNotFound,
		},
		{
			"wrong_depot",
			assignments.ErrInvalidDepot,
			http.StatusBadRequest,
		},
		{
			"active_version",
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
				http.MethodPost,
				path,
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

func TestAssignmentRoutesRequireAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)

	handler := NewHandler(&stubReader{}, nil)
	handler.versionCatalog = &VersionCatalog{}

	router := gin.New()
	handler.RegisterRoutes(router)

	const path = "/admin/networks/network-rge/versions/version-1/assignments"

	for _, method := range []string{
		http.MethodGet,
		http.MethodPost,
	} {
		t.Run(method, func(t *testing.T) {
			req := httptest.NewRequest(
				method,
				path,
				nil,
			)

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf(
					"expected 401, got %d: %s",
					rec.Code,
					rec.Body.String(),
				)
			}
		})
	}

	protectedRoutes := []struct {
		method string
		path   string
	}{
		{
			http.MethodGet,
			"/admin/networks/network-rge/assignment-options",
		},
		{
			http.MethodGet,
			"/admin/networks/network-rge/assignments/a1/history",
		},
		{
			http.MethodPost,
			"/admin/networks/network-rge/assignments/a1/revoke",
		},
		{
			http.MethodPost,
			"/admin/networks/network-rge/versions/version-1/assignments/a1/restore",
		},
	}

	for _, route := range protectedRoutes {
		t.Run(route.method+"_"+route.path, func(t *testing.T) {
			req := httptest.NewRequest(
				route.method,
				route.path,
				nil,
			)

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf(
					"expected 401, got %d",
					rec.Code,
				)
			}
		})
	}
}

func (s *stubAssignmentStore) Revoke(
	_ context.Context,
	networkID, assignmentID, actor, reason string,
	expectedRevision int64,
) (*models.NetworkRouteAssignment, error) {
	s.calls++

	s.networkID = networkID
	s.assignmentID = assignmentID
	s.actor = actor
	s.reason = reason
	s.expectedRevision = expectedRevision
	s.operation = "revoke"

	return s.out, s.err
}

func (s *stubAssignmentStore) Restore(
	_ context.Context,
	networkID, versionID, assignmentID, actor, reason string,
	expectedRevision int64,
) (*models.NetworkRouteAssignment, error) {
	s.calls++

	s.networkID = networkID
	s.versionID = versionID
	s.assignmentID = assignmentID
	s.actor = actor
	s.reason = reason
	s.expectedRevision = expectedRevision
	s.operation = "restore"

	return s.out, s.err
}

func (s *stubAssignmentStore) ListHistory(
	_ context.Context,
	networkID string,
	assignmentID string,
	offset int,
) (*assignments.AssignmentHistoryPage, error) {
	s.calls++

	s.networkID = networkID
	s.assignmentID = assignmentID
	s.offset = offset

	return &assignments.AssignmentHistoryPage{
		Items:  []assignments.AssignmentEvent{},
		Offset: offset,
	}, s.err
}

func (s *stubAssignmentStore) ListOptions(
	_ context.Context,
	networkID string,
	offset int,
) (*assignments.AssignmentOptionsPage, error) {
	s.calls++

	s.networkID = networkID
	s.offset = offset

	return &assignments.AssignmentOptionsPage{
		Items:  []assignments.AssignmentOption{},
		Offset: offset,
	}, s.err
}
