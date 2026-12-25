package proxyquality

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func t03AdmitReport(ctx context.Context, mm Measurement) Report {
	planned := 5
	if mm.Mode == Quick {
		planned = 1
	}
	for i := 0; i < planned; i++ {
		if mm.Admit != nil {
			rel, err := mm.Admit(ctx, 0)
			if err != nil {
				return Report{State: "skipped", Verdict: "inconclusive", Warnings: []string{"admit_denied"}}
			}
			rel()
		}
	}
	if mm.DownloadMiB > 0 && mm.Admit != nil {
		rel, err := mm.Admit(ctx, int64(mm.DownloadMiB)<<20)
		if err == nil {
			rel()
		}
	}
	rep := t03OKReport(mm)
	rep.Attempted = planned
	rep.Success = planned
	if mm.DownloadMiB > 0 {
		rep.Download = DownloadResult{State: "ok", Bytes: int64(mm.DownloadMiB) << 20, ElapsedMS: 500}
	}
	return rep
}

func TestQualityJobQuickRun(t *testing.T) {
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, newT03Clock().Now)
	cr := t03CreateQuick(t, s, "quick-1")
	if cr.Reused || cr.State != JobQueued || cr.Total != 1 || cr.Cursor != 0 {
		t.Fatalf("create response=%+v", cr)
	}
	jv := t03WaitJob(t, s, cr.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	if jv.Total != 1 || jv.Completed != 1 || jv.Queued != 0 || jv.Failed != 0 || jv.Canceled != 0 || jv.Running != 0 {
		t.Fatalf("counts=%+v", jv)
	}
	it := jv.Items[0]
	if it.State != ItemCompleted || it.Code != "all_passed" || it.ReportID == "" || it.Summary == nil || it.Summary.Samples != nil {
		t.Fatalf("item=%+v", it)
	}
	rv, err := s.Report(it.ReportID)
	if err != nil {
		t.Fatal(err)
	}
	rd := rv.(*ReportDetail)
	if rd.SlotID != "slot-1" || rd.Generation != 3 || rd.JobID != cr.JobID || rd.RunSeq != cr.RunSeq || rd.NodeID != "hk" {
		t.Fatalf("report=%+v", rd)
	}
	if rd.MethodVersion != MethodVersion || rd.ProfileVersion != "pv1" {
		t.Fatalf("report version fields=%+v", rd)
	}
	ov, _ := s.Overview()
	m := t03JSONMap(t, ov)
	ss := m["slot_summaries"].(map[string]any)["slot-1"].(map[string]any)
	if ss["quick"] == nil {
		t.Fatalf("quick summary missing: %v", ss)
	}
	if ss["latest"] != nil {
		t.Fatalf("quick must not set latest: %v", ss["latest"])
	}
	// Cursor: 0 is a full snapshot; the current cursor yields no changes; a
	// future cursor asks for a reset snapshot.
	v0, _ := s.Job(cr.JobID, 0)
	if len(v0.(*JobView).Items) != 1 {
		t.Fatal("after=0 must return full snapshot")
	}
	vc, _ := s.Job(cr.JobID, jv.Cursor)
	if len(vc.(*JobView).Items) != 0 || vc.(*JobView).Reset {
		t.Fatalf("after=current changed=%d reset=%v", len(vc.(*JobView).Items), vc.(*JobView).Reset)
	}
	vr, _ := s.Job(cr.JobID, jv.Cursor+100)
	if !vr.(*JobView).Reset || len(vr.(*JobView).Items) != 1 {
		t.Fatalf("after>cursor reset=%v items=%d", vr.(*JobView).Reset, len(vr.(*JobView).Items))
	}
}

