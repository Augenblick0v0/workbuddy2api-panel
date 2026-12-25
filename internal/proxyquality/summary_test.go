package proxyquality

import (
	"net/url"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func t03Store(t *testing.T, s *Service, rep *Report, peers []Report) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.db.Update(func(tx *bolt.Tx) error {
		return s.storeReportTx(tx, rep, peers, s.now())
	}); err != nil {
		t.Fatalf("storeReportTx: %v", err)
	}
}

func t03FullReport(id, slot string, seq uint64, mode string, at time.Time) *Report {
	return &Report{
		ReportID: id, SlotID: slot, Generation: 3, JobID: "job-" + id, RunSeq: seq,
		Mode: mode, NodeID: "hk", ProfileVersion: "pv1", MethodVersion: MethodVersion,
		StartedAt: at.Add(-time.Second), FinishedAt: at, State: "completed", Verdict: "all_passed",
		Planned: 5, Attempted: 5, Success: 5, Exits: []Exit{}, Warnings: []string{},
	}
}

func TestQualitySummaryOrderingAndQuick(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	now := clock.Now()
	r5 := t03FullReport("r5", "slot-1", 5, Standard, now)
	t03Store(t, s, r5, nil)
	got := t03SummaryOf(t, s)
	if got.Latest == nil || got.Latest.RunSeq != 5 || got.LastAttempt == nil || got.LastAttempt.RunSeq != 5 {
		t.Fatalf("after r5: %+v", got)
	}
	// Older run_seq arriving late must not replace.
	r4 := t03FullReport("r4", "slot-1", 4, Standard, now.Add(time.Second))
	t03Store(t, s, r4, nil)
	got = t03SummaryOf(t, s)
	if got.Latest.RunSeq != 5 || got.LastAttempt.RunSeq != 5 {
		t.Fatalf("older report replaced latest: %+v", got)
	}
	// Quick sits in its own slot, not latest.
	rq := t03FullReport("rq", "slot-1", 6, Quick, now)
	rq.Planned, rq.Attempted, rq.Success = 1, 1, 1
	t03Store(t, s, rq, nil)
	got = t03SummaryOf(t, s)
	if got.Quick == nil || got.Quick.RunSeq != 6 || got.Latest.RunSeq != 5 {
		t.Fatalf("quick summary wrong: %+v", got)
	}
	// source_error is a last attempt but never a latest complete report.
	re := t03FullReport("re", "slot-1", 7, Standard, now)
	re.Verdict = "source_error"
	t03Store(t, s, re, nil)
	got = t03SummaryOf(t, s)
	if got.Latest.RunSeq != 5 || got.LastAttempt.RunSeq != 7 {
		t.Fatalf("source_error summary wrong: latest=%v last=%v", got.Latest, got.LastAttempt)
	}
	// incomplete report (attempted<planned) does not become latest.
	ri := t03FullReport("ri", "slot-1", 8, Standard, now)
	ri.Attempted, ri.Success = 3, 2
	t03Store(t, s, ri, nil)
	got = t03SummaryOf(t, s)
	if got.Latest.RunSeq != 5 {
		t.Fatalf("incomplete became latest: %+v", got.Latest)
	}
	// wrong generation is ignored.
	rg := t03FullReport("rg", "slot-1", 9, Standard, now)
	rg.Generation = 4
	t03Store(t, s, rg, nil)
	got = t03SummaryOf(t, s)
	if got.Latest.RunSeq != 5 {
		t.Fatalf("wrong generation became latest: %+v", got.Latest)
	}
}

func t03SummaryOf(t *testing.T, s *Service) *SlotSummary {
	t.Helper()
	ov, err := s.Overview()
	if err != nil {
		t.Fatal(err)
	}
	ss, ok := ov.(*OverviewResponse).SlotSummaries["slot-1"]
	if !ok {
		t.Fatalf("slot-1 summary missing")
	}
	return &ss
}

