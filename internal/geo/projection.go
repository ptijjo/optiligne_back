package geo

import (
	"errors"
	"math"
)

// ProjectionPoint represents a WGS84 position in longitude/latitude order.
type ProjectionPoint struct{ Lon, Lat float64 }

// StopProjection represents the selected position on the ordered shape.
type StopProjection struct{ Fraction, DistanceM float64 }

var ErrNoProjection = errors.New("no admissible sequential projection")

type projectionCandidate struct {
	StopProjection
	cost     float64
	previous int
}

// ProjectStops finds a minimum squared-distance path through segment projections.
// Fractions use planar WGS84 length, as ST_LineLocatePoint does for geometry.
// The distance limit is inclusive and measured to the selected point in metres.
func ProjectStops(shape, stops []ProjectionPoint, maxDistanceM float64) ([]StopProjection, error) {
	if len(shape) < 2 || len(stops) == 0 || !finiteProjection(maxDistanceM) || maxDistanceM < 0 {
		return nil, ErrNoProjection
	}
	for _, points := range [][]ProjectionPoint{shape, stops} {
		for _, p := range points {
			if !finiteProjection(p.Lon) || !finiteProjection(p.Lat) || math.Abs(p.Lon) > 180 || math.Abs(p.Lat) > 90 {
				return nil, ErrNoProjection
			}
		}
	}
	lengths := make([]float64, len(shape))
	for i := 1; i < len(shape); i++ {
		lengths[i] = lengths[i-1] + math.Hypot(shape[i].Lon-shape[i-1].Lon, shape[i].Lat-shape[i-1].Lat)
	}
	total := lengths[len(lengths)-1]
	if total == 0 {
		return nil, ErrNoProjection
	}
	layers := make([][]projectionCandidate, len(stops))
	for i, stop := range stops {
		candidates := make([]projectionCandidate, 0)
		for j := 1; j < len(shape); j++ {
			a, b := shape[j-1], shape[j]
			dx, dy := b.Lon-a.Lon, b.Lat-a.Lat
			if dx == 0 && dy == 0 {
				continue
			}
			// Planar projection preserves the geometry convention used by PostGIS.
			t := math.Max(0, math.Min(1, ((stop.Lon-a.Lon)*dx+(stop.Lat-a.Lat)*dy)/(dx*dx+dy*dy)))
			p := ProjectionPoint{a.Lon + t*dx, a.Lat + t*dy}
			if t == 0 {
				p = a
			}
			if t == 1 {
				p = b
			}
			d := DistanceMeters(stop.Lon, stop.Lat, p.Lon, p.Lat)
			if !finiteProjection(d) || d > maxDistanceM {
				continue
			}
			f := (lengths[j-1] + t*(lengths[j]-lengths[j-1])) / total
			if t == 1 {
				f = lengths[j] / total
			}
			candidates = append(candidates, projectionCandidate{StopProjection: StopProjection{f, d}, cost: math.Inf(1), previous: -1})
		}
		if len(candidates) == 0 {
			return nil, ErrNoProjection
		}
		// Candidates are already sorted by fraction. A running prefix minimum
		// avoids a quadratic comparison of consecutive candidate layers.
		best, k := -1, 0
		for j := range candidates {
			c := &candidates[j]
			if i == 0 {
				c.cost = c.DistanceM * c.DistanceM
				continue
			}
			prev := layers[i-1]
			for k < len(prev) && prev[k].Fraction <= c.Fraction {
				if !math.IsInf(prev[k].cost, 1) && (best < 0 || prev[k].cost < prev[best].cost) {
					best = k
				}
				k++
			}
			if best >= 0 {
				c.previous = best
				c.cost = prev[best].cost + c.DistanceM*c.DistanceM
			}
		}
		layers[i] = candidates
	}
	last := layers[len(layers)-1]
	best := -1
	for j, c := range last {
		if finiteProjection(c.cost) && (best < 0 || c.cost < last[best].cost) {
			best = j
		}
	}
	if best < 0 {
		return nil, ErrNoProjection
	}
	result := make([]StopProjection, len(stops))
	for i := len(stops) - 1; i >= 0; i-- {
		c := layers[i][best]
		result[i] = c.StopProjection
		best = c.previous
	}
	return result, nil
}

func finiteProjection(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
