package admin

import (
	"context"
	"database/sql"

	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"gorm.io/gorm"
)

// activeLegacyID never chooses arbitrarily between multiple active legacy feeds.
// The transaction-bound repository already owns the row lock.
func (r *Repository) activeLegacyID(ctx context.Context) (string, error) {
	if r.legacyFeedID != "" {
		return r.legacyFeedID, nil
	}
	return findActiveLegacyID(r.db.WithContext(ctx), false)
}

func findActiveLegacyID(db *gorm.DB, lock bool) (string, error) {
	query := `SELECT f.id FROM feed_versions f
		WHERE f.network_id IS NULL AND f.active = true`
	if lock {
		// An emergency legacy snapshot is operational, but permanently
		// read-only. JSON projection also supports older test schemas.
		query += " AND (to_jsonb(f)->>'legacy_retired_at') IS NULL"
	}
	query += " ORDER BY f.id LIMIT 2"
	if lock {
		query += " FOR UPDATE"
	}
	var ids []string
	if err := db.Raw(query).Scan(&ids).Error; err != nil {
		return "", err
	}
	if len(ids) != 1 || ids[0] == "" {
		return "", ErrLegacyEditorReadOnly
	}
	return ids[0], nil
}

func (r *Repository) requireLegacyID(ctx context.Context, feedID string) error {
	activeID, err := r.activeLegacyID(ctx)
	if err != nil {
		return err
	}
	if feedID != activeID {
		return ErrLegacyEditorReadOnly
	}
	return nil
}

// WithLegacyEdit holds the same feed_versions row that cutover must update.
// All database mutations use this transaction; file I/O is still not
// transactional. Never retain the callback's Store after it returns.
func (r *Repository) WithLegacyEdit(ctx context.Context, edit func(Store) error) error {
	return r.withLegacyTransaction(ctx, func(bound *Repository) error {
		return edit(bound)
	})
}

func (r *Repository) withLegacyTransaction(ctx context.Context, edit func(*Repository) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.legacyFeedID != "" {
		return edit(r)
	}
	// The transaction must outlive cancellation of the HTTP request while
	// synchronous GTFS file I/O is still running. SQL calls retain ctx;
	// cancellation rolls back after the callback returns.
	return r.db.WithContext(context.WithoutCancel(ctx)).Transaction(func(tx *gorm.DB) error {
		// All registered HTTP routes carry the verified actor. Recheck and
		// lock its live account and global grant before the legacy feed lock.
		// Internal non-HTTP repository callers retain the existing contract.
		if actor, ok := ctx.Value(legacyActorKey{}).(string); ok {
			if err := networkaccess.LockSuperadmin(tx.WithContext(ctx), actor); err != nil {
				return err
			}
		}
		feedID, err := findActiveLegacyID(tx.WithContext(ctx), true)
		if err != nil {
			return err
		}
		if err := edit(&Repository{db: tx, legacyFeedID: feedID}); err != nil {
			return err
		}
		return ctx.Err()
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func (r *Repository) withLegacyWrite(ctx context.Context, feedID string, write func(*gorm.DB) error) error {
	return r.withLegacyTransaction(ctx, func(bound *Repository) error {
		if err := bound.requireLegacyID(ctx, feedID); err != nil {
			return err
		}
		return write(bound.db.WithContext(ctx))
	})
}

// A private copy of the service binds all steps to one repository/transaction.
// No shared service state is changed by concurrent requests.
func runLegacyEdit[T any](ctx context.Context, s *Service, edit func(*Service) (*T, error)) (*T, error) {
	var result *T
	err := s.store.WithLegacyEdit(ctx, func(store Store) error {
		editor := *s
		editor.store = store
		var err error
		result, err = edit(&editor)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
