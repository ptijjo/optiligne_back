package networks

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/publications"
)

type stubPublicationReadStore struct {
	calls     int
	network   string
	offset    int
	operation string
	err       error
}

func (s *stubPublicationReadStore) record(network, operation string, offset int) {
	s.calls++
	s.network = network
	s.operation = operation
	s.offset = offset
}
func (s *stubPublicationReadStore) GetPublicationState(_ context.Context, network string) (*publications.PublicationState, error) {
	s.record(network, "state", 0)
	legacy := "legacy"
	return &publications.PublicationState{
		NetworkID: network, Status: "legacy_recovery", Revision: 2,
		GlobalActiveLegacyVersionID: &legacy, GlobalActiveLegacyRetired: true,
		LatestEvent: &publications.PublicationEventView{Revision: 2, Action: "legacy_restored", EffectiveVersionID: "failed-build", RestoredLegacyVersionID: &legacy},
	}, s.err
}
func (s *stubPublicationReadStore) ListPublicationHistory(_ context.Context, network string, offset int) (*publications.PublicationPage[publications.PublicationEventView], error) {
	s.record(network, "history", offset)
	return &publications.PublicationPage[publications.PublicationEventView]{
		Items:  []publications.PublicationEventView{{NetworkID: network, Revision: 1, Action: "activated"}},
		Offset: offset, HasMore: true,
	}, s.err
}
func (s *stubPublicationReadStore) ListPublicationBuilds(_ context.Context, network string, offset int) (*publications.PublicationPage[publications.PublicationBuildView], error) {
	s.record(network, "builds", offset)
	return &publications.PublicationPage[publications.PublicationBuildView]{
		Items: []publications.PublicationBuildView{{NetworkID: network, EffectiveVersionID: "build-1", EverPublished: true}}, Offset: offset,
	}, s.err
}
func (s *stubPublicationReadStore) ListPublicationSources(_ context.Context, network string, offset int) (*publications.PublicationPage[publications.PublicationSourceView], error) {
	s.record(network, "sources", offset)
	return &publications.PublicationPage[publications.PublicationSourceView]{
		Items: []publications.PublicationSourceView{{NetworkID: network, VersionID: "source-1", ReviewStatus: "approved"}}, Offset: offset,
	}, s.err
}

func TestPublicationReadHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const base = "/admin/networks/network-rge/publications"
	routerFor := func(store *stubPublicationReadStore, authenticated bool) *gin.Engine {
		r := gin.New()
		g := r.Group("/admin/networks")
		if authenticated {
			g.Use(func(c *gin.Context) {
				var claims auth.Claims
				claims.Sub = "admin-1"
				c.Set("auth", claims)
				c.Next()
			})
		}
		registerPublicationReadRoutes(g, store)
		return r
	}
	request := func(r *gin.Engine, method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	for _, tc := range []struct {
		name, path, operation string
		offset                int
	}{
		{"state", base, "state", 0},
		{"history", base + "/history?offset=50", "history", 50},
		{"builds", base + "/builds?offset=100", "builds", 100},
		{"sources", base + "/sources", "sources", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &stubPublicationReadStore{}
			rec := request(routerFor(store, true), http.MethodGet, tc.path)
			if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" ||
				store.calls != 1 || store.network != "network-rge" ||
				store.operation != tc.operation || store.offset != tc.offset {
				t.Fatalf("unexpected response: %d %s; store=%+v", rec.Code, rec.Body.String(), store)
			}
			var envelope struct {
				Data map[string]json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if tc.operation == "state" {
				if string(envelope.Data["status"]) != "\"legacy_recovery\"" ||
					string(envelope.Data["activeEffectiveVersionId"]) != "null" ||
					string(envelope.Data["globalActiveLegacyVersionId"]) != "\"legacy\"" {
					t.Fatalf("wrong state projection: %s", rec.Body.String())
				}
			} else if envelope.Data["items"] == nil || envelope.Data["hasMore"] == nil || envelope.Data["offset"] == nil {
				t.Fatalf("wrong pagination projection: %s", rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "\"manifest\"") || strings.Contains(rec.Body.String(), "\"transactionId\"") {
				t.Fatal("internal data leaked")
			}
		})
	}
	t.Run("reject_invalid_offsets", func(t *testing.T) {
		for _, suffix := range []string{"history", "builds", "sources"} {
			for _, query := range []string{"offset=-1", "offset=10001", "offset=x", "offset=1.5", "offset=", "offset=0&offset=1"} {
				store := &stubPublicationReadStore{}
				rec := request(routerFor(store, true), http.MethodGet, base+"/"+suffix+"?"+query)
				if rec.Code != http.StatusBadRequest || store.calls != 0 {
					t.Fatalf("accepted invalid offset %s: %d %s", query, rec.Code, rec.Body.String())
				}
			}
		}
	})
	t.Run("errors_are_mapped_without_sql_details", func(t *testing.T) {
		for _, tc := range []struct {
			err     error
			code    int
			message string
		}{
			{publications.ErrInvalidPublicationRead, 400, "invalid_publication_read"},
			{publications.ErrNetworkNotFound, 404, "network_not_found"},
			{publications.ErrPublicationStateInconsistent, 500, "internal"},
			{errors.New("private SQL details"), 500, "internal"},
		} {
			rec := request(routerFor(&stubPublicationReadStore{err: tc.err}, true), http.MethodGet, base)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.message) ||
				strings.Contains(rec.Body.String(), "private SQL details") {
				t.Fatalf("unexpected error response: %d %s", rec.Code, rec.Body.String())
			}
		}
	})
	t.Run("unauthenticated_and_read_only", func(t *testing.T) {
		for _, suffix := range []string{"", "/history", "/builds", "/sources"} {
			store := &stubPublicationReadStore{}
			rec := request(routerFor(store, false), http.MethodGet, base+suffix)
			if rec.Code != http.StatusUnauthorized || store.calls != 0 {
				t.Fatalf("unauthenticated access: %d %s", rec.Code, rec.Body.String())
			}
			for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
				rec := request(routerFor(store, true), method, base+suffix)
				if (rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed) || store.calls != 0 {
					t.Fatalf("unexpected write route: %d %s", rec.Code, rec.Body.String())
				}
			}
		}
	})
}

func TestPublicationReadRoutesRequireAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewHandler(&stubReader{}, nil)
	handler.versionCatalog = &VersionCatalog{}
	router := gin.New()
	handler.RegisterRoutes(router)
	for _, suffix := range []string{"", "/history", "/builds", "/sources"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/networks/network-rge/publications"+suffix, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("route %s: expected authentication, got %d %s", suffix, rec.Code, rec.Body.String())
		}
	}
}
