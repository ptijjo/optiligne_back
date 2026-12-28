package networks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/publications"
)

type stubPublicationLifecycleStore struct {
	calls    int
	input    any
	policy   publications.DistancePolicy
	deadline bool
	err      error
}

func (s *stubPublicationLifecycleStore) result(ctx context.Context, input any, policy publications.DistancePolicy, action, network, target, fp, actor, reason string, revision int64) (*models.NetworkPublicationEvent, error) {
	s.calls++
	s.input, s.policy = input, policy
	_, s.deadline = ctx.Deadline()
	if s.err != nil {
		return nil, s.err
	}
	return &models.NetworkPublicationEvent{
		ID: "event", NetworkID: network, EffectiveVersionID: target,
		Fingerprint: fp, RequestedBy: actor, Reason: reason, Revision: revision + 1, Action: action,
	}, nil
}

func (s *stubPublicationLifecycleStore) ActivatePublication(ctx context.Context, in publications.ActivationInput, p publications.DistancePolicy) (*models.NetworkPublicationEvent, error) {
	return s.result(ctx, in, p, "activated", in.NetworkID, in.EffectiveVersionID, in.ExpectedFingerprint, in.RequestedBy, in.Reason, in.ExpectedRevision)
}

func (s *stubPublicationLifecycleStore) RollbackPublication(ctx context.Context, in publications.RollbackInput, p publications.DistancePolicy) (*models.NetworkPublicationEvent, error) {
	return s.result(ctx, in, p, "rolled_back", in.NetworkID, in.EffectiveVersionID, in.ExpectedFingerprint, in.RequestedBy, in.Reason, in.ExpectedRevision)
}

func (s *stubPublicationLifecycleStore) RestoreLegacyPublication(ctx context.Context, in publications.LegacyRecoveryInput, p publications.DistancePolicy) (*models.NetworkPublicationEvent, error) {
	return s.result(ctx, in, p, "legacy_restored", in.NetworkID, in.EffectiveVersionID, in.ExpectedFingerprint, in.RequestedBy, in.Reason, in.ExpectedRevision)
}

func publicationLifecycleTestRouter(store publicationLifecycleStore, authenticated bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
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
	registerPublicationLifecycleRoutes(g, store)
	return r
}

