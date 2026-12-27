package guidance

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/catalog"
)

func TestConcurrentGuidanceSessionProgress(t *testing.T) {
	s := NewService(nil, nil, 80, "")
	now := time.Now()
	sess := &Session{
		ID:              "session-1",
		TripID:          "T1",
		FeedVersionID:   "feed-1",
		ShapeID:         "SH1",
		ServiceMidnight: now.Truncate(24 * time.Hour),
		ShapeLengthM:    1000,
		LastSeen:        now,
		Stops: []StopProg{
			{Name: "First", Frac: 0.1, ArrivalSec: 100, Sequence: 1, Lat: 49, Lon: 6.7},
			{Name: "Second", Frac: 0.9, ArrivalSec: 220, Sequence: 2, Lat: 49, Lon: 6.71},
		},
	}
	s.PutSessionForTest(sess)
	const workers = 24
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.applySessionPosition(sess.ID, sess, 0.2+float64(i)/100, 0, 6.705, 49)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if !s.SessionExists(sess.ID) {
		t.Fatal("session unexpectedly removed")
	}
	// Mimic a snap completed after the user ended the session. No stale
	// pointer may modify the state or reintroduce a removed session.
	s.End(sess.ID)
	if _, err := s.applySessionPosition(sess.ID, sess, 0.5, 0, 6.705, 49); !errors.Is(err, catalog.ErrTripNotFound) {
		t.Fatalf("ended session must reject pending position: %v", err)
	}
	if s.SessionExists(sess.ID) {
		t.Fatal("ended session reappeared")
	}
}