func TestQualitySummaryReportsPagingAndDetail(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	now := clock.Now()
	for i := 1; i <= 5; i++ {
		r := t03FullReport("rep-"+string(rune('0'+i)), "slot-1", uint64(i), Standard, now.Add(-time.Duration(5-i)*time.Minute))
		// Make the newest report carry a peer result for detail assertions.
		if i == 5 {
			peer := *t03FullReport("peer", "slot-1", 5, Deep, r.FinishedAt)
			peer.NodeID = "jp"
			t03Store(t, s, r, []Report{peer})
		} else {
			t03Store(t, s, r, nil)
		}
	}
	q := url.Values{"limit": {"2"}}
	v, err := s.Reports("slot-1", q)
	if err != nil {
		t.Fatal(err)
	}
	rl := v.(*ReportList)
	if len(rl.Reports) != 2 || rl.NextCursor == "" {
		t.Fatalf("page1=%d next=%q", len(rl.Reports), rl.NextCursor)
	}
	if rl.Reports[0].ReportID != "rep-5" || rl.Reports[1].ReportID != "rep-4" {
		t.Fatalf("paging order=%v %v", rl.Reports[0].ReportID, rl.Reports[1].ReportID)
	}
	q.Set("cursor", rl.NextCursor)
	v, err = s.Reports("slot-1", q)
	if err != nil {
		t.Fatal(err)
	}
	rl2 := v.(*ReportList)
	if len(rl2.Reports) != 2 || rl2.Reports[0].ReportID != "rep-3" {
		t.Fatalf("page2=%+v", rl2.Reports)
	}
	q.Set("cursor", rl2.NextCursor)
	v, _ = s.Reports("slot-1", q)
	rl3 := v.(*ReportList)
	if len(rl3.Reports) != 1 || rl3.NextCursor != "" {
		t.Fatalf("page3 len=%d cursor=%q", len(rl3.Reports), rl3.NextCursor)
	}
	// Filters.
	v, err = s.Reports("slot-1", url.Values{"mode": {"quick"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := v.(*ReportList); len(got.Reports) != 0 {
		t.Fatalf("mode filter leaked %d", len(got.Reports))
	}
	v, err = s.Reports("slot-1", url.Values{"generation": {"3"}, "node": {"hk"}})
	if err != nil || len(v.(*ReportList).Reports) != 5 {
		t.Fatalf("generation/node filter: %v", err)
	}
	v, err = s.Reports("slot-1", url.Values{"since": {now.Add(-2 * time.Minute).Format(time.RFC3339)}})
	if err != nil || len(v.(*ReportList).Reports) != 3 {
		t.Fatalf("since filter: %v %d", err, len(v.(*ReportList).Reports))
	}
	dv, err := s.Report("rep-5")
	if err != nil {
		t.Fatal(err)
	}
	rd := dv.(*ReportDetail)
	if len(rd.PeerReports) != 1 || rd.PeerReports[0].NodeID != "jp" {
		t.Fatalf("peer_reports missing: %+v", rd.PeerReports)
	}
	if _, err := s.Report("no-such"); err == nil {
		t.Fatal("missing report should 404")
	}
	// invalid cursor
	if _, err := s.Reports("slot-1", url.Values{"cursor": {"!!!"}}); err == nil {
		t.Fatal("invalid cursor should 400")
	}
}

func TestQualitySummaryGroups(t *testing.T) {
	clock := newT03Clock()
	inv := &t03Inventory{slots: map[string]uint64{"slot-1": 3, "slot-2": 3}}
	s := t03Open(t, inv, &t03Measurer{}, clock.Now)
	now := clock.Now()
	for _, id := range []string{"slot-1", "slot-2"} {
		rep := t03FullReport("g-"+id, id, 1, Standard, now)
		rep.Exits = []Exit{{IP: "203.0.113.11", Count: 5}}
		t03Store(t, s, rep, nil)
	}
	ov, _ := s.Overview()
	gs := ov.(*OverviewResponse).Groups
	if len(gs) != 1 || gs[0].IP != "203.0.113.11" || len(gs[0].IDs) != 2 {
		t.Fatalf("groups=%+v", gs)
	}
	clock.Set(now.Add(16 * time.Minute))
	ov2, _ := s.Overview()
	if len(ov2.(*OverviewResponse).Groups) != 0 {
		t.Fatal("stale group should be hidden after 15m")
	}
}
