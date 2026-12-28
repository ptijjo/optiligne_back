package networks

import (
	"context"

	"github.com/ptijjo/optiligne_back/internal/assignments"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"gorm.io/gorm"
)

type authorizedAssignmentStore struct {
	*assignments.Repository
	db *gorm.DB
}

var _ assignmentStore = (*authorizedAssignmentStore)(nil)

func (s *authorizedAssignmentStore) Create(ctx context.Context, in assignments.CreateInput) (*models.NetworkRouteAssignment, error) {
	return networkaccess.EditorWrite(ctx, s.db, in.CreatedBy, in.NetworkID, func(tx *gorm.DB) (*models.NetworkRouteAssignment, error) {
		return assignments.NewRepository(tx).Create(ctx, in)
	})
}

func (s *authorizedAssignmentStore) Revoke(ctx context.Context, networkID, assignmentID, actor, reason string, expectedRevision int64) (*models.NetworkRouteAssignment, error) {
	return networkaccess.EditorWrite(ctx, s.db, actor, networkID, func(tx *gorm.DB) (*models.NetworkRouteAssignment, error) {
		return assignments.NewRepository(tx).Revoke(ctx, networkID, assignmentID, actor, reason, expectedRevision)
	})
}

func (s *authorizedAssignmentStore) Restore(ctx context.Context, networkID, versionID, assignmentID, actor, reason string, expectedRevision int64) (*models.NetworkRouteAssignment, error) {
	return networkaccess.EditorWrite(ctx, s.db, actor, networkID, func(tx *gorm.DB) (*models.NetworkRouteAssignment, error) {
		return assignments.NewRepository(tx).Restore(ctx, networkID, versionID, assignmentID, actor, reason, expectedRevision)
	})
}

// Only registered administrative routes use this adapter. Direct handler unit
// tests exercise the business mappings without installing the HTTP security
// boundary; no production route calls those unprotected handlers.
func editorMutation[T any](h *Handler, ctx context.Context, actor, networkID string, run func(*gorm.DB) (*T, error)) (*T, error) {
	db := h.versionCatalog.db
	if !h.editorWrites {
		return run(db)
	}
	return networkaccess.EditorWrite(ctx, db, actor, networkID, run)
}
