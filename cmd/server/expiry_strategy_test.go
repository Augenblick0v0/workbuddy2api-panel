package main

import (
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"testing"
	"time"
)

func TestStrictExpirySessionWiring(t *testing.T) {
	for _, mode := range []string{"", "weighted", "off", "strict", "bad"} {
		c := Default()
		c.Pool.ExpiryStrategy = mode
		if err := c.normalize(); (err != nil) != (mode == "bad") {
			t.Fatal(mode, err)
		}
	}
	p := pool.New("")
	p.SetExpiryStrategy("strict", true)
	p.Add(&auth.Auth{UID: "soon"})
	p.Add(&auth.Auth{UID: "late"})
	p.SetCreditsDetailed("soon", 200, 200, 0, time.Now().Add(10*24*time.Hour), 10)
	p.SetCreditsDetailed("late", 200, 200, 0, time.Now().Add(20*24*time.Hour), 10)
	r := session.New(session.Config{TTL: time.Hour, AvailableForModel: realmAwareAvailableForModel(p), PreferNew: p.PreferNew})
	r.Bind("old", "late")
	r.Bind("busy", "soon")
	if id, ok := r.ResolveForModel("old", "cn:m"); !ok || id != "late" {
		t.Fatal(id, ok)
	}
	if id, ok := r.ResolveForModel("new", "cn:m"); !ok || id != "soon" {
		t.Fatal(id, ok)
	}
}