func TestQualityJobPanicIsolated(t *testing.T) {
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		if _, err := mm.Admit(ctx, 2<<20); err != nil {
			t.Error(err)
		}
		panic("must not surface arbitrary panic text")
	})
	s := t03Open(t, t03DefaultInv(), m, newT03Clock().Now)
	v, err := s.Create(CreateRequest{OperationID: "panic", Mode: Deep, Download: true, ProfileVersion: "pv1", Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	j := t03WaitJob(t, s, v.(*CreateResponse).JobID, func(j *JobView) bool { return j.State == JobCompleted })
	if j.Failed != 1 || j.Items[0].Code != "measure_error" || m.count() != 1 || len(s.dlTokens) != 0 {
		t.Fatalf("panic handling: %+v", j)
	}
	ov, err := s.Overview()
	if err != nil {
		t.Fatal(err)
	}
	if b := ov.(*OverviewResponse).Budget; b.ReservedBytes != 0 || b.UsedBytes != 2<<20 || b.ReservedEchoes != 0 {
		t.Fatalf("budget=%+v", b)
	}
	m.setFn(nil)
	cr := t03CreateQuick(t, s, "again")
	t03WaitJob(t, s, cr.JobID, func(j *JobView) bool { return j.Completed == 1 })
}

func TestQualityJobStandardSummary(t *testing.T) {
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, newT03Clock().Now)
	v, err := s.Create(CreateRequest{OperationID: "std-1", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	cr := v.(*CreateResponse)
	jv := t03WaitJob(t, s, cr.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	if jv.Completed != 1 || jv.Queued != 0 {
		t.Fatalf("counts=%+v", jv)
	}
	ov, _ := s.Overview()
	ss := ov.(*OverviewResponse).SlotSummaries["slot-1"]
	if ss.Latest == nil || ss.LastAttempt == nil || ss.Quick != nil {
		t.Fatalf("summary latest=%v last=%v quick=%v", ss.Latest, ss.LastAttempt, ss.Quick)
	}
	if ss.Latest.Samples != nil || ss.Latest.RunSeq != cr.RunSeq || ss.Latest.Mode != Standard {
		t.Fatalf("latest=%+v", ss.Latest)
	}
	if ss.Latest.Quality.Score == nil && len(ss.Latest.Quality.Missing) == 0 {
		// no assertion on mock score; placeholder to keep shape visible
	}
	if ss.Latest.Generation != 3 || ss.Latest.NodeID != "hk" || ss.Latest.ProfileVersion != "pv1" {
		t.Fatalf("latest identity=%+v", ss.Latest)
	}
	// A second standard job must replace latest (newer run_seq).
	v2, err := s.Create(CreateRequest{OperationID: "std-2", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	cr2 := v2.(*CreateResponse)
	j2 := t03WaitJob(t, s, cr2.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	ov2, _ := s.Overview()
	ss2 := ov2.(*OverviewResponse).SlotSummaries["slot-1"]
	if ss2.Latest == nil || ss2.Latest.RunSeq != j2.RunSeq || ss2.Latest.RunSeq == cr.RunSeq {
		t.Fatalf("latest did not advance: %+v", ss2.Latest)
	}
}

func TestQualityJobIdempotentAndSingleFlight(t *testing.T) {
	inv := &t03Inventory{slots: map[string]uint64{"slot-1": 3, "slot-2": 3}}
	block := make(chan struct{})
	started := make(chan struct{}, 4)
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		started <- struct{}{}
		<-block
		return t03OKReport(mm)
	})
	s := t03Open(t, inv, m, newT03Clock().Now)
	req := CreateRequest{OperationID: "idem-1", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}}
	v1, err := s.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	cr1 := v1.(*CreateResponse)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("measurement did not start")
	}
	v2, err := s.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	cr2 := v2.(*CreateResponse)
	if !cr2.Reused || cr2.JobID != cr1.JobID {
		t.Fatalf("operation replay: %+v", cr2)
	}
	// same operation id, different payload -> 409
	bad := req
	bad.Targets = []Target{{ID: "slot-2", Generation: 3}}
	_, err = s.Create(bad)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 409 {
		t.Fatalf("operation conflict err=%v", err)
	}
	// new operation id, same single-flight key -> reused
	sf := req
	sf.OperationID = "sf-2"
	v3, err := s.Create(sf)
	if err != nil {
		t.Fatal(err)
	}
	cr3 := v3.(*CreateResponse)
	if !cr3.Reused || cr3.JobID != cr1.JobID {
		t.Fatalf("single-flight reuse: %+v", cr3)
	}
	// partial overlap -> 409 with busy_ids
	over := CreateRequest{OperationID: "over-1", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}, {ID: "slot-2", Generation: 3}}}
	_, err = s.Create(over)
	if !errors.As(err, &ae) || ae.Status != 409 || len(ae.BusyIDs) != 1 || ae.BusyIDs[0] != "slot-1" {
		t.Fatalf("overlap err=%v", err)
	}
	close(block)
	t03WaitJob(t, s, cr1.JobID, func(v *JobView) bool { return v.State == JobCompleted })
}

func TestQualityJobCancel(t *testing.T) {
	inv := &t03Inventory{slots: map[string]uint64{"slot-1": 3, "slot-2": 3}}
	started := make(chan struct{}, 4)
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		started <- struct{}{}
		select {
		case <-time.After(5 * time.Second):
			return t03OKReport(mm)
		case <-ctx.Done():
			return Report{State: "canceled", Verdict: "inconclusive", Planned: 5, Attempted: 1, Success: 1}
		}
	})
	s := t03Open(t, inv, m, newT03Clock().Now)
	v, err := s.Create(CreateRequest{OperationID: "cancel-1", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}, {ID: "slot-2", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	cr := v.(*CreateResponse)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("measurement did not start")
	}
	cv, err := s.Cancel(cr.JobID)
	if err != nil {
		t.Fatal(err)
	}
	cj := cv.(*JobView)
	if cj.State != JobCanceling && cj.State != JobCanceled {
		t.Fatalf("cancel state=%s", cj.State)
	}
	final := t03WaitJob(t, s, cr.JobID, func(v *JobView) bool { return v.State == JobCanceled })
	if final.Canceled != 2 || final.Completed != 0 || final.Running != 0 || final.Queued != 0 {
		t.Fatalf("canceled counts=%+v", final)
	}
	// idempotent + terminal wins
	if cv2, err := s.Cancel(cr.JobID); err != nil || cv2.(*JobView).State != JobCanceled {
		t.Fatalf("second cancel: %v %v", cv2, err)
	}
	if m.count() < 1 || m.count() > 2 {
		t.Fatalf("measured %d times after cancel (want 1 or 2, both dispatched before cancel)", m.count())
	}
}

