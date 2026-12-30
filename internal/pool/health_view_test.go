package pool

import (
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"testing"
)

func TestHealthDoesNotChangeLease(t *testing.T) {
	p := New("")
	defer p.Close()
	p.Add(&auth.Auth{UID: "unit"})
	p.SetMaxInFlight(1)
	if !p.Acquire("unit") {
		t.Fatal("lease")
	}
	s, _ := p.Status("unit")
	if s.Health != "full" || s.InFlightLimit != 1 {
		t.Fatalf("capacity: %s", s.Health)
	}
	p.Release("unit")
	p.NoteNetwork("unit")
	s, _ = p.Status("unit")
	if s.Health != "network" || s.Disabled || s.InFlight != 0 || s.BreakerFails != 0 {
		t.Fatalf("network=%s", s.Health)
	}
	p.NoteSuccess("unit")
	s, _ = p.Status("unit")
	if s.Health != "ready" {
		t.Fatal(s.Health)
	}
}

func TestBalanceCannotUndoConcurrentSpend(t *testing.T) {
	p := New("")
	a := &auth.Auth{UID: "fixture"}
	p.Add(a)
	p.SetCredits(a.UID, 100, 100)
	epoch, rev := a.Revision()
	p.NoteModelCost(a.UID, "sample", 2, 10)
	if p.ApplyFreshBalance(a, epoch, rev, 100, 100, 0, nil, false) {
		t.Fatal("spent credits restored")
	}
	if s, _ := p.Status(a.UID); s.Credits != 98 {
		t.Fatal(s.Credits)
	}
}
