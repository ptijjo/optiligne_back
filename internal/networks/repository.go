package networks

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

var ErrNetworkNotFound = errors.New("network_not_found")

type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) List(
	ctx context.Context,
) ([]NetworkSummary, error) {
	out := make([]NetworkSummary, 0)

	err := r.db.WithContext(ctx).Raw(`
		SELECT
			n.id,
			n.code,
			n.name,
			n.timezone,
			n.enabled,
			COUNT(f.id) AS version_count,
			MAX(f.id) FILTER (
				WHERE f.active = true
			) AS active_version_id
		FROM networks n
		LEFT JOIN feed_versions f
			ON f.network_id = n.id
		GROUP BY n.id
		ORDER BY n.name, n.id
	`).Scan(&out).Error

	if err != nil {
		return nil, err
	}

	return out, nil
}

func (r *Repository) listForActor(
	ctx context.Context,
	actor string,
) ([]NetworkSummary, error) {
	out := make([]NetworkSummary, 0)

	err := r.db.WithContext(ctx).Raw(`
		SELECT
			n.id,
			n.code,
			n.name,
			n.timezone,
			n.enabled,
			COUNT(f.id) AS version_count,
			MAX(f.id) FILTER (
				WHERE f.active = true
			) AS active_version_id
		FROM networks n
		LEFT JOIN feed_versions f
			ON f.network_id = n.id
		WHERE EXISTS (
			SELECT 1 FROM admin_users a WHERE a.id=? AND (
				EXISTS (SELECT 1 FROM publication_superadmins s WHERE s.admin_user_id=a.id)
				OR EXISTS (SELECT 1 FROM network_editor_grants e WHERE e.admin_user_id=a.id AND e.network_id=n.id)
				OR EXISTS (SELECT 1 FROM network_publication_grants p WHERE p.admin_user_id=a.id AND p.network_id=n.id)
			)
		)
		GROUP BY n.id
		ORDER BY n.name, n.id
	`, actor).Scan(&out).Error

	if err != nil {
		return nil, err
	}

	return out, nil
}

func (r *Repository) Versions(
	ctx context.Context,
	networkID string,
) ([]VersionSummary, error) {
	var exists bool

	err := r.db.WithContext(ctx).Raw(`
		SELECT EXISTS (
			SELECT 1
			FROM networks
			WHERE id = ?
		)
	`, networkID).Scan(&exists).Error

	if err != nil {
		return nil, err
	}

	if !exists {
		return nil, ErrNetworkNotFound
	}

	out := make([]VersionSummary, 0)

	err = r.db.WithContext(ctx).Raw(`
		SELECT
			f.id,
			f.network_id,
			f.feed_version,
			f.publisher,
			f.start_date,
			f.end_date,
			f.active,
			f.kind,
			f.created_at,

			(SELECT COUNT(*) FROM routes r
			 WHERE r.feed_version_id = f.id) AS route_count,

			(SELECT COUNT(*) FROM trips t
			 WHERE t.feed_version_id = f.id) AS trip_count,

			(SELECT COUNT(*) FROM stops s
			 WHERE s.feed_version_id = f.id) AS stop_count,

			(SELECT COUNT(*) FROM stop_times st
			 WHERE st.feed_version_id = f.id) AS stop_time_count,

			(SELECT COUNT(*) FROM shapes sh
			 WHERE sh.feed_version_id = f.id) AS shape_count

		FROM feed_versions f
		WHERE f.network_id = ?
		ORDER BY f.created_at DESC, f.id DESC
	`, networkID).Scan(&out).Error

	if err != nil {
		return nil, err
	}

	return out, nil
}
