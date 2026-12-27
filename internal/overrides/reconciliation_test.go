package overrides

import (
	"errors"
	"math"
	"testing"
)

func TestReconcileStopPosition(t *testing.T) {
	base := Position{
		Lat: 49,
		Lon: 6,
	}

	desired := Position{
		Lat: 49.1,
		Lon: 6.1,
	}

	changed := Position{
		Lat: 49.2,
		Lon: 6.2,
	}

	cases := []struct {
		name      string
		base      Position
		desired   Position
		incoming  *Position
		status    ReconciliationStatus
		effective *Position
	}{
		{
			name:      "preserve_manual_correction",
			base:      base,
			desired:   desired,
			incoming:  &base,
			status:    ReconciliationPreserved,
			effective: &desired,
		},
		{
			name:      "official_correction_integrated",
			base:      base,
			desired:   desired,
			incoming:  &desired,
			status:    ReconciliationIntegrated,
			effective: &desired,
		},
		{
			name:     "concurrent_position_conflict",
			base:     base,
			desired:  desired,
			incoming: &changed,
			status:   ReconciliationConflict,
		},
		{
			name:     "stop_removed_from_feed",
			base:     base,
			desired:  desired,
			incoming: nil,
			status:   ReconciliationOrphaned,
		},
		{
			name:      "no_manual_correction",
			base:      base,
			desired:   base,
			incoming:  &changed,
			status:    ReconciliationNoCorrection,
			effective: &changed,
		},
		{
			name:      "all_positions_identical",
			base:      base,
			desired:   base,
			incoming:  &base,
			status:    ReconciliationNoCorrection,
			effective: &base,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ReconcileStopPosition(
				tc.base,
				tc.desired,
				tc.incoming,
			)

			if err != nil {
				t.Fatal(err)
			}

			if result.Status != tc.status {
				t.Fatalf(
					"expected %s, got %s",
					tc.status,
					result.Status,
				)
			}

			if tc.effective == nil {
				if result.Effective != nil {
					t.Fatal("must not resolve position automatically")
				}

				return
			}

			if result.Effective == nil {
				t.Fatal("expected effective position")
			}

			if *result.Effective != *tc.effective {
				t.Fatalf(
					"expected %+v, got %+v",
					*tc.effective,
					*result.Effective,
				)
			}
		})
	}
}

func TestReconcileStopPosition_InvalidCoordinates(t *testing.T) {
	valid := Position{
		Lat: 49,
		Lon: 6,
	}

	invalid := Position{
		Lat: 91,
		Lon: 6,
	}

	notANumber := Position{
		Lat: math.NaN(),
		Lon: 6,
	}

	infinite := Position{
		Lat: 49,
		Lon: math.Inf(1),
	}

	cases := []struct {
		name     string
		base     Position
		desired  Position
		incoming *Position
	}{
		{
			name:     "invalid_base",
			base:     invalid,
			desired:  valid,
			incoming: &valid,
		},
		{
			name:     "invalid_desired",
			base:     valid,
			desired:  invalid,
			incoming: &valid,
		},
		{
			name:     "invalid_incoming",
			base:     valid,
			desired:  valid,
			incoming: &invalid,
		},
		{
			name:     "nan_coordinate",
			base:     valid,
			desired:  notANumber,
			incoming: &valid,
		},
		{
			name:     "infinite_coordinate",
			base:     valid,
			desired:  valid,
			incoming: &infinite,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReconcileStopPosition(
				tc.base,
				tc.desired,
				tc.incoming,
			)

			if !errors.Is(err, ErrInvalidReconciliation) {
				t.Fatalf(
					"expected ErrInvalidReconciliation, got %v",
					err,
				)
			}
		})
	}
}
