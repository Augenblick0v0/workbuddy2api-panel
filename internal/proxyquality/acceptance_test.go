package proxyquality

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
)

// This test neither discovers endpoints nor consumes the gateway's live state.
// The operator must supply two specific slots and independent exit expectations.
func TestQualityAuthorizedPath(t *testing.T) {
	registry, slotPath := os.Getenv("WB_QUALITY_CONFIG"), os.Getenv("WB_QUALITY_TEST_SLOTS")
	if os.Getenv("WB_QUALITY_ACCEPTANCE") != "1" || registry == "" || slotPath == "" {
		t.Skip("A14 blocked: explicit opt-in, registered nodes and two authorized test slots required")
	}
	cfg, err := LoadDeployment(registry)
	if err != nil || len(cfg.Nodes) != 3 || !cfg.Download || cfg.CityDB == "" || cfg.ASNDB == "" || cfg.DailyMiB != nil && *cfg.DailyMiB < 12 || cfg.DailyEchoes > 0 && cfg.DailyEchoes < 25 {
		t.Fatal("A14 missing three approved nodes, licensed databases or budget")
	}
	var plan struct {
		NotBefore time.Time `json:"not_before"`
		NotAfter  time.Time `json:"not_after"`
		Slots     []struct {
			Slot       egress.Slot `json:"slot"`
			ExpectedIP string      `json:"expected_ip"`
		} `json:"slots"`
	}
	f, err := os.Open(slotPath)
	if err != nil {
		t.Fatal("test plan not readable")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(raw) > 65536 {
		t.Fatal("invalid test plan")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&plan) != nil || dec.Decode(new(any)) != io.EOF || len(plan.Slots) != 2 || plan.NotBefore.IsZero() || time.Now().Before(plan.NotBefore) || time.Until(plan.NotAfter) < 5*time.Minute {
		t.Fatal("invalid two-slot plan or insufficient authorized time window")
	}
	dir := t.TempDir()
	m, err := egress.Open(filepath.Join(dir, "slots.json"), egress.Options{})
	if err != nil {
		t.Fatal("cannot initialize isolated manager")
	}
	defer m.CloseIdleConnections()
	for i, v := range plan.Slots {
		ip, valid := normalizeExitIP(v.ExpectedIP)
		if !valid || !v.Slot.Enabled {
			t.Fatalf("invalid or disabled slot %d", i+1)
		}
		plan.Slots[i].ExpectedIP = ip
	}
	a, b := plan.Slots[0].Slot, plan.Slots[1].Slot
	if a.Host == b.Host && a.Port == b.Port && a.Username == b.Username {
		t.Fatal("two distinct slot definitions required")
	}
	_, err = m.Update(0, func(c *egress.Config) error {
		for i, v := range plan.Slots {
			slot := v.Slot
			slot.ID = fmt.Sprintf("slot-%d", i+1)
			slot.Name = slot.ID
			c.Slots[slot.ID] = slot
		}
		c.NextSlotSeq = 3
		return nil
	})
	if err != nil {
		t.Fatal("invalid isolated slots")
	}
	engine, err := NewEngine(m, cfg.EngineConfig)
	if err != nil {
		t.Fatal("cannot start authorized measurement engine")
	}
	defer engine.Close()
	dates := engine.DatabaseDates()
	if dates["city"] == "" || dates["asn"] == "" {
		t.Fatal("undated City/ASN database")
	}
	var mu sync.Mutex
	receipts := map[string]bool{}
	engine.receipt = func(node, stage, id string) {
		mu.Lock()
		defer mu.Unlock()
		if receipts[id] {
			t.Error("duplicate receipt")
		}
		receipts[id] = true
		t.Logf("node=%q receipt=%s stage=%s", node, id, stage)
	}
	opts := Options{Path: filepath.Join(dir, "quality.db"), ProfileVersion: cfg.ProfileVersion, DailyMiB: 12, DailyEchoes: 25, Download: true, Inventory: ManagerInventory{m}, Measurer: engine}
	for _, n := range cfg.Nodes {
		opts.Nodes = append(opts.Nodes, Node{ID: n.ID, Region: n.Region})
	}
	s, err := Open(opts)
	if err != nil {
		t.Fatal("cannot initialize isolated store")
	}
	defer s.Close()
	for i, slot := range []int{0, 1, 0} {
		mode := Standard
		wantNodes := 1
		duration := 60 * time.Second
		if i == 2 {
			mode = Deep
			wantNodes = 3
			duration = 165 * time.Second
		}
		if time.Until(plan.NotAfter) < duration {
			t.Fatal("insufficient time left; no new test started")
		}
		id := fmt.Sprintf("slot-%d", slot+1)
		v, err := s.Create(CreateRequest{OperationID: fmt.Sprintf("approved-%d", i+1), Mode: mode, Download: true, ProfileVersion: cfg.ProfileVersion, Targets: []Target{{ID: id, Generation: 1}}})
		if err != nil {
			t.Fatalf("round %d rejected", i+1)
		}
		jobID := v.(*CreateResponse).JobID
		until := time.Now().Add(duration)
		var job *JobView
		for time.Now().Before(until) {
			vv, err := s.Job(jobID, 0)
			if err != nil {
				t.Fatal("cannot query job")
			}
			job = vv.(*JobView)
			if isTerminalJobState(job.State) {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if job == nil || job.Completed != 1 || len(job.Items) != 1 {
			t.Fatalf("round %d incomplete; stopped without retry", i+1)
		}
		d, err := s.Report(job.Items[0].ReportID)
		if err != nil {
			t.Fatal("report missing")
		}
		detail := d.(*ReportDetail)
		reports := append([]Report{detail.Report}, detail.PeerReports...)
		if len(reports) != wantNodes {
			t.Fatal("missing independent node report")
		}
		for k, rep := range reports {
			wantBytes := int64(2 << 20)
			if k > 0 {
				wantBytes = 3 << 20
			}
			if rep.SlotID != id || rep.NodeID != cfg.Nodes[k].ID || rep.Success != 5 || rep.Attempted != 5 || rep.Verdict != VerdictAllPassed || len(rep.Exits) != 1 || rep.Exits[0].Count != 5 || rep.Exits[0].IP != plan.Slots[slot].ExpectedIP || rep.Exits[0].ASN == 0 || rep.Exits[0].CountryCode == "" || rep.Download.IP != plan.Slots[slot].ExpectedIP || rep.Download.Bytes != wantBytes || rep.Download.State != DownloadStateOK && rep.Download.State != DownloadStateLimited {
				t.Fatalf("invalid exit, attribution or download for round=%d node=%d", i+1, k+1)
			}
			t.Logf("round=%d node=%q echoes=5 bytes=%d state=%s", i+1, rep.NodeID, wantBytes, rep.Download.State)
		}
	}
	v, err := s.Overview()
	if err != nil {
		t.Fatal("overview failed")
	}
	budget := v.(*OverviewResponse).Budget
	mu.Lock()
	defer mu.Unlock()
	if len(receipts) != 30 || budget.UsedEchoes != 25 || budget.ActualBytes != 12<<20 || budget.UsedBytes != 12<<20 || budget.ReservedBytes != 0 || budget.ReservedEchoes != 0 || m.Snapshot().Revision != 1 {
		t.Fatal("receipt, configuration or budget mismatch; check UTC rollover")
	}
	t.Log("client only: 25 echoes, 5 downloads, 12 MiB; reconcile 30 independent node receipts before acceptance")
}
