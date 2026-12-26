package auth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
)

var _ auth.Store = (*memStore)(nil)

func (m *memStore) cloneLocked() *memStore {
	clone := newMem()

	for id, user := range m.users {
		copiedUser := *user
		clone.users[id] = &copiedUser
	}

	for email, id := range m.byEmail {
		clone.byEmail[email] = id
	}

	for hash, token := range m.refresh {
		copiedToken := *token
		clone.refresh[hash] = &copiedToken
	}

	return clone
}

func (m *memStore) WithTransaction(
	ctx context.Context,
	fn func(tx auth.Store) error,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}

	tx := m.cloneLocked()

	if err := fn(tx); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	m.users = tx.users
	m.byEmail = tx.byEmail
	m.refresh = tx.refresh

	return nil
}

func (m *memStore) ConsumeRefresh(
	ctx context.Context,
	hash string,
	userID string,
	now time.Time,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}

	row, exists := m.refresh[hash]

	if !exists {
		return auth.ErrInvalidToken
	}

	if row.UserID != userID {
		return auth.ErrInvalidToken
	}

	if row.Revoked {
		return auth.ErrInvalidToken
	}

	if !now.Before(row.ExpiresAt) {
		return auth.ErrInvalidToken
	}

	row.Revoked = true

	return nil
}

func TestMemStore_WithTransaction_Commit(t *testing.T) {
	ctx := context.Background()
	store := newMem()

	now := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	original := &models.RefreshToken{
		ID:        "token-original",
		UserID:    "user-123",
		TokenHash: "hash-original",
		ExpiresAt: now.Add(time.Hour),
	}

	if err := store.SaveRefresh(ctx, original); err != nil {
		t.Fatal(err)
	}

	replacement := &models.RefreshToken{
		ID:        "token-replacement",
		UserID:    original.UserID,
		TokenHash: "hash-replacement",
		ExpiresAt: now.Add(7 * 24 * time.Hour),
	}

	err := store.WithTransaction(ctx, func(tx auth.Store) error {
		if err := tx.ConsumeRefresh(
			ctx,
			original.TokenHash,
			original.UserID,
			now,
		); err != nil {
			return err
		}

		return tx.SaveRefresh(ctx, replacement)
	})

	if err != nil {
		t.Fatalf("unexpected transaction error: %v", err)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.refresh) != 2 {
		t.Errorf(
			"expected 2 stored tokens, got %d",
			len(store.refresh),
		)
	}

	oldRow, exists := store.refresh[original.TokenHash]

	if !exists {
		t.Fatal("original token is missing")
	}

	if !oldRow.Revoked {
		t.Error("original token should be revoked")
	}

	newRow, exists := store.refresh[replacement.TokenHash]

	if !exists {
		t.Fatal("replacement token is missing")
	}

	if newRow.Revoked {
		t.Error("replacement token should be active")
	}

	if newRow.UserID != original.UserID {
		t.Error("replacement token has an incorrect owner")
	}

	if !newRow.ExpiresAt.Equal(replacement.ExpiresAt) {
		t.Error("replacement token has an incorrect expiration")
	}
}

func TestMemStore_WithTransaction_Rollback(t *testing.T) {
	ctx := context.Background()
	store := newMem()

	now := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	original := &models.RefreshToken{
		ID:        "token-original",
		UserID:    "user-123",
		TokenHash: "hash-original",
		ExpiresAt: now.Add(time.Hour),
	}

	if err := store.SaveRefresh(ctx, original); err != nil {
		t.Fatal(err)
	}

	replacement := &models.RefreshToken{
		ID:        "token-replacement",
		UserID:    original.UserID,
		TokenHash: "hash-replacement",
		ExpiresAt: now.Add(7 * 24 * time.Hour),
	}

	expectedErr := errors.New("simulated transaction failure")

	err := store.WithTransaction(ctx, func(tx auth.Store) error {
		if err := tx.ConsumeRefresh(
			ctx,
			original.TokenHash,
			original.UserID,
			now,
		); err != nil {
			return err
		}

		if err := tx.SaveRefresh(ctx, replacement); err != nil {
			return err
		}

		return expectedErr
	})

	if !errors.Is(err, expectedErr) {
		t.Fatalf("expected transaction failure, got %v", err)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.refresh) != 1 {
		t.Errorf(
			"expected 1 stored token, got %d",
			len(store.refresh),
		)
	}

	oldRow, exists := store.refresh[original.TokenHash]

	if !exists {
		t.Fatal("original token is missing")
	}

	if oldRow.Revoked {
		t.Error("original token should remain active")
	}

	if _, exists := store.refresh[replacement.TokenHash]; exists {
		t.Error("replacement token should not exist")
	}

	if !oldRow.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Error("original expiration should remain unchanged")
	}
}

