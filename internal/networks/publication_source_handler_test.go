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
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/overrides"
	"github.com/ptijjo/optiligne_back/internal/publications"
)

type stubPublicationSourceStore struct {
	calls    int
	network  string
	version  string
	input    publications.SourceReviewInput
	report   *publications.PreflightReport
	err      error
	deadline bool
}

func (s *stubPublicationSourceStore) GetSource(_ context.Context, network, version string) (*publications.SourceView, error) {
	s.calls++
	s.network, s.version = network, version
	return &publications.SourceView{
		NetworkID: network, VersionID: version, Checksum: "checksum-1",
		Kind: models.FeedVersionOfficial, ReviewStatus: models.FeedSourceUnverified,
	}, s.err
}

func (s *stubPublicationSourceStore) ReviewSource(ctx context.Context, in publications.SourceReviewInput) (*publications.SourceView, error) {
	s.calls++
	s.input = in
	_, s.deadline = ctx.Deadline()
	return &publications.SourceView{
		NetworkID: in.NetworkID, VersionID: in.VersionID, Checksum: in.ExpectedChecksum,
		Kind: models.FeedVersionOfficial, ReviewStatus: in.Status,
		ReviewedBy: &in.ReviewedBy, ReviewReason: &in.Reason,
	}, s.err
}

func (s *stubPublicationSourceStore) Preflight(ctx context.Context, network, version string) (*publications.PreflightReport, error) {
	s.calls++
	s.network, s.version = network, version
	_, s.deadline = ctx.Deadline()
	return s.report, s.err
}

func publicationSourceTestRouter(store publicationSourceStore, authenticated bool) *gin.Engine {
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
	registerPublicationSourceRoutes(g, store)
	return r
}

func publicationSourceRequest(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	return rec
}

func TestPublicationSourceHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const path = "/admin/networks/network-rge/publications/sources/source-1"
	const good = `{"expectedChecksum":"checksum-1","status":"approved","reason":"  Provider verified  "}`
	t.Run("source_detail", func(t *testing.T) {
		store := &stubPublicationSourceStore{}
		rec := publicationSourceRequest(publicationSourceTestRouter(store, true), http.MethodGet, path, "")
		if rec.Code != 200 || store.calls != 1 || store.network != "network-rge" ||
			store.version != "source-1" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected source detail: %d %s; %+v", rec.Code, rec.Body.String(), store)
		}
		for _, field := range []string{`"networkId":"network-rge"`, `"versionId":"source-1"`, `"reviewStatus":"unverified"`, `"reviewedBy":null`} {
			if !strings.Contains(rec.Body.String(), field) {
				t.Fatalf("missing source field %s: %s", field, rec.Body.String())
			}
		}
	})
	t.Run("review_uses_authenticated_actor", func(t *testing.T) {
		for _, status := range []models.FeedSourceReviewStatus{models.FeedSourceApproved, models.FeedSourceTest} {
			store := &stubPublicationSourceStore{}
			body := strings.Replace(good, "approved", string(status), 1)
			rec := publicationSourceRequest(publicationSourceTestRouter(store, true), http.MethodPost, path+"/review", body)
			if rec.Code != http.StatusCreated || store.calls != 1 || !store.deadline ||
				store.input.NetworkID != "network-rge" || store.input.VersionID != "source-1" ||
				store.input.ExpectedChecksum != "checksum-1" || store.input.Status != status ||
				store.input.ReviewedBy != "admin-1" || store.input.Reason != "Provider verified" {
				t.Fatalf("unexpected review: %d %s; %+v", rec.Code, rec.Body.String(), store.input)
			}
			if !strings.Contains(rec.Body.String(), `"reviewedBy":"admin-1"`) ||
				rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("missing actor or no-store: %s", rec.Body.String())
			}
		}
	})
	t.Run("invalid_review_is_rejected_before_repository", func(t *testing.T) {
		for _, body := range []string{
			"",
			"null",
			"[]",
			`{}`,
			`{"expectedChecksum":"checksum-1","status":"unverified","reason":"Test"}`,
			`{"expectedChecksum":"checksum-1","status":"approved","reason":"   "}`,
			`{"expectedChecksum":"checksum-1","status":"approved","reason":null}`,
			`{"expectedChecksum":"checksum-1","status":"approved","reason":"\u0000"}`,
			`{"expectedChecksum":" checksum-1","status":"approved","reason":"OK"}`,
			`{"status":"approved","reason":"OK"}`,
			`{"expectedChecksum":"checksum-1","reason":"OK"}`,
			`{"expectedChecksum":"checksum-1","status":"approved","reason":"` + strings.Repeat("é", 501) + `"}`,
			strings.TrimSuffix(good, "}") + `,"reviewedBy":"attacker"}`,
			strings.TrimSuffix(good, "}") + `,"networkId":"other"}`,
			strings.TrimSuffix(good, "}") + `,"versionId":"other"}`,
			strings.TrimSuffix(good, "}") + `,"policy":{"blockingAboveM":9000}}`,
			strings.TrimSuffix(good, "}") + `,"status":"test"}`,
			strings.TrimSuffix(good, "}") + `,"STATUS":"test"}`,
			good + " {}",
			good + " null",
			`{"expectedChecksum":"checksum-1","status":"approved","reason":"` + string([]byte{0xff}) + `"}`,
		} {
			store := &stubPublicationSourceStore{}
			rec := publicationSourceRequest(publicationSourceTestRouter(store, true), http.MethodPost, path+"/review", body)
			if rec.Code != 400 || store.calls != 0 {
				t.Fatalf("invalid review accepted: %q, %d %s", body, rec.Code, rec.Body.String())
			}
		}
		store := &stubPublicationSourceStore{}
		rec := publicationSourceRequest(publicationSourceTestRouter(store, true), http.MethodPost, path+"/review",
			`{"expectedChecksum":"checksum-1","status":"approved","reason":"`+strings.Repeat("a", maxPublicationBodyBytes)+`"}`)
		if rec.Code != 413 || store.calls != 0 {
			t.Fatalf("oversized request accepted: %d %s", rec.Code, rec.Body.String())
		}
	})
	t.Run("preflight_exposes_summary_not_internal_manifest", func(t *testing.T) {
		fingerprint := strings.Repeat("a", 64)
		store := &stubPublicationSourceStore{
			report: &publications.PreflightReport{
				Source: publications.SourceView{NetworkID: "network-rge", VersionID: "source-1", ReviewStatus: models.FeedSourceApproved},
				Stats:  publications.PreflightStats{AssignedRoutes: 3},
				Corrections: overrides.PublicationCorrectionReadiness{
					Total: 1, Ready: 1,
					Revisions: []overrides.PublicationCorrectionRevision{{OverrideID: "private-override-id"}},
				},
				OperationalChecksPassed: true, CorrectionChecksPassed: true, ScheduleChecksPassed: true,
				DistancePolicy:    publications.DefaultDistancePolicy(),
				DistanceEvaluated: true, DistanceChecksPassed: true,
				ReadyForPreparation: true, PreparationFingerprint: fingerprint,
				PreparationManifest: &publications.PreparationManifest{NetworkID: "private-manifest"},
			},
		}
		router := publicationSourceTestRouter(store, true)
		rec := publicationSourceRequest(router, http.MethodGet, path+"/preflight", "")
		if rec.Code != 200 || store.calls != 1 || !store.deadline ||
			store.network != "network-rge" || store.version != "source-1" {
			t.Fatalf("unexpected preflight: %d %s", rec.Code, rec.Body.String())
		}
		var envelope struct {
			Data publicationPreflightResponse `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Data.PreparationFingerprint != fingerprint || !envelope.Data.ReadyForPreparation ||
			envelope.Data.Stats.AssignedRoutes != 3 || envelope.Data.Corrections.Total != 1 ||
			envelope.Data.DistancePolicy != publications.DefaultDistancePolicy() ||
			envelope.Data.Blockers == nil || envelope.Data.Warnings == nil {
			t.Fatalf("unexpected preflight payload: %s", rec.Body.String())
		}
		for _, secret := range []string{"private-override-id", "private-manifest", `"revisions"`, `"preparationManifest"`} {
			if strings.Contains(rec.Body.String(), secret) {
				t.Fatalf("internal data leaked: %s", rec.Body.String())
			}
		}
		store.report.ReadyForPreparation = false
		store.report.Blockers = []publications.PreflightIssue{{Code: "source_is_test", Count: 1}}
		rec = publicationSourceRequest(router, http.MethodGet, path+"/preflight", "")
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"readyForPreparation":false`) ||
			!strings.Contains(rec.Body.String(), `"code":"source_is_test"`) ||
			strings.Contains(rec.Body.String(), `"preparationFingerprint"`) {
			t.Fatalf("blocked preflight must remain readable without fingerprint: %d %s", rec.Code, rec.Body.String())
		}
	})
	t.Run("reject_caller_controlled_policy_and_unsigned_access", func(t *testing.T) {
		for _, tc := range []struct{ method, suffix, body string }{
			{http.MethodGet, "/preflight?blockingAboveM=9000", ""},
			{http.MethodGet, "/preflight", `{"blockingAboveM":9000}`},
			{http.MethodPost, "/review?reviewedBy=attacker", good},
			{http.MethodGet, "?networkId=other", ""},
		} {
			store := &stubPublicationSourceStore{}
			rec := publicationSourceRequest(publicationSourceTestRouter(store, true), tc.method, path+tc.suffix, tc.body)
			if rec.Code != 400 || store.calls != 0 {
				t.Fatalf("unexpected caller options: %d %s", rec.Code, rec.Body.String())
			}
		}
		for _, tc := range []struct{ method, suffix, body string }{
			{http.MethodGet, "", ""},
			{http.MethodGet, "/preflight", ""},
			{http.MethodPost, "/review", good},
		} {
			store := &stubPublicationSourceStore{}
			rec := publicationSourceRequest(publicationSourceTestRouter(store, false), tc.method, path+tc.suffix, tc.body)
			if rec.Code != 401 || store.calls != 0 {
				t.Fatalf("unauthenticated request reached store: %d %s", rec.Code, rec.Body.String())
			}
		}
	})
	t.Run("error_contract", func(t *testing.T) {
		for _, tc := range []struct {
			err     error
			code    int
			machine string
		}{
			{publications.ErrInvalidSourceReview, 400, "invalid_source_review"},
			{publications.ErrInvalidPreflight, 400, "invalid_preflight"},
			{publications.ErrNetworkNotFound, 404, "network_not_found"},
			{publications.ErrSourceNotFound, 404, "source_not_found"},
			{publications.ErrNotOfficialSource, 409, "not_official_source"},
			{publications.ErrActiveSource, 409, "active_source"},
			{publications.ErrChecksumConflict, 409, "checksum_conflict"},
			{publications.ErrSourceAlreadyReviewed, 409, "source_already_reviewed"},
			{context.DeadlineExceeded, 504, "publication_timeout"},
			{publications.ErrInvalidDistancePolicy, 500, "internal"},
			{errors.New("private SQL details"), 500, "internal"},
		} {
			rec := publicationSourceRequest(publicationSourceTestRouter(&stubPublicationSourceStore{err: tc.err}, true),
				http.MethodPost, path+"/review", good)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.machine) ||
				strings.Contains(rec.Body.String(), "private SQL details") {
				t.Fatalf("wrong error mapping: %v: %d %s", tc.err, rec.Code, rec.Body.String())
			}
		}
	})
}

func TestPublicationSourceRoutesRequireAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewHandler(&stubReader{}, nil)
	handler.versionCatalog = &VersionCatalog{}
	router := gin.New()
	handler.RegisterRoutes(router)
	const path = "/admin/networks/network-rge/publications/sources/source-1"
	for _, tc := range []struct{ method, suffix string }{
		{http.MethodGet, ""}, {http.MethodGet, "/preflight"}, {http.MethodPost, "/review"},
	} {
		rec := publicationSourceRequest(router, tc.method, path+tc.suffix, "")
		if rec.Code != 401 {
			t.Fatalf("route %s %s: expected authentication, got %d %s", tc.method, tc.suffix, rec.Code, rec.Body.String())
		}
	}
}
