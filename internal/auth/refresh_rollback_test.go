package auth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/models"
)

type failingRefreshStore struct {
	auth.Store
	saveErr error
	findErr error
}

type failingRefreshTx struct {
	auth.Store
	saveErr error
	findErr error
}

func (s *failingRefreshStore) WithTransaction(
	ctx context.Context,
	fn func(tx auth.Store) error,
) error {
	return s.Store.WithTransaction(
		ctx,
		func(tx auth.Store) error {
			return fn(&failingRefreshTx{
				Store:   tx,
				saveErr: s.saveErr,
				findErr: s.findErr,
			})
		},
	)
}

func (s *failingRefreshTx) SaveRefresh(
	ctx context.Context,
	row *models.RefreshToken,
) error {
	if s.saveErr != nil {
		return s.saveErr
	}

	return s.Store.SaveRefresh(ctx, row)
}

func (s *failingRefreshTx) FindByID(
	ctx context.Context,
	userID string,
) (*models.AdminUser, error) {
	if s.findErr != nil {
		return nil, s.findErr
	}

	return s.Store.FindByID(ctx, userID)
}

func TestRefresh_RollbackOnSaveFailure(t *testing.T) {
	ctx := context.Background()

	memory := newMem()
	user := seedUser(t, memory)

	expectedErr := errors.New(
		"simulated refresh persistence failure",
	)

	store := &failingRefreshStore{
		Store:   memory,
		saveErr: expectedErr,
	}

	svc := newTestService(t, store)

	now := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	auth.SetClockForTest(svc, func() time.Time {
		return now
	})

	original, err := svc.Login(
		ctx,
		user.Email,
		"motdepasse1",
	)

	if err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Conserver l'état initial du token.
	memory.mu.Lock()

	if len(memory.refresh) != 1 {
		memory.mu.Unlock()
		t.Fatal("expected one initial refresh token")
	}

	var initialRow models.RefreshToken

	for _, row := range memory.refresh {
		initialRow = *row
	}

	memory.mu.Unlock()

	// La rotation doit échouer.
	pair, err := svc.Refresh(
		ctx,
		original.RefreshToken,
	)

	if !errors.Is(err, expectedErr) {
		t.Fatalf(
			"expected persistence failure, got %v",
			err,
		)
	}

	if pair != nil {
		t.Error("no token pair should be returned")
	}

	// Vérifier l'état après rollback.
	memory.mu.Lock()

	if len(memory.refresh) != 1 {
		t.Errorf(
			"expected one stored token, got %d",
			len(memory.refresh),
		)
	}

	row, exists := memory.refresh[initialRow.TokenHash]

	if !exists {
		memory.mu.Unlock()
		t.Fatal("original token is missing")
	}

	if *row != initialRow {
		t.Errorf(
			"original token was modified:\nwant: %+v\ngot: %+v",
			initialRow,
			*row,
		)
	}

	memory.mu.Unlock()

	// Vérifier que le token original reste utilisable
	// avec un service qui ne simule aucune erreur.
	healthySvc := newTestService(t, memory)

	auth.SetClockForTest(healthySvc, func() time.Time {
		return now
	})

	recoveredPair, err := healthySvc.Refresh(
		ctx,
		original.RefreshToken,
	)

	if err != nil {
		t.Fatalf(
			"original token should remain usable: %v",
			err,
		)
	}

	if recoveredPair == nil {
		t.Fatal("expected a recovered token pair")
	}

	if recoveredPair.RefreshToken == original.RefreshToken {
		t.Error("expected a new refresh token")
	}
}

func TestRefresh_RollbackOnUserNotFound(t *testing.T) {
	ctx := context.Background()

	memory := newMem()
	user := seedUser(t, memory)

	store := &failingRefreshStore{
		Store:   memory,
		findErr: auth.ErrUserNotFound,
	}

	svc := newTestService(t, store)

	now := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	auth.SetClockForTest(svc, func() time.Time {
		return now
	})

	original, err := svc.Login(
		ctx,
		user.Email,
		"motdepasse1",
	)

	if err != nil {
		t.Fatalf("login failed: %v", err)
	}

	memory.mu.Lock()

	if len(memory.refresh) != 1 {
		memory.mu.Unlock()
		t.Fatal("expected one initial refresh token")
	}

	var initialRow models.RefreshToken

	for _, row := range memory.refresh {
		initialRow = *row
	}

	memory.mu.Unlock()

	pair, err := svc.Refresh(
		ctx,
		original.RefreshToken,
	)

	if !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}

	if pair != nil {
		t.Error("no token pair should be returned")
	}

	memory.mu.Lock()
	defer memory.mu.Unlock()

	if len(memory.refresh) != 1 {
		t.Errorf(
			"expected one stored token, got %d",
			len(memory.refresh),
		)
	}

	row, exists := memory.refresh[initialRow.TokenHash]

	if !exists {
		t.Fatal("original token is missing")
	}

	if *row != initialRow {
		t.Errorf(
			"original token was modified:\nwant: %+v\ngot: %+v",
			initialRow,
			*row,
		)
	}
}

func TestRefresh_RollbackOnUserLookupFailure(t *testing.T) {
	ctx := context.Background()

	memory := newMem()
	user := seedUser(t, memory)

	expectedErr := errors.New(
		"simulated database connection failure",
	)

	store := &failingRefreshStore{
		Store:   memory,
		findErr: expectedErr,
	}

	svc := newTestService(t, store)

	now := time.Date(
		2020, time.January, 1,
		12, 0, 0, 0, time.UTC,
	)

	auth.SetClockForTest(svc, func() time.Time {
		return now
	})

	original, err := svc.Login(
		ctx,
		user.Email,
		"motdepasse1",
	)

	if err != nil {
		t.Fatalf("login failed: %v", err)
	}

	memory.mu.Lock()

	if len(memory.refresh) != 1 {
		memory.mu.Unlock()
		t.Fatal("expected one initial refresh token")
	}

	var initialRow models.RefreshToken

	for _, row := range memory.refresh {
		initialRow = *row
	}

	memory.mu.Unlock()

	pair, err := svc.Refresh(
		ctx,
		original.RefreshToken,
	)

	if !errors.Is(err, expectedErr) {
		t.Errorf(
			"expected database failure, got %v",
			err,
		)
	}

	if errors.Is(err, auth.ErrInvalidToken) {
		t.Error(
			"technical failure must not be treated as an invalid token",
		)
	}

	if pair != nil {
		t.Error("no token pair should be returned")
	}

	memory.mu.Lock()
	defer memory.mu.Unlock()

	if len(memory.refresh) != 1 {
		t.Errorf(
			"expected one stored token, got %d",
			len(memory.refresh),
		)
	}

	row, exists := memory.refresh[initialRow.TokenHash]

	if !exists {
		t.Fatal("original token is missing")
	}

	if *row != initialRow {
		t.Errorf(
			"original token was modified:\nwant: %+v\ngot: %+v",
			initialRow,
			*row,
		)
	}
}
