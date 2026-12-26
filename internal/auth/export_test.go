package auth

import "time"

// SetClockForTest remplace l'horloge du service
// uniquement pendant les tests.
func SetClockForTest(s *Service, clock func() time.Time) {
	s.now = clock
}
