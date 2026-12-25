package proxyquality

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// These helpers are shared only by the T03 (scheduler/store) tests.

type t03Inventory struct {
	mu    sync.Mutex
	slots map[string]uint64
	check func(Target) string
}

func (i *t03Inventory) Slots() map[string]uint64 {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make(map[string]uint64, len(i.slots))
	for k, v := range i.slots {
		out[k] = v
	}
	return out
}

func (i *t03Inventory) Check(t Target) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.check != nil {
		return i.check(t)
	}
	g, ok := i.slots[t.ID]
	if !ok {
		return "missing"
	}
	if g != t.Generation {
		return "generation"
	}
	return ""
}

func (i *t03Inventory) setGen(id string, gen uint64) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.slots[id] = gen
}

type t03Measurer struct {
	mu    sync.Mutex
	calls []Measurement
	fn    func(context.Context, Measurement) Report
}

func (m *t03Measurer) Measure(ctx context.Context, mm Measurement) Report {
	m.mu.Lock()
	m.calls = append(m.calls, mm)
	fn := m.fn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, mm)
	}
	return t03OKReport(mm)
}

func (m *t03Measurer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func (m *t03Measurer) setFn(fn func(context.Context, Measurement) Report) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fn = fn
}

func t03OKReport(mm Measurement) Report {
	planned := 5
	if mm.Mode == Quick {
		planned = 1
	}
	return Report{
		ReportID:   randomToken("r-"),
		SlotID:     mm.Target.ID,
		Generation: mm.Target.Generation,
		NodeID:     mm.NodeID,
		Mode:       mm.Mode,
		State:      "completed",
		Verdict:    "all_passed",
		Planned:    planned,
		Attempted:  planned,
		Success:    planned,
	}
}

func t03Nodes() []Node {
	return []Node{{ID: "hk", Region: "香港"}, {ID: "jp", Region: "日本"}, {ID: "sg", Region: "新加坡"}}
}

func t03Open(t *testing.T, inv *t03Inventory, m Measurer, now func() time.Time) *Service {
	t.Helper()
	opts := Options{
		Path:           t.TempDir() + "/proxy_quality.db",
		Nodes:          t03Nodes(),
		ProfileVersion: "pv1",
		DailyMiB:       500,
		DailyEchoes:    5000,
		Download:       true,
		Inventory:      inv,
		Measurer:       m,
		Now:            now,
	}
	s, err := Open(opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func t03WaitJob(t *testing.T, s *Service, jobID string, want func(*JobView) bool) *JobView {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last *JobView
	for time.Now().Before(deadline) {
		v, err := s.Job(jobID, 0)
		if err != nil {
			t.Fatalf("Job: %v", err)
		}
		last = v.(*JobView)
		if want(last) {
			return last
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s did not reach condition; last=%+v", jobID, last)
	return nil
}

func t03DefaultInv() *t03Inventory {
	return &t03Inventory{slots: map[string]uint64{"slot-1": 3}}
}

func t03CreateQuick(t *testing.T, s *Service, op string, targets ...Target) *CreateResponse {
	t.Helper()
	if len(targets) == 0 {
		targets = []Target{{ID: "slot-1", Generation: 3}}
	}
	v, err := s.Create(CreateRequest{OperationID: op, Mode: Quick, ProfileVersion: "pv1", Targets: targets})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return v.(*CreateResponse)
}

func t03JSONMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("json decode: %v", err)
	}
	return out
}

type t03Clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *t03Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *t03Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func (c *t03Clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newT03Clock() *t03Clock {
	return &t03Clock{t: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
}

func TestQualityServiceOpenOverview(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	v, err := s.Overview()
	if err != nil {
		t.Fatal(err)
	}
	m := t03JSONMap(t, v)
	caps := m["capabilities"].(map[string]any)
	if caps["enabled"] != true || caps["deep"] != true || caps["download"] != true {
		t.Fatalf("capabilities=%v", caps)
	}
	if m["profile_version"] != "pv1" {
		t.Fatalf("profile_version=%v", m["profile_version"])
	}
	if m["metadata_revision"] != float64(0) {
		t.Fatalf("metadata_revision=%v", m["metadata_revision"])
	}
	if m["settings_revision"] != float64(1) {
		t.Fatalf("settings_revision=%v", m["settings_revision"])
	}
	ss := m["slot_summaries"].(map[string]any)["slot-1"].(map[string]any)
	if ss["generation"] != float64(3) {
		t.Fatalf("generation=%v", ss["generation"])
	}
	if ss["latest"] != nil || ss["quick"] != nil || ss["last_attempt"] != nil {
		t.Fatalf("fresh summary should have nil reports: %v", ss)
	}
	if _, ok := ss["metadata"].(map[string]any); !ok {
		t.Fatalf("metadata missing: %v", ss)
	}
	biz := ss["business"].(map[string]any)
	for _, k := range []string{"success", "total", "incomplete", "canceled", "unknown"} {
		if _, ok := biz[k]; !ok {
			t.Fatalf("business missing %s: %v", k, biz)
		}
	}
	if len(m["active_jobs"].([]any)) != 0 || len(m["alerts"].([]any)) != 0 || len(m["groups"].([]any)) != 0 {
		t.Fatalf("expected empty active_jobs/alerts/groups")
	}
	budget := m["budget"].(map[string]any)
	if budget["remaining_echoes"] != float64(5000) || budget["remaining_bytes"] != float64(500*1024*1024) {
		t.Fatalf("budget=%v", budget)
	}
}

func TestQualityServicePersistenceReopen(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/proxy_quality.db"
	clock := newT03Clock()
	m := &t03Measurer{}
	opts := Options{Path: path, Nodes: t03Nodes(), ProfileVersion: "pv1", DailyMiB: 500, DailyEchoes: 5000,
		Download: true, Inventory: t03DefaultInv(), Measurer: m, Now: clock.Now}
	s, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	cr := t03CreateQuick(t, s, "persist-op")
	jv := t03WaitJob(t, s, cr.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	if jv.Completed != 1 {
		t.Fatalf("completed=%d", jv.Completed)
	}
	runSeq := jv.RunSeq
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	j2, err := s2.Job(cr.JobID, 0)
	if err != nil {
		t.Fatalf("job after reopen: %v", err)
	}
	if got := j2.(*JobView); got.State != JobCompleted || got.RunSeq != runSeq {
		t.Fatalf("reopened job=%+v", got)
	}
	cr2 := t03CreateQuick(t, s2, "persist-op2")
	if cr2.RunSeq <= runSeq {
		t.Fatalf("run_seq not monotonic after reopen: %d <= %d", cr2.RunSeq, runSeq)
	}
	t03WaitJob(t, s2, cr2.JobID, func(v *JobView) bool { return v.State == JobCompleted })
}
