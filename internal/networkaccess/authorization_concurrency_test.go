package networkaccess_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/ptijjo/optiligne_back/internal/models"
	"github.com/ptijjo/optiligne_back/internal/networkaccess"
	"github.com/ptijjo/optiligne_back/pkg/id"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// The HTTP fixtures run inside one rollback-only transaction. Real lock tests
// instead need committed seed rows and independent PostgreSQL connections.
// Restrict the fixture to the dedicated test database and a private schema.
func openEditorConcurrencyFixture(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("OPTILIGNE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("OPTILIGNE_TEST_DATABASE_URL is not configured")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	var database string
	if err := db.Raw("SELECT current_database()").Scan(&database).Error; err != nil || database != "optiligne_test" {
		t.Fatalf("refusing database %q: %v", database, err)
	}
	schema := "network_auth_lock_" + id.New()
	for _, c := range schema {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789_", c) {
			t.Fatal("invalid schema identifier")
		}
	}
	if err := db.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})

	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately omit public from the search path: all writes are private.
	cfg.RuntimeParams["search_path"] = schema
	conn := stdlib.OpenDB(*cfg)
	conn.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = conn.Close() })
	scoped, err := gorm.Open(postgres.New(postgres.Config{Conn: conn}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"CREATE TABLE admin_users (id varchar(32) PRIMARY KEY)",
		"CREATE TABLE networks (id varchar(32) PRIMARY KEY)",
		"CREATE TABLE write_effects (actor varchar(32) NOT NULL)",
		"INSERT INTO networks VALUES ('network-rge'), ('network-other')",
	} {
		if err := scoped.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := models.MigratePublicationAuthorization(scoped); err != nil {
		t.Fatal(err)
	}
	if err := models.MigrateNetworkEditorAuthorization(scoped); err != nil {
		t.Fatal(err)
	}
	return scoped
}

type editorWriteResult struct {
	value *bool
	err   error
	done  chan struct{}
}

func startEditorWrite(ctx context.Context, db *gorm.DB, actor string, run func(*gorm.DB) (*bool, error)) *editorWriteResult {
	result := &editorWriteResult{done: make(chan struct{})}
	go func() {
		defer close(result.done)
		result.value, result.err = networkaccess.EditorWrite(ctx, db, actor, "network-rge", run)
	}()
	return result
}

// The SQL transaction holds the authorizing row throughout the callback.
// Test both actual sources of editing permission, and both orders of the
// race with revocation, against committed rows and independent transactions.
func TestEditorWriteRevocationConcurrencyIntegration(t *testing.T) {
	db := openEditorConcurrencyFixture(t)
	for _, role := range []struct {
		name, table string
	}{
		{"editor", "network_editor_grants"},
		{"superadmin", "publication_superadmins"},
	} {
		t.Run(role.name, func(t *testing.T) {
			seed := func(t *testing.T, actor string) {
				t.Helper()
				if err := db.Exec("INSERT INTO admin_users VALUES (?)", actor).Error; err != nil {
					t.Fatal(err)
				}
				// Publisher alone cannot authorize either callback.
				if err := db.Exec("INSERT INTO network_publication_grants VALUES (?, 'network-rge')", actor).Error; err != nil {
					t.Fatal(err)
				}
				if role.table == "network_editor_grants" {
					// Revoking this network does not remove another grant.
					if err := db.Exec("INSERT INTO network_editor_grants VALUES (?, 'network-rge'), (?, 'network-other')", actor, actor).Error; err != nil {
						t.Fatal(err)
					}
				} else if err := db.Exec("INSERT INTO publication_superadmins VALUES (?)", actor).Error; err != nil {
					t.Fatal(err)
				}
			}
			revoke := func(tx *gorm.DB, actor string) *gorm.DB {
				query := "DELETE FROM " + role.table + " WHERE admin_user_id=?"
				if role.table == "network_editor_grants" {
					query += " AND network_id='network-rge'"
				}
				return tx.Exec(query, actor)
			}
			effects := func(t *testing.T, actor string, want int64) {
				t.Helper()
				var got int64
				if err := db.Raw("SELECT count(*) FROM write_effects WHERE actor=?", actor).Scan(&got).Error; err != nil || got != want {
					t.Errorf("actor %s: effects=%d want %d; %v", actor, got, want, err)
				}
			}
			writeEffect := func(tx *gorm.DB, actor string) (*bool, error) {
				if err := tx.Exec("INSERT INTO write_effects VALUES (?)", actor).Error; err != nil {
					return nil, err
				}
				ok := true
				return &ok, nil
			}
			wait := func(t *testing.T, ctx context.Context, result *editorWriteResult) {
				t.Helper()
				select {
				case <-result.done:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			expectBlocked := func(t *testing.T, ctx context.Context, action func(*gorm.DB) error) {
				t.Helper()
				err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
					if err := tx.Exec("SET LOCAL lock_timeout='250ms'").Error; err != nil {
						return err
					}
					return action(tx)
				})
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
					t.Errorf("expected a real lock timeout (55P03), got %v", err)
				}
			}
			cleanupWrite := func(t *testing.T, cancel context.CancelFunc, result *editorWriteResult) {
				t.Helper()
				cancel()
				select {
				case <-result.done:
				case <-time.After(5 * time.Second):
					t.Error("writer did not stop after cancellation")
				}
			}

			t.Run("write-first", func(t *testing.T) {
				actor := role.name + "-write-first"
				seed(t, actor)
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				entered := make(chan struct{})
				release := make(chan struct{})
				result := startEditorWrite(ctx, db, actor, func(tx *gorm.DB) (*bool, error) {
					value, err := writeEffect(tx, actor)
					if err != nil {
						return nil, err
					}
					close(entered)
					select {
					case <-release:
						return value, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				})
				defer cleanupWrite(t, cancel, result)
				select {
				case <-entered:
				case <-result.done:
					t.Fatalf("write exited before acquiring authorization: %v", result.err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}

				// These are actual concurrent DELETE attempts. Neither the
				// authorizing grant nor the account may disappear mid-write.
				expectBlocked(t, ctx, func(tx *gorm.DB) error { return revoke(tx, actor).Error })
				expectBlocked(t, ctx, func(tx *gorm.DB) error {
					return tx.Exec("DELETE FROM admin_users WHERE id=?", actor).Error
				})
				close(release)
				wait(t, ctx, result)
				if result.err != nil || result.value == nil || !*result.value {
					t.Fatalf("first authorized write did not commit: %v", result.err)
				}
				effects(t, actor, 1)

				// Once the first writer commits, revocation succeeds and the
				// next write for the same actor/network must be denied.
				if res := revoke(db.WithContext(ctx), actor); res.Error != nil || res.RowsAffected != 1 {
					t.Fatalf("revocation after commit: rows=%d err=%v", res.RowsAffected, res.Error)
				}
				called := false
				value, err := networkaccess.EditorWrite(ctx, db, actor, "network-rge", func(tx *gorm.DB) (*bool, error) {
					called = true
					return writeEffect(tx, actor)
				})
				if !errors.Is(err, networkaccess.ErrForbidden) || value != nil || called {
					t.Errorf("revoked actor entered the callback: called=%t value=%v err=%v", called, value, err)
				}
				effects(t, actor, 1)
			})

			t.Run("revocation-first", func(t *testing.T) {
				actor := role.name + "-revoke-first"
				seed(t, actor)
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()

				blocker := db.WithContext(ctx).Begin()
				if blocker.Error != nil {
					t.Fatal(blocker.Error)
				}
				defer blocker.Rollback()
				var blockerPID int
				if err := blocker.Raw("SELECT pg_backend_pid()").Scan(&blockerPID).Error; err != nil {
					t.Fatal(err)
				}
				if res := revoke(blocker, actor); res.Error != nil || res.RowsAffected != 1 {
					t.Fatalf("prepare revocation: rows=%d err=%v", res.RowsAffected, res.Error)
				}
				called := false
				result := startEditorWrite(ctx, db, actor, func(tx *gorm.DB) (*bool, error) {
					called = true
					return writeEffect(tx, actor)
				})
				defer cleanupWrite(t, cancel, result)

				// Observe PostgreSQL's actual blocking relation. This avoids
				// relying on a sleep or on the goroutine scheduling order.
				ticker := time.NewTicker(20 * time.Millisecond)
				defer ticker.Stop()
				for {
					var waiting bool
					err := db.WithContext(ctx).Raw(`
						SELECT EXISTS (
							SELECT 1 FROM pg_stat_activity
							WHERE datname=current_database()
							  AND ? = ANY(pg_blocking_pids(pid))
						)`, blockerPID).Scan(&waiting).Error
					if err != nil {
						t.Fatal(err)
					}
					if waiting {
						break
					}
					select {
					case <-result.done:
						t.Fatalf("writer did not wait for the pending revocation: %v", result.err)
					case <-ctx.Done():
						t.Fatal(fmt.Errorf("writer never blocked on revocation: %w", ctx.Err()))
					case <-ticker.C:
					}
				}
				if err := blocker.Commit().Error; err != nil {
					t.Fatal(err)
				}
				wait(t, ctx, result)
				if !errors.Is(result.err, networkaccess.ErrForbidden) || result.value != nil || called {
					t.Errorf("write after committed revocation was not denied: called=%t value=%v err=%v", called, result.value, result.err)
				}
				effects(t, actor, 0)
			})
		})
	}
}
