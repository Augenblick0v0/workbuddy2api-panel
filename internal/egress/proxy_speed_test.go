package egress_test

import (
	"context"
	"errors"
	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestSpeedGuardAtDispatch(t *testing.T) {
	var sent atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent.Add(1) }))
	defer target.Close()
	for _, change := range []string{"downgrade", "unbind", "direct"} {
		t.Run(change, func(t *testing.T) {
			s := slotFor(t, target.URL)
			s.SpeedTier = "high"
			m := managerWithSlot(t, s, egress.Options{AllowedCIDRs: []string{"127.0.0.0/8"}})
			id := "account"
			if change == "direct" {
				id = "other"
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
					if change == "downgrade" {
						s.SpeedTier = "low"
						c.Slots[s.ID] = s
					} else {
						delete(c.Bindings, "account")
					}
					return nil
				})
				done <- err
			}()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if m.HighSpeed(id) || m.Snapshot().Slots[s.ID].TransportGeneration != h.Generation && change == "downgrade" {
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
