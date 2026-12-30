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