func TestPublicationLifecycleHandler(t *testing.T) {
	const path = "/admin/networks/network-rge/publications/builds/effective-1"
	fp := strings.Repeat("a", 64)
	common := func(rev int) string {
		return fmt.Sprintf(`"expectedFingerprint":"%s","expectedRevision":%d,"reason":"  Reviewed operation  ","confirmed":true`, fp, rev)
	}
	first := "{" + common(0) + `,"expectedPreviousVersionId":null,"retireLegacyVersionId":"legacy"}`
	resume := "{" + common(2) + `,"expectedPreviousVersionId":"effective-0","resumeLegacyVersionId":"legacy"}`
	rollback := "{" + common(3) + `,"expectedCurrentVersionId":"effective-2"}`
	recovery := "{" + common(1) + `,"legacyVersionId":"legacy"}`
	t.Run("maps_reviewed_actions", func(t *testing.T) {
		for _, tc := range []struct {
			action, body, event string
			rev                 int64
		}{
			{"activate", first, "activated", 1},
			{"activate", resume, "activated", 3},
			{"rollback", rollback, "rolled_back", 4},
			{"restore-legacy", recovery, "legacy_restored", 2},
		} {
			s := &stubPublicationLifecycleStore{}
			rec := publicationSourceRequest(publicationLifecycleTestRouter(s, true), http.MethodPost, path+"/"+tc.action, tc.body)
			var envelope struct {
				Data publications.PublicationEventView `json:"data"`
			}
			if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &envelope) != nil {
				t.Fatalf("unexpected receipt: %d %s", rec.Code, rec.Body.String())
			}
			e := envelope.Data
			if s.calls != 1 || s.policy != publications.DefaultDistancePolicy() || !s.deadline ||
				e.RequestedBy != "admin-1" || e.NetworkID != "network-rge" || e.EffectiveVersionID != "effective-1" ||
				e.Reason != "Reviewed operation" || e.Fingerprint != fp || e.Revision != tc.rev || e.Action != tc.event ||
				strings.Contains(rec.Body.String(), "transaction_id") {
				t.Fatalf("unexpected result: %+v", e)
			}
			switch in := s.input.(type) {
			case publications.ActivationInput:
				if tc.rev == 1 && (in.ExpectedPreviousVersionID != nil || in.RetireLegacyVersionID == nil || *in.RetireLegacyVersionID != "legacy") {
					t.Fatalf("wrong cutover: %+v", in)
				}
				if tc.rev == 3 && (in.ExpectedPreviousVersionID == nil || *in.ExpectedPreviousVersionID != "effective-0" ||
					in.ResumeLegacyVersionID == nil || *in.ResumeLegacyVersionID != "legacy") {
					t.Fatalf("wrong resume: %+v", in)
				}
			case publications.RollbackInput:
				if in.ExpectedCurrentVersionID != "effective-2" {
					t.Fatalf("wrong current version: %+v", in)
				}
			case publications.LegacyRecoveryInput:
				if in.LegacyVersionID != "legacy" {
					t.Fatalf("wrong legacy: %+v", in)
				}
			default:
				t.Fatal("wrong input type")
			}
		}
	})
	t.Run("rejects_unreviewed_or_untrusted_commands", func(t *testing.T) {
		for _, tc := range []struct {
			action, body string
			code         int
		}{
			{"activate", strings.Replace(first, `,"confirmed":true`, "", 1), 400},
			{"activate", strings.Replace(first, `"confirmed":true`, `"confirmed":false`, 1), 400},
			{"activate", strings.Replace(first, `"expectedRevision":0,`, "", 1), 400},
			{"activate", strings.Replace(first, `"expectedRevision":0`, `"expectedRevision":null`, 1), 400},
			{"activate", strings.Replace(first, fp, "short", 1), 400},
			{"activate", strings.Replace(first, "  Reviewed operation  ", "   ", 1), 400},
			{"activate", strings.Replace(first, "  Reviewed operation  ", strings.Repeat("a", 501), 1), 400},
			{"activate", strings.Replace(first, `"expectedRevision":0`, `"expectedRevision":1`, 1), 400},
			{"activate", strings.TrimSuffix(first, "}") + `,"resumeLegacyVersionId":"legacy"}`, 400},
			{"activate", strings.TrimSuffix(first, "}") + `,"requestedBy":"forged"}`, 400},
			{"activate", strings.TrimSuffix(first, "}") + `,"distancePolicy":{}}`, 400},
			{"activate", strings.TrimSuffix(first, "}") + `,"CONFIRMED":false}`, 400},
			{"activate", first + "{}", 400},
			{"activate?force=true", first, 400},
			{"activate", strings.Repeat("x", maxPublicationBodyBytes+1), 413},
			{"rollback", "{" + common(3) + "}", 400},
			{"rollback", strings.Replace(rollback, "effective-2", "effective-1", 1), 400},
			{"rollback", strings.Replace(rollback, `"expectedRevision":3`, `"expectedRevision":0`, 1), 400},
			{"restore-legacy", strings.Replace(recovery, `"expectedRevision":1`, `"expectedRevision":2`, 1), 400},
			{"restore-legacy", "{" + common(1) + "}", 400},
			{"restore-legacy", strings.TrimSuffix(recovery, "}") + `,"retireLegacyVersionId":"legacy"}`, 400},
		} {
			s := &stubPublicationLifecycleStore{}
			rec := publicationSourceRequest(publicationLifecycleTestRouter(s, true), http.MethodPost, path+"/"+tc.action, tc.body)
			if rec.Code != tc.code || s.calls != 0 {
				t.Fatalf("%s %s: %d %s (calls %d)", tc.action, tc.body, rec.Code, rec.Body.String(), s.calls)
			}
		}
	})
	t.Run("error_contract", func(t *testing.T) {
		for _, tc := range []struct {
			err     error
			code    int
			machine string
		}{
			{publications.ErrInvalidActivation, 400, "invalid_activation"},
			{publications.ErrInvalidRollback, 400, "invalid_rollback"},
			{publications.ErrInvalidLegacyRecovery, 400, "invalid_legacy_recovery"},
			{publications.ErrPublicationBuildNotFound, 404, "publication_build_not_found"},
			{publications.ErrActivationConflict, 409, "publication_revision_conflict"},
			{publications.ErrActivationAlreadyPublished, 409, "already_published"},
			{publications.ErrActivationRejected, 409, "activation_rejected"},
			{publications.ErrActivationIdentityConflict, 409, "publication_identity_conflict"},
			{publications.ErrActivationExpired, 409, "publication_expired"},
			{publications.ErrRollbackNotPreviouslyPublished, 409, "rollback_not_previously_published"},
			{publications.ErrRollbackExpired, 409, "rollback_expired"},
			{fmt.Errorf("%w: %w", publications.ErrLegacyRecoveryUnsafe, publications.ErrRollbackExpired), 409, "legacy_recovery_unsafe"},
			{publications.ErrPreparationStale, 409, "preparation_stale"},
			{publications.ErrActivationIsolation, 500, "internal"},
			{context.DeadlineExceeded, 504, "publication_timeout"},
			{errors.New("private SQL details"), 500, "internal"},
		} {
			s := &stubPublicationLifecycleStore{err: tc.err}
			rec := publicationSourceRequest(publicationLifecycleTestRouter(s, true), http.MethodPost, path+"/activate", first)
			if rec.Code != tc.code || s.calls != 1 || !strings.Contains(rec.Body.String(), tc.machine) || strings.Contains(rec.Body.String(), "private SQL details") {
				t.Fatalf("wrong mapping for %v: %d %s", tc.err, rec.Code, rec.Body.String())
			}
		}
	})
}

func TestPublicationLifecycleRoutesRequireAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewHandler(&stubReader{}, nil)
	handler.versionCatalog = &VersionCatalog{}
	router := gin.New()
	handler.RegisterRoutes(router)
	for _, action := range []string{"activate", "rollback", "restore-legacy"} {
		path := "/admin/networks/network-rge/publications/builds/effective-1/" + action
		rec := publicationSourceRequest(router, http.MethodPost, path, "{}")
		if rec.Code != 401 {
			t.Fatalf("%s: expected authentication, got %d %s", action, rec.Code, rec.Body.String())
		}
		s := &stubPublicationLifecycleStore{}
		rec = publicationSourceRequest(publicationLifecycleTestRouter(s, false), http.MethodPost, path, "{}")
		if rec.Code != 401 || s.calls != 0 {
			t.Fatalf("%s: missing handler protection", action)
		}
	}
}
