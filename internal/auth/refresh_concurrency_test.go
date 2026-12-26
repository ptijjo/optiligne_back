package auth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/auth"
	"github.com/ptijjo/optiligne_back/internal/auth/dto"
)

type concurrentRefreshStore struct {
	auth.Store

	arrived chan struct{}
	release chan struct{}
}

func (s *concurrentRefreshStore) WithTransaction(
	ctx context.Context,
	fn func(tx auth.Store) error,
) error {
	select {
	case s.arrived <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}

	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}

	return s.Store.WithTransaction(ctx, fn)
}

func TestRefresh_ConcurrentRequestsOnlyOneSucceeds(
	t *testing.T,
) {
	ctx, cancel := context.WithTimeout(
		context.Background(),
		5*time.Second,
	)
	defer cancel()

	memory := newMem()
	user := seedUser(t, memory)

	store := &concurrentRefreshStore{
		Store:   memory,
		arrived: make(chan struct{}, 2),
		release: make(chan struct{}),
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
		t.Fatalf("login: %v", err)
	}

	type result struct {
		pair *dto.TokenPair
		err  error
	}

	results := make(chan result, 2)

	for i := 0; i < 2; i++ {
		go func() {
			pair, err := svc.Refresh(
				ctx,
				original.RefreshToken,
			)

			results <- result{
				pair: pair,
				err:  err,
			}
		}()
	}

	// Attendre que les deux lectures soient terminées.
	for i := 0; i < 2; i++ {
		select {
		case <-store.arrived:
		case <-ctx.Done():
			t.Fatal("timeout waiting for concurrent transactions")
		}
	}

	// Libérer simultanément les deux goroutines.
	close(store.release)

	successes := 0
	rejections := 0

	for i := 0; i < 2; i++ {
		select {
		case res := <-results:
			switch {
			case res.err == nil:
				successes++

				if res.pair == nil {
					t.Error("expected a token pair")
				}

			case errors.Is(res.err, auth.ErrInvalidToken):
				rejections++

				if res.pair != nil {
					t.Error("expected no token pair")
				}

			default:
				t.Errorf("unexpected error: %v", res.err)
			}

		case <-ctx.Done():
			t.Fatal("timeout waiting for refresh results")
		}
	}

	if successes != 1 {
		t.Errorf(
			"expected exactly one success, got %d",
			successes,
		)
	}

	if rejections != 1 {
		t.Errorf(
			"expected exactly one rejection, got %d",
			rejections,
		)
	}

	memory.mu.Lock()
	defer memory.mu.Unlock()

	if len(memory.refresh) != 2 {
		t.Errorf(
			"expected exactly two stored tokens, got %d",
			len(memory.refresh),
		)
	}

	active := 0
	revoked := 0

	for _, row := range memory.refresh {
		if row.Revoked {
			revoked++
		} else {
			active++
		}
	}

	if active != 1 {
		t.Errorf(
			"expected exactly one active token, got %d",
			active,
		)
	}

	if revoked != 1 {
		t.Errorf(
			"expected exactly one revoked token, got %d",
			revoked,
		)
	}
}
