package proxyquality

import (
	"testing"
	"time"
)

func TestQualityBusinessObserveSummary(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	at := clock.Now()
	tgt := Target{ID: "slot-1", Generation: 3}
	s.Observe(BusinessEvent{Target: tgt, At: at, Outcome: "success"})
	s.Observe(BusinessEvent{Target: tgt, At: at, Outcome: "success"})
	s.Observe(BusinessEvent{Target: tgt, At: at, Outcome: "failure"})
	s.Observe(BusinessEvent{Target: tgt, At: at, Outcome: "canceled"})
	s.Observe(BusinessEvent{Target: tgt, At: at, Outcome: "unknown"})
	// stale generation must not be counted for the current slot summary
	s.Observe(BusinessEvent{Target: Target{ID: "slot-1", Generation: 2}, At: at, Outcome: "success"})
	ov, err := s.Overview()
	if err != nil {
		t.Fatal(err)
	}
	o := ov.(*OverviewResponse)
	b := o.SlotSummaries["slot-1"].Business
	if b.Success != 2 || b.Total != 3 || b.Canceled != 1 || b.Unknown != 1 {
		t.Fatalf("business=%+v", b)
	}
	if !b.Incomplete {
		t.Fatal("fresh window must be marked incomplete")
	}
	if got := o.Business; got.Success != 2 || got.Total != 3 || got.Canceled != 1 || got.Unknown != 1 {
		t.Fatalf("global business=%+v", got)
	}
	if len(o.BusinessMinutes) == 0 {
		t.Fatal("business_minutes missing")
	}
	// After a full day of coverage with no losses, incomplete clears.
	clock.Add(24 * time.Hour)
	ov2, _ := s.Overview()
	b2 := ov2.(*OverviewResponse).SlotSummaries["slot-1"].Business
	if b2.Incomplete {
		t.Fatalf("24h covered window still incomplete: %+v", b2)
	}
	if b2.Total != 0 {
		t.Fatalf("old minute should fall outside 24h window: %+v", b2)
	}
}

func TestQualityBusinessObserveNeverBlocks(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	at := clock.Now()
	tgt := Target{ID: "slot-1", Generation: 3}
	clock.Add(25 * time.Hour)
	start := time.Now()
	for i := 0; i < 20000; i++ {
		s.Observe(BusinessEvent{Target: tgt, At: at, Outcome: "success"})
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Observe blocked for %s", elapsed)
	}
	ov, _ := s.Overview()
	if !ov.(*OverviewResponse).Business.Incomplete || !ov.(*OverviewResponse).SlotSummaries["slot-1"].Business.Incomplete {
		t.Fatal("dropped samples must surface as incomplete")
	}
}
