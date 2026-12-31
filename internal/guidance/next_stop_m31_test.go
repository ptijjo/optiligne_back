package guidance

import (
	"encoding/json"
	"testing"
	"time"
)

func TestM31NextStop(t *testing.T) {
	type fix struct{ frac, offset, lon float64 }
	tests := []struct {
		name     string
		fixes    []fix
		want     string
		frac     float64
		state    string
		sequence int
	}{
		{"début", []fix{{0.05, 2, 6.7}}, "Départ", 0.05, "on_route", 0},
		{"milieu", []fix{{0.5, 2, 6.71}}, "École", 0.5, "on_route", 0},
		{"déviation ne réattribue pas le départ", []fix{{0.5, 2, 6.71}, {0.92, 130, 6.73}}, "École", 0.5, "off_route", 0},
		{"retour après projection hors tracé en avance", []fix{{0.5, 2, 6.71}, {0.92, 130, 6.73}, {0.55, 2, 6.71}}, "École", 0.55, "on_route", 0},
		{"première occurrence homonyme", []fix{{0.2, 2, 6.71}}, "Centre", 0.2, "on_route", 20},
		{"seconde occurrence homonyme", []fix{{0.4, 2, 6.71}}, "Centre", 0.4, "on_route", 30},
		{"arrêts proches sans saut de séquence", []fix{{0.2, 2, 6.71001}}, "Centre", 0.2, "on_route", 20},
		{"bruit autour de la fraction de l’arrêt", []fix{{0.2999, 2, 6.71}, {0.3001, 3, 6.71001}}, "Centre", 0.2999, "on_route", 20},
		{"petit recul ne réattribue pas un arrêt passé", []fix{{0.31, 2, 6.71}, {0.295, 2, 6.71}}, "Centre", 0.31, "on_route", 30},
		{"déviation tardive", []fix{{0.6, 2, 6.71}, {0.05, 145, 6.7}}, "École", 0.6, "off_route", 40},
		{"réintégration avancée confirmée", []fix{{0.2, 2, 6.71}, {0.65, 140, 6.72}, {0.55, 2, 6.72}, {0.56, 2, 6.72}}, "École", 0.56, "on_route", 40},
		{"franchissement isolé", []fix{{0.2, 2, 6.71}, {0.35, 2, 6.71}}, "Centre", 0.2, "on_route", 20},
		{"franchissement avec écart latéral supérieur à 40 m", []fix{{0.2, 2, 6.71}, {0.34, 41, 6.71}, {0.35, 41, 6.71}}, "Centre", 0.2, "on_route", 20},
		{"deux projections à moins de 10 m après le seuil", []fix{{0.29, 2, 6.71}, {0.301, 2, 6.71}, {0.3015, 2, 6.71}}, "Centre", 0.29, "on_route", 20},
		{"projection répétée ne confirme pas le sens", []fix{{0.2, 2, 6.71}, {0.35, 2, 6.71}, {0.35, 2, 6.71}}, "Centre", 0.2, "on_route", 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
			svc := NewService(nil, m31Clock{now}, 80, "")
			session := &Session{
				ID: "m31", TripID: "trip-a", FeedVersionID: "feed-a", ShapeID: "shape-a",
				LastSeen: now, ServiceMidnight: now.Truncate(24 * time.Hour), ShapeLengthM: 5000,
				Stops: []StopProg{
					{Name: "Départ", Sequence: 10, Frac: 0.1, Lat: 49, Lon: 6.7},
					{Name: "Centre", Sequence: 20, Frac: 0.3, Lat: 49, Lon: 6.71},
					{Name: "Centre", Sequence: 30, Frac: 0.45, Lat: 49, Lon: 6.71001},
					{Name: "École", Sequence: 40, Frac: 0.75, Lat: 49, Lon: 6.72},
				},
			}
			svc.PutSessionForTest(session)
			for i, fix := range tt.fixes {
				got, err := svc.applySessionPosition(session.ID, session, fix.frac, fix.offset, fix.lon, 49)
				if err != nil {
					t.Fatal(err)
				}
				if i != len(tt.fixes)-1 {
					continue
				}
				if got.NextStop != tt.want || got.Frac != tt.frac || got.State != tt.state {
					t.Errorf("arrêt=%q fraction=%g état=%q ; attendu %q, %g, %q",
						got.NextStop, got.Frac, got.State, tt.want, tt.frac, tt.state)
				}
				if tt.sequence != 0 {
					// Hypothèse RED : une occurrence distincte doit être identifiable.
					// Ce nom de champ candidat ne fige pas le contrat WebSocket.
					raw, err := json.Marshal(got)
					if err != nil {
						t.Fatal(err)
					}
					var candidate struct {
						Sequence *int `json:"next_stop_sequence"`
					}
					if err := json.Unmarshal(raw, &candidate); err != nil {
						t.Fatal(err)
					}
					if candidate.Sequence == nil {
						t.Errorf("aucune occurrence identifiable ; séquence attendue %d", tt.sequence)
					} else if *candidate.Sequence != tt.sequence {
						t.Errorf("séquence=%d ; attendu %d", *candidate.Sequence, tt.sequence)
					}
				}
			}
		})
	}
}

type m31Clock struct{ now time.Time }

func (c m31Clock) Now() time.Time { return c.now }

func TestM31ExplicitTripChangeStartsWithIndependentProgress(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	svc := NewService(nil, m31Clock{now}, 80, "")
	old := &Session{ID: "old", TripID: "trip-a", LastSeen: now, Stops: []StopProg{{Name: "A", Frac: 0.9}}}
	svc.PutSessionForTest(old)
	if _, err := svc.applySessionPosition(old.ID, old, 0.8, 2, 6.7, 49); err != nil {
		t.Fatal(err)
	}
	svc.End(old.ID)
	current := &Session{ID: "new", TripID: "trip-b", LastSeen: now, Stops: []StopProg{{Name: "B", Frac: 0.1, Sequence: 0}}}
	svc.PutSessionForTest(current)
	got, err := svc.applySessionPosition(current.ID, current, 0.05, 2, 6.7, 49)
	if err != nil {
		t.Fatal(err)
	}
	if got.Frac != 0.05 || got.NextStop != "B" || got.NextStopSequence == nil || *got.NextStopSequence != 0 {
		t.Fatalf("nouvelle course : %+v", got)
	}
}
