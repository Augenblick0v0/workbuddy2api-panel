package pool

import (
	"math"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/credits"
)

const microCredit = 1_000_000

func singleBatch(at time.Time, n int64) []credits.Batch {
	return []credits.Batch{{At: at, Remaining: n}}
}

// Read-only: selection, status and snapshots can all hold a shared lock.
func (e *entry) nextBatch(now time.Time) credits.Batch {
	for _, b := range e.batches {
		if b.At.After(now) && b.Remaining > 0 {
			return b
		}
	}
	return credits.Batch{}
}

// Estimate earliest-first between authoritative balance refreshes. The
// upstream reports total spend, not the package(s) actually charged.
func (e *entry) spend(cost float64, now time.Time) {
	if e.credits <= 0 || math.IsInf(cost, 0) || math.IsNaN(cost) {
		return
	}
	whole, frac := math.Modf(cost)
	e.spentMicros += int64(math.Round(frac * microCredit))
	d := e.credits
	if whole < float64(e.credits) {
		d = min(d, int64(whole)+e.spentMicros/microCredit)
	}
	e.spentMicros %= microCredit
	e.credits -= d
	if e.credits == 0 {
		e.spentMicros = 0
	}
	e.creditsExpiring = max(0, e.creditsExpiring-d)
	for len(e.batches) > 0 {
		b := &e.batches[0]
		if b.At.After(now) {
			if b.Remaining > d {
				b.Remaining -= d
				break
			}
			d -= b.Remaining
		}
		e.batches = e.batches[1:]
	}
}
