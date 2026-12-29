package geo

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"reflect"
	"testing"
)

func TestProjectStops(t *testing.T) {
	a, b, c := ProjectionPoint{6.7, 49.1}, ProjectionPoint{6.71, 49.1}, ProjectionPoint{6.72, 49.1}
	for _, tc := range []struct {
		name         string
		shape, stops []ProjectionPoint
		want         []float64
	}{
		{"straight", []ProjectionPoint{a, b, c}, []ProjectionPoint{a, b, c}, []float64{0, .5, 1}},
		{"return", []ProjectionPoint{a, b, c, b, a}, []ProjectionPoint{a, b, c, b, a}, []float64{0, .25, .5, .75, 1}},
		{"duplicate vertex", []ProjectionPoint{a, a, b, c}, []ProjectionPoint{a, b, c}, []float64{0, .5, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ProjectStops(tc.shape, tc.stops, 50)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("length=%d", len(got))
			}
			for i, p := range got {
				if math.IsNaN(p.Fraction) || math.Abs(p.Fraction-tc.want[i]) > 1e-8 || math.IsNaN(p.DistanceM) || p.DistanceM < 0 || p.DistanceM > 0.01 {
					t.Errorf("stop %d: %+v want fraction %g", i, p, tc.want[i])
				}
			}
		})
	}
}

func TestProjectStopsImpossible(t *testing.T) {
	a, b := ProjectionPoint{6.7, 49.1}, ProjectionPoint{6.71, 49.1}
	for _, tc := range []struct {
		name         string
		shape, stops []ProjectionPoint
	}{
		{"reverse order", []ProjectionPoint{a, b}, []ProjectionPoint{b, a}},
		{"far stop", []ProjectionPoint{a, b}, []ProjectionPoint{{6.7, 49.2}}},
		{"degenerate shape", []ProjectionPoint{a, a}, []ProjectionPoint{a}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ProjectStops(tc.shape, tc.stops, 50)
			if !errors.Is(err, ErrNoProjection) || len(got) != 0 {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

func TestProjectStopsCASAS(t *testing.T) {
	raw, err := os.ReadFile("testdata/casas_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		TripID   string `json:"trip_id"`
		Geometry struct {
			Coordinates [][2]float64 `json:"coordinates"`
		} `json:"geometry"`
		Stops []struct {
			Lon, Lat   float64
			LegacyFrac float64 `json:"legacy_frac"`
		} `json:"stops"`
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 {
		t.Fatalf("expected 2 complete fixtures, got %d", len(cases))
	}
	for _, c := range cases {
		t.Run(c.TripID, func(t *testing.T) {
			shape := make([]ProjectionPoint, len(c.Geometry.Coordinates))
			for i, p := range c.Geometry.Coordinates {
				shape[i] = ProjectionPoint{p[0], p[1]}
			}
			stops := make([]ProjectionPoint, len(c.Stops))
			for i, p := range c.Stops {
				stops[i] = ProjectionPoint{p.Lon, p.Lat}
			}
			beforeShape := append([]ProjectionPoint(nil), shape...)
			beforeStops := append([]ProjectionPoint(nil), stops...)
			got, err := ProjectStops(shape, stops, 50)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(stops) {
				t.Fatalf("length=%d", len(got))
			}
			for i, p := range got {
				if math.IsNaN(p.Fraction) || p.Fraction < 0 || p.Fraction > 1 || math.IsNaN(p.DistanceM) || p.DistanceM < 0 || p.DistanceM > 50 || (i > 0 && p.Fraction < got[i-1].Fraction) {
					t.Errorf("invalid projection %d: %+v", i, p)
				}
			}
			again, err := ProjectStops(shape, stops, 50)
			if err != nil || !reflect.DeepEqual(got, again) {
				t.Fatal("non deterministic result")
			}
			if !reflect.DeepEqual(shape, beforeShape) || !reflect.DeepEqual(stops, beforeStops) {
				t.Fatal("inputs mutated")
			}
		})
	}
}

func TestProjectStopsInvalidInput(t *testing.T) {
	a, b := ProjectionPoint{6.7, 49.1}, ProjectionPoint{6.71, 49.1}
	for _, tc := range []struct {
		name         string
		shape, stops []ProjectionPoint
		limit        float64
	}{
		{"empty shape", nil, []ProjectionPoint{a}, 50},
		{"empty stops", []ProjectionPoint{a, b}, nil, 50},
		{"negative limit", []ProjectionPoint{a, b}, []ProjectionPoint{a}, -1},
		{"NaN limit", []ProjectionPoint{a, b}, []ProjectionPoint{a}, math.NaN()},
		{"infinite limit", []ProjectionPoint{a, b}, []ProjectionPoint{a}, math.Inf(1)},
		{"invalid longitude", []ProjectionPoint{a, b}, []ProjectionPoint{{181, 49}}, 50},
		{"invalid latitude", []ProjectionPoint{a, {6.7, 91}}, []ProjectionPoint{a}, 50},
		{"NaN coordinate", []ProjectionPoint{a, b}, []ProjectionPoint{{math.NaN(), 49}}, 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ProjectStops(tc.shape, tc.stops, tc.limit)
			if !errors.Is(err, ErrNoProjection) || len(got) != 0 {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

func TestProjectStopsZeroLimit(t *testing.T) {
	a, b := ProjectionPoint{6.7, 49.1}, ProjectionPoint{6.71, 49.1}
	got, err := ProjectStops([]ProjectionPoint{a, b}, []ProjectionPoint{a, a, b}, 0)
	if err != nil || len(got) != 3 {
		t.Fatalf("got %v, %v", got, err)
	}
	for i, want := range []float64{0, 0, 1} {
		if got[i].Fraction != want || got[i].DistanceM != 0 {
			t.Fatalf("stop %d: %+v", i, got[i])
		}
	}
}

func BenchmarkProjectStopsCASAS(b *testing.B) {
	raw, err := os.ReadFile("testdata/casas_cases.json")
	if err != nil {
		b.Fatal(err)
	}
	var cases []struct {
		TripID   string `json:"trip_id"`
		Geometry struct {
			Coordinates [][2]float64 `json:"coordinates"`
		} `json:"geometry"`
		Stops []ProjectionPoint `json:"stops"`
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		b.Fatal(err)
	}
	for _, c := range cases {
		b.Run(c.TripID, func(b *testing.B) {
			shape := make([]ProjectionPoint, len(c.Geometry.Coordinates))
			for i, p := range c.Geometry.Coordinates {
				shape[i] = ProjectionPoint{p[0], p[1]}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := ProjectStops(shape, c.Stops, 50); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
