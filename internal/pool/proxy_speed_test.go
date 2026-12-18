package pool

import (
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"testing"
	"time"
)

func TestSpeedFilterBeforePriorityAndFallback(t *testing.T) {
	p := New("")
	defer p.Close()
	now := time.Now()
	for i, id := range []string{"slow", "fast1", "fast2"} {
		p.Add(&auth.Auth{UID: id})
		p.SetCreditsDetailed(id, 1000, 1000, 500, now.Add(time.Duration(i+1)*time.Hour), 500)
	}
	p.SetPriority("slow", 100)
	allow := RouteFilter(func(uid string) bool { return uid != "slow" })
	for _, mode := range []string{"off", "weighted", "strict"} {
		p.SetExpiryStrategy(mode, true)
		if got := p.PickEligible(nil, "m", "cn", nil); got == nil || got.UID != "slow" {
			t.Fatal(mode, "text")
		}
		if got := p.PickEligible(nil, "m", "cn", allow); got == nil || got.UID == "slow" || mode == "strict" && got.UID != "fast1" {
			t.Fatal(mode, "high")
		}
		if got := p.PickEligible(map[string]bool{"fast1": true}, "m", "cn", allow); got == nil || got.UID != "fast2" {
			t.Fatal(mode, "rotation")
		}
		list := p.PreferNew(p.WeightedEligibleUIDs("m", "cn", allow))
		if len(list) == 0 {
			t.Fatal("empty")
		}
		for _, id := range list {
			if id == "slow" || mode == "strict" && id != "fast1" {
				t.Fatal(mode, list)
			}
		}
	}
	if p.PickEligibleUID("slow", "m", allow) != nil || p.AcquireEligible("slow", "m", allow) || p.PickEligible(nil, "m", "global", allow) != nil {
		t.Fatal("filter bypass")
	}
	p.Pause("fast1")
	p.Pause("fast2")
	p.Cooldown("slow", CoolSoft, time.Minute, "test")
	if p.PickEligible(nil, "m", "cn", allow) != nil {
		t.Fatal("fallback bypass")
	}
}
