package guidance

const (
	crossingOffsetRatio = 0.5
	crossingMarginM     = 10
)

func nextOccurrence(stops []StopProg, frac float64) *StopProg {
	for i := range stops {
		if stops[i].Frac > frac {
			return &stops[i]
		}
	}
	return nil
}

// confirmProgress is called with the session lock held. frac and offset
// describe the raw projection; only accepted fixes update PrevFrac.
func (sess *Session) confirmProgress(frac, offset, offRoute float64) {
	// 1. Ignore off-route projections and backwards motion.
	if offset > offRoute || frac <= sess.PrevFrac {
		sess.pendingFrac = nil
		return
	}

	// 2. Require two increasing projections that agree on the next
	// occurrence, within the lateral and estimated longitudinal margins.
	target := nextOccurrence(sess.Stops, sess.PrevFrac)
	if (sess.progressStarted || sess.PrevFrac > 0) && target != nil && frac >= target.Frac {
		lastCrossing := target.Frac
		for _, stop := range sess.Stops {
			if stop.Frac > lastCrossing && stop.Frac <= frac {
				lastCrossing = stop.Frac
			}
		}
		if offset > offRoute*crossingOffsetRatio || (frac-lastCrossing)*sess.ShapeLengthM < crossingMarginM {
			sess.pendingFrac = nil
			return
		}
		if sess.pendingFrac == nil || frac <= *sess.pendingFrac ||
			nextOccurrence(sess.Stops, frac) != nextOccurrence(sess.Stops, *sess.pendingFrac) {
			sess.pendingFrac = &frac
			return
		}
	}

	// 3. Commit only confirmed progress.
	sess.pendingFrac = nil
	sess.progressStarted = true
	sess.PrevFrac = frac
}
