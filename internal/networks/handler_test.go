package networks

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

type stubReader struct {
	networks []NetworkSummary
	versions []VersionSummary

	listErr     error
	versionsErr error

	receivedNetworkID string
	listCalls         int
	versionCalls      int
}

func (s *stubReader) List(
	_ context.Context,
) ([]NetworkSummary, error) {
	s.listCalls++
	return s.networks, s.listErr
}

func (s *stubReader) Versions(
	_ context.Context,
	networkID string,
) ([]VersionSummary, error) {
	s.versionCalls++
	s.receivedNetworkID = networkID

	return s.versions, s.versionsErr
}

func TestHandler_List(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &stubReader{
		networks: []NetworkSummary{
			{
				ID:   "network-rge",
				Code: "rge",
				Name: "Grand Est",
			},
		},
	}

	handler := NewHandler(repo, nil)

	router := gin.New()
	router.GET("/admin/networks", handler.list)

	req := httptest.NewRequest(
		http.MethodGet,
		"/admin/networks",
		nil,
	)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s",
			rec.Code, rec.Body.String())
	}

	if repo.listCalls != 1 {
		t.Fatalf("expected one repository call, got %d",
			repo.listCalls)
	}
}

func TestHandler_Versions(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &stubReader{
		versions: []VersionSummary{
			{
				ID:        "rge-v1",
				NetworkID: "network-rge",
			},
		},
	}

	handler := NewHandler(repo, nil)

	router := gin.New()
	router.GET(
		"/admin/networks/:networkId/versions",
		handler.versions,
	)

	req := httptest.NewRequest(
		http.MethodGet,
		"/admin/networks/network-rge/versions",
		nil,
	)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	if repo.receivedNetworkID != "network-rge" {
		t.Errorf("unexpected network ID: %s",
			repo.receivedNetworkID)
	}

	if repo.versionCalls != 1 {
		t.Errorf("expected one repository call")
	}
}

func TestHandler_NetworkNotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &stubReader{
		versionsErr: ErrNetworkNotFound,
	}

	handler := NewHandler(repo, nil)

	router := gin.New()
	router.GET(
		"/admin/networks/:networkId/versions",
		handler.versions,
	)

	req := httptest.NewRequest(
		http.MethodGet,
		"/admin/networks/unknown/versions",
		nil,
	)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestHandler_InternalError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name string
		path string
		repo *stubReader
	}{
		{
			name: "list_failure",
			path: "/admin/networks",
			repo: &stubReader{
				listErr: errors.New("database unavailable"),
			},
		},
		{
			name: "versions_failure",
			path: "/admin/networks/network-rge/versions",
			repo: &stubReader{
				versionsErr: errors.New("database unavailable"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := NewHandler(tc.repo, nil)

			router := gin.New()
			router.GET("/admin/networks", handler.list)
			router.GET(
				"/admin/networks/:networkId/versions",
				handler.versions,
			)

			req := httptest.NewRequest(
				http.MethodGet,
				tc.path,
				nil,
			)

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("expected 500, got %d", rec.Code)
			}
		})
	}
}

func TestHandler_RequiresAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &stubReader{}
	handler := NewHandler(repo, nil)

	router := gin.New()

	// Enregistrement réel avec le middleware JWT.
	handler.RegisterRoutes(router)

	paths := []string{
		"/admin/networks",
		"/admin/networks/network-rge/versions",
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(
				http.MethodGet,
				path,
				nil,
			)

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d", rec.Code)
			}
		})
	}

	if repo.listCalls != 0 || repo.versionCalls != 0 {
		t.Fatal("unauthenticated requests must not access the repository")
	}
}
