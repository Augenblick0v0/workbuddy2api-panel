package egress_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
)

func TestSpeedQualification(t *testing.T) {
	c := egress.Config{
		Bindings: map[string]string{"explicit": "", "a": "fast", "b": "slow", "c": "legacy", "d": "missing"},
		Slots: map[string]egress.Slot{
			"fast": {SpeedTier: egress.SpeedHigh}, "slow": {SpeedTier: egress.SpeedLow}, "legacy": {},
		},
	}
	for uid, want := range map[string]bool{"": false, "explicit": true, "unbound": true, "a": true, "b": false, "c": false, "d": false} {
		if c.HighSpeed(uid) != want {
			t.Errorf("HighSpeed(%q) want %t", uid, want)
		}
	}
	var m *egress.Manager
	if m.HighSpeed("unbound") {
		t.Fatal("missing manager must not imply direct")
	}
}

func TestSpeedGuardAtDispatch(t *testing.T) {
	var sent atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent.Add(1) }))
	defer target.Close()
	for _, change := range []string{"downgrade", "unbind", "direct-to-low", "direct-to-high", "anonymous"} {
		t.Run(change, func(t *testing.T) {
			s := slotFor(t, target.URL)
			s.SpeedTier = "high"
			m := managerWithSlot(t, s, egress.Options{AllowedCIDRs: []string{"127.0.0.0/8"}})
			id := "account"
			if change == "direct-to-low" || change == "direct-to-high" {
				id = "other"
			} else if change == "anonymous" {
				id = ""
			}
			h, err := m.ResolveAccount(id)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Release()
			// An update completes after resolution but before transport admission.
			done := make(chan error, 1)
			go func() {
				_, err := m.Update(1, func(c *egress.Config) error {
					switch change {
					case "downgrade", "direct-to-low":
						s.SpeedTier = "low"
						c.Slots[s.ID] = s
						c.Bindings[id] = s.ID
					case "direct-to-high":
						c.Bindings[id] = s.ID
					case "unbind":
						delete(c.Bindings, "account")
					}
					return nil
				})
				done <- err
			}()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			wantHigh := change == "unbind" || change == "direct-to-high"
			if m.HighSpeed(id) != wantHigh || m.Snapshot().Slots[s.ID].TransportGeneration != h.Generation && change == "downgrade" {
				t.Fatal("metadata")
			}
			ctx := egress.WithRoute(egress.RequireHighSpeed(context.Background()), h)
			req, _ := http.NewRequestWithContext(ctx, "POST", target.URL, nil)
			_, err = m.RoundTrip(req)
			var ee *egress.EgressError
			if !errors.As(err, &ee) || ee.Code != "proxy_speed_mismatch" || ee.Sent || sent.Load() != 0 {
				t.Fatal(err, sent.Load())
			}
		})
	}
}
