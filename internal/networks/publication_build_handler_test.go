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
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/publications"
)

type stubPublicationBuildStore struct {
	calls    int
	input    publications.BuildInput
	policy   publications.DistancePolicy
	deadline bool
	err      error
	out      *models.NetworkPublicationBuild
}

func (s *stubPublicationBuildStore) BuildPublication(ctx context.Context, in publications.BuildInput, policy publications.DistancePolicy) (*models.NetworkPublicationBuild, error) {
	s.calls++
	s.input, s.policy = in, policy
	_, s.deadline = ctx.Deadline()
	return s.out, s.err
}

func publicationBuildTestRouter(store publicationBuildStore, authenticated bool) *gin.Engine {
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
	registerPublicationBuildRoutes(g, store)
	return r
}

func TestPublicationBuildHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const path = "/admin/networks/network-rge/publications/sources/source-1/build"
	fingerprint := strings.Repeat("a", 64)
	good := `{"expectedFingerprint":"` + fingerprint + `"}`

	t.Run("immutable_receipt_and_server_policy", func(t *testing.T) {
		createdAt := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		store := &stubPublicationBuildStore{
			out: &models.NetworkPublicationBuild{
				EffectiveVersionID: "build-1", NetworkID: "network-rge", SourceVersionID: "source-1",
				Fingerprint: fingerprint, Manifest: `{"private":"not for the client"}`,
				RequestedBy: "original-admin", CreatedAt: createdAt,
			},
		}
		rec := publicationSourceRequest(publicationBuildTestRouter(store, true), http.MethodPost, path, good)
		if rec.Code != 200 || store.calls != 1 || !store.deadline ||
			store.input.NetworkID != "network-rge" || store.input.SourceVersionID != "source-1" ||
			store.input.ExpectedFingerprint != fingerprint || store.input.RequestedBy != "admin-1" ||
			store.policy != publications.DefaultDistancePolicy() ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected build request: %d %s; %+v", rec.Code, rec.Body.String(), store)
		}
		var envelope struct {
			Data publicationBuildReceipt `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Data.EffectiveVersionID != "build-1" || envelope.Data.NetworkID != "network-rge" ||
			envelope.Data.SourceVersionID != "source-1" || envelope.Data.Fingerprint != fingerprint ||
			envelope.Data.RequestedBy != "original-admin" || !envelope.Data.CreatedAt.Equal(createdAt) {
			t.Fatalf("unexpected immutable receipt: %s", rec.Body.String())
		}
		for _, prohibited := range []string{"not for the client", `"manifest"`, `"active"`, `"everPublished"`} {
			if strings.Contains(rec.Body.String(), prohibited) {
				t.Fatalf("unexpected internal or mutable field: %s", rec.Body.String())
			}
		}
	})
	t.Run("reject_invalid_or_untrusted_payloads", func(t *testing.T) {
		for _, body := range []string{
			"", "null", "[]", "{}", `{"expectedFingerprint":null}`,
			`{"expectedFingerprint":"short"}`,
			`{"expectedFingerprint":"` + strings.Repeat("A", 64) + `"}`,
			`{"expectedFingerprint":"` + strings.Repeat("g", 64) + `"}`,
			`{"expectedFingerprint":"` + strings.Repeat("a", 65) + `"}`,
			good + " {}",
			strings.TrimSuffix(good, "}") + `,"expectedFingerprint":"` + fingerprint + `"}`,
			strings.TrimSuffix(good, "}") + `,"EXPECTEDFINGERPRINT":"` + fingerprint + `"}`,
			strings.TrimSuffix(good, "}") + `,"requestedBy":"attacker"}`,
			strings.TrimSuffix(good, "}") + `,"networkId":"other"}`,
			strings.TrimSuffix(good, "}") + `,"sourceVersionId":"other"}`,
			strings.TrimSuffix(good, "}") + `,"distancePolicy":{"blockingAboveM":9999}}`,
			strings.TrimSuffix(good, "}") + `,"activate":true}`,
			strings.TrimSuffix(good, "}") + `,"manifest":{}}`,
		} {
			store := &stubPublicationBuildStore{}
			rec := publicationSourceRequest(publicationBuildTestRouter(store, true), http.MethodPost, path, body)
			if rec.Code != 400 || store.calls != 0 {
				t.Fatalf("invalid build request accepted: %q, %d %s", body, rec.Code, rec.Body.String())
			}
		}
		store := &stubPublicationBuildStore{}
		rec := publicationSourceRequest(publicationBuildTestRouter(store, true), http.MethodPost, path,
			`{"expectedFingerprint":"`+strings.Repeat("a", maxPublicationBodyBytes)+`"}`)
		if rec.Code != 413 || store.calls != 0 {
			t.Fatalf("oversized build request accepted: %d %s", rec.Code, rec.Body.String())
		}
		rec = publicationSourceRequest(publicationBuildTestRouter(store, true), http.MethodPost, path+"?blockingAboveM=9000", good)
		if rec.Code != 400 || store.calls != 0 {
			t.Fatalf("query override accepted: %d %s", rec.Code, rec.Body.String())
		}
		rec = publicationSourceRequest(publicationBuildTestRouter(store, false), http.MethodPost, path, good)
		if rec.Code != 401 || store.calls != 0 {
			t.Fatalf("anonymous build accepted: %d %s", rec.Code, rec.Body.String())
		}
	})
	t.Run("error_contract", func(t *testing.T) {
		for _, tc := range []struct {
			err     error
			code    int
			machine string
		}{
			{publications.ErrInvalidBuild, 400, "invalid_publication_build"},
			{publications.ErrNetworkNotFound, 404, "network_not_found"},
			{publications.ErrSourceNotFound, 404, "source_not_found"},
			{publications.ErrNotOfficialSource, 409, "not_official_source"},
			{publications.ErrPreparationBlocked, 409, "preparation_blocked"},
			{publications.ErrPreparationStale, 409, "preparation_stale"},
			{publications.ErrSourceNotSealed, 409, "source_not_sealed"},
			{publications.ErrEffectiveValidationFailed, 409, "effective_validation_failed"},
			{context.DeadlineExceeded, 504, "publication_timeout"},
			{publications.ErrPreparationSnapshotMismatch, 500, "internal"},
			{publications.ErrInvalidDistancePolicy, 500, "internal"},
			{errors.New("private SQL details"), 500, "internal"},
		} {
			rec := publicationSourceRequest(publicationBuildTestRouter(&stubPublicationBuildStore{err: tc.err}, true),
				http.MethodPost, path, good)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.machine) ||
				strings.Contains(rec.Body.String(), "private SQL details") {
				t.Fatalf("wrong error mapping: %v: %d %s", tc.err, rec.Code, rec.Body.String())
			}
		}
	})
}

func TestPublicationBuildRoutesRequireAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewHandler(&stubReader{}, nil)
	handler.versionCatalog = &VersionCatalog{}
	router := gin.New()
	handler.RegisterRoutes(router)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost,
		"/admin/networks/network-rge/publications/sources/source-1/build", nil))
	if rec.Code != 401 {
		t.Fatalf("expected authentication, got %d %s", rec.Code, rec.Body.String())
	}
}