func TestQualityJobBudgetAndLimits(t *testing.T) {
	clock := newT03Clock()
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report { return t03AdmitReport(ctx, mm) })
	opts := Options{Path: t.TempDir() + "/pq.db", Nodes: t03Nodes(), ProfileVersion: "pv1",
		DailyMiB: 1, DailyEchoes: 3, Download: true, Inventory: t03DefaultInv(), Measurer: m, Now: clock.Now}
	s, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// standard + download needs 2 MiB > 1 MiB deployment cap
	_, err = s.Create(CreateRequest{OperationID: "budget-1", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}, Download: true})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 429 || ae.Code != "budget_insufficient" || ae.RetryAfter <= 0 {
		t.Fatalf("budget err=%v", err)
	}
	// quick succeeds and consumes one echo through Admit
	q, err := s.Create(CreateRequest{OperationID: "budget-q", Mode: Quick, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	qc := q.(*CreateResponse)
	t03WaitJob(t, s, qc.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	ov, _ := s.Overview()
	b := ov.(*OverviewResponse).Budget
	if b.UsedEchoes != 1 || b.ReservedEchoes != 0 || b.RemainingEchoes != 2 {
		t.Fatalf("budget after quick=%+v", b)
	}
	if b.UsedBytes != 0 || b.RemainingBytes != 1<<20 {
		t.Fatalf("byte budget after quick=%+v", b)
	}
	// 501 targets -> 413 before anything is reserved.
	targets := make([]Target, 501)
	for i := range targets {
		targets[i] = Target{ID: "slot-1", Generation: 3}
	}
	_, err = s.Create(CreateRequest{OperationID: "too-big", Mode: Quick, ProfileVersion: "pv1", Targets: targets})
	if !errors.As(err, &ae) || ae.Status != 413 {
		t.Fatalf("too large err=%v", err)
	}
	// daily echo budget too small for a standard job
	_, err = s.Create(CreateRequest{OperationID: "budget-echo", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if !errors.As(err, &ae) || ae.Status != 429 {
		t.Fatalf("echo budget err=%v", err)
	}
	// standard without download uses 5 echoes but only 49 left
	if _, err := s.Create(CreateRequest{OperationID: "budget-echo2", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}}); err == nil {
		t.Fatalf("expected echo budget error")
	}
}

func TestQualityJobDownloadBudgetConsumes(t *testing.T) {
	clock := newT03Clock()
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report { return t03AdmitReport(ctx, mm) })
	s := t03Open(t, t03DefaultInv(), m, clock.Now)
	v, err := s.Create(CreateRequest{OperationID: "dl-1", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}, Download: true})
	if err != nil {
		t.Fatal(err)
	}
	cr := v.(*CreateResponse)
	if cr.ReservedBytes != 2<<20 {
		t.Fatalf("reserved=%d", cr.ReservedBytes)
	}
	t03WaitJob(t, s, cr.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	ov, _ := s.Overview()
	b := ov.(*OverviewResponse).Budget
	if b.UsedBytes != 2<<20 || b.ReservedBytes != 0 {
		t.Fatalf("budget after download=%+v", b)
	}
	if ov.(*OverviewResponse).SlotSummaries["slot-1"].Latest == nil {
		t.Fatal("latest missing after standard download")
	}
}

func TestQualityJobDeepPeers(t *testing.T) {
	m := &t03Measurer{}
	s := t03Open(t, t03DefaultInv(), m, newT03Clock().Now)
	v, err := s.Create(CreateRequest{OperationID: "deep-1", Mode: Deep, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}, Download: true})
	if err != nil {
		t.Fatal(err)
	}
	cr := v.(*CreateResponse)
	jv := t03WaitJob(t, s, cr.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	if jv.Completed != 1 {
		t.Fatalf("deep counts=%+v", jv)
	}
	if m.count() != 3 {
		t.Fatalf("deep measurements=%d want 3", m.count())
	}
	nodeOrder := []string{}
	m.mu.Lock()
	for _, c := range m.calls {
		nodeOrder = append(nodeOrder, c.NodeID)
	}
	m.mu.Unlock()
	if nodeOrder[0] != "hk" || nodeOrder[1] != "jp" || nodeOrder[2] != "sg" {
		t.Fatalf("node order=%v", nodeOrder)
	}
	it := jv.Items[0]
	if it.ReportID == "" || it.Summary == nil {
		t.Fatalf("deep item=%+v", it)
	}
	rv, err := s.Report(it.ReportID)
	if err != nil {
		t.Fatal(err)
	}
	rd := rv.(*ReportDetail)
	if len(rd.PeerReports) != 2 || rd.PeerReports[0].NodeID != "jp" || rd.PeerReports[1].NodeID != "sg" {
		t.Fatalf("peer reports=%+v", rd.PeerReports)
	}
	if rd.PeerReports[0].RunSeq != cr.RunSeq || rd.PeerReports[0].JobID != cr.JobID {
		t.Fatal("peer report identity not filled")
	}
	ov, _ := s.Overview()
	if ov.(*OverviewResponse).SlotSummaries["slot-1"].Latest == nil {
		t.Fatal("deep primary report should set latest")
	}
}

func TestQualityJobBatch500(t *testing.T) {
	if t03RaceEnabled {
		t.Skip("500-slot stress timing is covered without the race detector")
	}
	inv := &t03Inventory{slots: map[string]uint64{}}
	targets := make([]Target, 0, 500)
	for i := 0; i < 500; i++ {
		id := "big-" + strconv.Itoa(i)
		inv.slots[id] = 1
		targets = append(targets, Target{ID: id, Generation: 1})
	}
	s := t03Open(t, inv, &t03Measurer{}, newT03Clock().Now)
	start := time.Now()
	v, err := s.Create(CreateRequest{OperationID: "big-1", Mode: Quick, ProfileVersion: "pv1", Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	cr := v.(*CreateResponse)
	jv := t03WaitJob(t, s, cr.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	if jv.Total != 500 || jv.Completed != 500 || jv.Queued != 0 || jv.Running != 0 {
		t.Fatalf("500 batch counts: total=%d completed=%d queued=%d running=%d", jv.Total, jv.Completed, jv.Queued, jv.Running)
	}
	t.Logf("500-slot quick batch in %s", time.Since(start))
}

func TestQualityJobConcurrencyLimits(t *testing.T) {
	var mu sync.Mutex
	cur, peak := 0, 0
	release := make(chan struct{})
	var calls int32
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		atomic.AddInt32(&calls, 1)
		mu.Lock()
		cur++
		if cur > peak {
			peak = cur
		}
		mu.Unlock()
		<-release
		mu.Lock()
		cur--
		mu.Unlock()
		return t03OKReport(mm)
	})
	inv := &t03Inventory{slots: map[string]uint64{}}
	targets := make([]Target, 0, 8)
	for i := 0; i < 8; i++ {
		id := "slot-" + string(rune('a'+i))
		inv.slots[id] = 1
		targets = append(targets, Target{ID: id, Generation: 1})
	}
	s := t03Open(t, inv, m, newT03Clock().Now)
	if _, err := s.Create(CreateRequest{OperationID: "conc-1", Mode: Quick, ProfileVersion: "pv1", Targets: targets}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		p := peak
		mu.Unlock()
		if p >= 5 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if peak > 5 {
		t.Fatalf("peak concurrency %d > 5", peak)
	}
	if peak != 5 {
		t.Fatalf("expected to fill 5 running slots, peak=%d calls=%d", peak, calls)
	}
	close(release)
}

func TestQualityJobInterruptedOnClose(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/pq.db"
	clock := newT03Clock()
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		started <- struct{}{}
		select {
		case <-block:
			return t03OKReport(mm)
		case <-ctx.Done():
			return Report{State: "canceled", Verdict: "inconclusive"}
		}
	})
	opts := Options{Path: path, Nodes: t03Nodes(), ProfileVersion: "pv1", DailyMiB: 500, DailyEchoes: 5000,
		Download: true, Inventory: t03DefaultInv(), Measurer: m, Now: clock.Now}
	s, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.Create(CreateRequest{OperationID: "close-1", Mode: Quick, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	cr := v.(*CreateResponse)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("not started")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	j, err := s2.Job(cr.JobID, 0)
	if err != nil {
		t.Fatal(err)
	}
	jv := j.(*JobView)
	if jv.State != JobInterrupted {
		t.Fatalf("state after reopen=%s (want interrupted)", jv.State)
	}
	if jv.Running != 0 || jv.Queued != 0 {
		t.Fatalf("interrupted counts=%+v", jv)
	}
	time.Sleep(100 * time.Millisecond)
	if m.count() != 1 {
		t.Fatalf("reopened job replayed measurement: %d", m.count())
	}
	close(block)
}