func TestMemStore_ConsumeRefresh(t *testing.T) {
	now := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	tests := []struct {
		name      string
		hash      string
		userID    string
		expiresAt time.Time
		revoked   bool
		wantErr   bool
	}{
		{
			name:      "valid token",
			hash:      "hash-original",
			userID:    "user-123",
			expiresAt: now.Add(time.Hour),
		},
		{
			name:      "already revoked",
			hash:      "hash-original",
			userID:    "user-123",
			expiresAt: now.Add(time.Hour),
			revoked:   true,
			wantErr:   true,
		},
		{
			name:      "wrong owner",
			hash:      "hash-original",
			userID:    "user-456",
			expiresAt: now.Add(time.Hour),
			wantErr:   true,
		},
		{
			name:      "unknown token",
			hash:      "hash-unknown",
			userID:    "user-123",
			expiresAt: now.Add(time.Hour),
			wantErr:   true,
		},
		{
			name:      "expired token",
			hash:      "hash-original",
			userID:    "user-123",
			expiresAt: now.Add(-time.Second),
			wantErr:   true,
		},
		{
			name:      "exact expiration",
			hash:      "hash-original",
			userID:    "user-123",
			expiresAt: now,
			wantErr:   true,
		},
		{
			name:      "one second before expiration",
			hash:      "hash-original",
			userID:    "user-123",
			expiresAt: now.Add(time.Second),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store := newMem()

			original := models.RefreshToken{
				ID:        "token-original",
				UserID:    "user-123",
				TokenHash: "hash-original",
				ExpiresAt: tt.expiresAt,
				Revoked:   tt.revoked,
			}

			// Copie indépendante pour conserver
			// l'état initial comme référence.
			stored := original

			if err := store.SaveRefresh(ctx, &stored); err != nil {
				t.Fatal(err)
			}

			err := store.ConsumeRefresh(
				ctx,
				tt.hash,
				tt.userID,
				now,
			)

			expected := original

			if tt.wantErr {
				if !errors.Is(err, auth.ErrInvalidToken) {
					t.Fatalf(
						"expected ErrInvalidToken, got %v",
						err,
					)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				expected.Revoked = true
			}

			store.mu.Lock()
			defer store.mu.Unlock()

			if len(store.refresh) != 1 {
				t.Errorf(
					"expected one stored token, got %d",
					len(store.refresh),
				)
			}

			row, exists := store.refresh[original.TokenHash]

			if !exists {
				t.Fatal("original token is missing")
			}

			if *row != expected {
				t.Errorf(
					"unexpected stored state:\nwant: %+v\ngot: %+v",
					expected,
					*row,
				)
			}
		})
	}
}

func TestMemStore_ConsumeRefresh_RejectsReplay(t *testing.T) {
	ctx := context.Background()
	store := newMem()

	now := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	row := &models.RefreshToken{
		ID:        "token-original",
		UserID:    "user-123",
		TokenHash: "hash-original",
		ExpiresAt: now.Add(time.Hour),
	}

	if err := store.SaveRefresh(ctx, row); err != nil {
		t.Fatal(err)
	}

	if err := store.ConsumeRefresh(
		ctx,
		row.TokenHash,
		row.UserID,
		now,
	); err != nil {
		t.Fatalf("first consumption failed: %v", err)
	}

	err := store.ConsumeRefresh(
		ctx,
		row.TokenHash,
		row.UserID,
		now,
	)

	if !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf(
			"expected replay rejection, got %v",
			err,
		)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.refresh) != 1 {
		t.Fatal("unexpected number of stored tokens")
	}

	if !store.refresh[row.TokenHash].Revoked {
		t.Error("token should remain revoked")
	}
}

func TestMemStore_WithTransaction_CanceledBefore(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	store := newMem()
	called := false

	err := store.WithTransaction(ctx, func(tx auth.Store) error {
		called = true
		return nil
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	if called {
		t.Error("transaction callback should not be executed")
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.refresh) != 0 {
		t.Error("storage should remain unchanged")
	}
}

func TestMemStore_WithTransaction_CanceledDuring(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := newMem()

	now := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	original := models.RefreshToken{
		ID:        "token-original",
		UserID:    "user-123",
		TokenHash: "hash-original",
		ExpiresAt: now.Add(time.Hour),
	}

	stored := original

	if err := store.SaveRefresh(ctx, &stored); err != nil {
		t.Fatal(err)
	}

	replacement := &models.RefreshToken{
		ID:        "token-replacement",
		UserID:    original.UserID,
		TokenHash: "hash-replacement",
		ExpiresAt: now.Add(7 * 24 * time.Hour),
	}

	err := store.WithTransaction(ctx, func(tx auth.Store) error {
		if err := tx.ConsumeRefresh(
			ctx,
			original.TokenHash,
			original.UserID,
			now,
		); err != nil {
			return err
		}

		if err := tx.SaveRefresh(ctx, replacement); err != nil {
			return err
		}

		cancel()

		return nil
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.refresh) != 1 {
		t.Errorf(
			"expected one stored token, got %d",
			len(store.refresh),
		)
	}

	row, exists := store.refresh[original.TokenHash]

	if !exists {
		t.Fatal("original token is missing")
	}

	if *row != original {
		t.Errorf(
			"original token was modified:\nwant: %+v\ngot: %+v",
			original,
			*row,
		)
	}

	if _, exists := store.refresh[replacement.TokenHash]; exists {
		t.Error("replacement token should not exist")
	}
}

func TestMemStore_ConsumeRefresh_CanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := newMem()

	now := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	original := models.RefreshToken{
		ID:        "token-original",
		UserID:    "user-123",
		TokenHash: "hash-original",
		ExpiresAt: now.Add(time.Hour),
	}

	stored := original

	if err := store.SaveRefresh(ctx, &stored); err != nil {
		t.Fatal(err)
	}

	cancel()

	err := store.ConsumeRefresh(
		ctx,
		original.TokenHash,
		original.UserID,
		now,
	)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.refresh) != 1 {
		t.Fatal("unexpected number of stored tokens")
	}

	row, exists := store.refresh[original.TokenHash]

	if !exists {
		t.Fatal("original token is missing")
	}

	if *row != original {
		t.Error("original token should remain unchanged")
	}
}

func TestMemStore_FindByID_ReturnsUserNotFound(t *testing.T) {
	ctx := context.Background()
	store := newMem()

	user, err := store.FindByID(
		ctx,
		"unknown-user",
	)

	if !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf(
			"expected ErrUserNotFound, got %v",
			err,
		)
	}

	if user != nil {
		t.Error("expected no user")
	}
}
