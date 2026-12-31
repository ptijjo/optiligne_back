package guidance

import (
	"testing"
	"time"

	"github.com/ptijjo/optiligne_back/internal/geo"
)

func TestM311ConfirmedProgressETA(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	svc := NewService(nil, m31Clock{now}, 80, "")
	session := &Session{
		ID: "m311", LastSeen: now, ServiceMidnight: now.Truncate(24 * time.Hour),
		ShapeLengthM: 4000,
		Stops: []StopProg{
			{Name: "Départ", Sequence: 10, Frac: 0.125, ArrivalSec: 8 * 3600, Lon: 6.70, Lat: 49},
			{Name: "Centre", Sequence: 20, Frac: 0.5, ArrivalSec: 8*3600 + 300, Lon: 6.72, Lat: 49},
			{Name: "Terminus", Sequence: 30, Frac: 0.875, ArrivalSec: 8*3600 + 900, Lon: 6.74, Lat: 49},
		},
	}
	svc.PutSessionForTest(session)

	const lon, lat = 6.71, 49.0
	for _, step := range []struct {
		name              string
		raw, offset, frac float64
		state             string
		target            int
		meters            float64
	}{
		{"initialisation", 0.375, 2, 0.375, "on_route", 1, 500},
		{"franchissement non confirmé", 0.5625, 2, 0.375, "on_route", 1, 500},
		{"franchissement confirmé", 0.625, 2, 0.625, "on_route", 2, 1000},
		{"déviation", 0.25, 130, 0.625, "off_route", 2, geo.DistanceMeters(lon, lat, 6.74, 49)},
		{"retour sur le tracé", 0.6875, 2, 0.6875, "on_route", 2, 750},
		{"anti-recul", 0.4375, 2, 0.6875, "ambiguous", 2, 750},
		{"terminus non confirmé", 0.9375, 2, 0.6875, "on_route", 2, 750},
		{"terminus confirmé", 0.96875, 2, 0.96875, "arrived", -1, 0},
	} {
		t.Run(step.name, func(t *testing.T) {
			got, err := svc.applySessionPosition(session.ID, session, step.raw, step.offset, lon, lat)
			if err != nil {
				t.Fatal(err)
			}
			if got.Frac != step.frac || got.State != step.state {
				t.Errorf("fraction/état = %g/%s ; attendu %g/%s", got.Frac, got.State, step.frac, step.state)
			}
			if step.target < 0 {
				// À l'arrivée, le libellé historique reste affiché sans désigner un prochain arrêt.
				if got.NextStopSequence != nil || got.NextStop != "Terminus" || got.TravelS != 0 || got.DelayS != 0 {
					t.Errorf("arrivée sans prochain arrêt ni ETA attendue ; obtenu %+v", got)
				}
				return
			}
			target := session.Stops[step.target]
			if got.NextStop != target.Name || got.NextStopSequence == nil || *got.NextStopSequence != target.Sequence {
				t.Errorf("arrêt/séquence = %q/%v ; attendu %q/%d", got.NextStop, got.NextStopSequence, target.Name, target.Sequence)
			}
			wantTravel := int(step.meters / AvgBusSpeedMps)
			wantDelay := 8*3600 + wantTravel - target.ArrivalSec
			if got.TravelS != wantTravel || got.DelayS != wantDelay {
				t.Errorf("arrêt confirmé %q : travel_s/delay_s = %d/%d ; attendu %d/%d",
					target.Name, got.TravelS, got.DelayS, wantTravel, wantDelay)
			}
		})
	}
}
