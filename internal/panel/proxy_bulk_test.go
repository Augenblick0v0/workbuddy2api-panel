package panel

import (
	"encoding/json"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
	"strings"
	"testing"
	"time"
)

func newBulkPanel(t *testing.T) *Panel {
	t.Helper()
	p := proxyPanel(t, "key")
	_, err := p.cfg.Egress.Update(0, func(c *egress.Config) error {
		for i := 1; i <= 2; i++ {
			id := fmt.Sprintf("slot-%d", i)
			c.Slots[id] = egress.Slot{ID: id, Name: id, Scheme: "http", Host: "proxy.example", Port: 8000 + i, Enabled: true, Password: "hidden-pass"}
		}
		c.Bindings["u1"] = "slot-1"
		c.NextSlotSeq = 3
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func bulkPost(t *testing.T, p *Panel, body string, status int) bulkResult {
	t.Helper()
	w := proxyCall(t, p, "POST", "/panel/api/proxies/bulk", body, "")
	if w.Code != status || strings.Contains(w.Body.String(), "hidden-pass") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var r bulkResult
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	return r
}
func TestProxyBulkCommitReplayAndConflict(t *testing.T) {
	p := newBulkPanel(t)
	const raw = `{"action":"high","ids":["slot-1","slot-2"],"expected_revision":1,"operation_id":"change","preview":true}`
	pv := bulkPost(t, p, raw, 200)
	if pv.PreviewID == "" || pv.Bindings != 1 || len(pv.Affected) != 2 || p.cfg.Egress.Snapshot().Revision != 1 {
		t.Fatalf("%+v", pv)
	}
	commit := strings.Replace(raw, "true", `false,"preview_id":"`+pv.PreviewID+`"`, 1)
	bulkPost(t, p, strings.Replace(commit, "high", "disable", 1), 409)
	for i := 0; i < 2; i++ {
		if bulkPost(t, p, commit, 200).Revision != 2 {
			t.Fatal("not idempotent")
		}
	}
	c := p.cfg.Egress.Snapshot()
	if c.Bindings["u1"] != "slot-1" || c.Revision != 2 || len(c.Operations) != 1 {
		t.Fatal("unexpected write")
	}
	for _, s := range c.Slots {
		if s.SpeedTier != "high" || s.TransportGeneration != 1 || !s.Enabled || s.Password != "hidden-pass" {
			t.Fatal("changed network fields")
		}
	}
	bulkPost(t, p, raw, 409)
	bulkPost(t, p, strings.Replace(raw, "slot-2", "slot-1", 1), 400)
}
func TestProxyBulkBlockedOccupiedAndStale(t *testing.T) {
	p := newBulkPanel(t)
	const raw = `{"action":"delete","ids":["slot-2"],"expected_revision":1,"operation_id":"del","preview":true}`
	blocked := bulkPost(t, p, strings.Replace(raw, `["slot-2"]`, `["slot-1","slot-2"]`, 1), 200)
	if len(blocked.Blocked) != 1 || blocked.PreviewID != "" {
		t.Fatal("bound slot not blocked")
	}
	pv := bulkPost(t, p, raw, 200)
	commit := strings.Replace(raw, "true", `false,"preview_id":"`+pv.PreviewID+`"`, 1)
	h, err := p.cfg.Egress.ResolveSlot("slot-2")
	if err != nil {
		t.Fatal(err)
	}
	bulkPost(t, p, commit, 409)
	h.Release()
	if len(p.cfg.Egress.Snapshot().Slots) != 2 {
		t.Fatal("partial delete")
	}
	_, err = p.cfg.Egress.Update(1, func(c *egress.Config) error { c.Bindings["u2"] = "slot-2"; return nil })
	if err != nil {
		t.Fatal(err)
	}
	bulkPost(t, p, commit, 409)
	p = newBulkPanel(t)
	pv = bulkPost(t, p, raw, 200)
	e := p.bulkPreviews[pv.PreviewID]
	e.until = time.Now().Add(-time.Second)
	p.bulkPreviews[pv.PreviewID] = e
	bulkPost(t, p, strings.Replace(raw, "true", `false,"preview_id":"`+pv.PreviewID+`"`, 1), 409)
}
