// Package credits groups spendable packages by their precise expiration time.
package credits

import (
	"sort"
	"time"
)

type Batch struct {
	At        time.Time `json:"at"`
	Remaining int64     `json:"remaining"`
}

// Normalize owns its result, including when restoring an in-memory snapshot.
func Normalize(src []Batch, balance int64, now time.Time) []Batch {
	b := append([]Batch(nil), src...)
	sort.Slice(b, func(i, j int) bool { return b[i].At.Before(b[j].At) })
	out := b[:0]
	for _, v := range b {
		if balance <= 0 {
			break
		}
		if v.Remaining <= 0 || !v.At.After(now) {
			continue
		}
		v.Remaining = min(v.Remaining, balance)
		balance -= v.Remaining
		if n := len(out); n > 0 && out[n-1].At.Equal(v.At) {
			out[n-1].Remaining += v.Remaining
		} else {
			out = append(out, v)
		}
	}
	return out
}
