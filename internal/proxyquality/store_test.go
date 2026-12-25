package proxyquality

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func t03CountBucket(t *testing.T, s *Service, name string) int {
	t.Helper()
	n := 0
	_ = s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte(name)).Cursor()
		for k, _ := c.First(); k != nil; k, _ = c.Next() {
			n++
		}
		return nil
	})
	return n
}

func TestQualityStoreCleanupExpired(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	cr := t03CreateQuick(t, s, "clean-1")
	t03WaitJob(t, s, cr.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	if t03CountBucket(t, s, bucketJobs) != 1 {
		t.Fatal("job missing before cleanup")
	}
	clock.Add(25 * time.Hour)
	if err := s.cleanupOnce(clock.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Job(cr.JobID, 0); err == nil {
		t.Fatal("expired job still served")
	} else {
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != 404 {
			t.Fatalf("want 404 got %v", err)
		}
	}
	// The report is younger than 30 days and is still retained.
	if t03CountBucket(t, s, bucketReports) != 1 {
		t.Fatal("report should remain within 30d retention")
	}
}

func TestQualityStoreReportRetentionAndSummaryClear(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	now := clock.Now()
	for i := 0; i < 105; i++ {
		r := t03FullReport("ret-"+string(rune('a'+i%26))+string(rune('0'+i/26)), "slot-1", uint64(i+1), Quick, now)
		r.Planned, r.Attempted, r.Success = 1, 1, 1
		t03Store(t, s, r, nil)
	}
	if got := t03CountBucket(t, s, bucketReports); got != 100 {
		t.Fatalf("quick retention=%d want 100", got)
	}
	clock.Add(31 * 24 * time.Hour)
	if err := s.cleanupOnce(clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := t03CountBucket(t, s, bucketReports); got != 0 {
		t.Fatalf("expired reports left=%d", got)
	}
	ov, err := s.Overview()
	if err != nil {
		t.Fatal(err)
	}
	if q := ov.(*OverviewResponse).SlotSummaries["slot-1"].Quick; q != nil {
		t.Fatalf("summary pointer to deleted report: %+v", q)
	}
}

func TestQualityBudgetRolloverReReserves(t *testing.T) {
	clock := newT03Clock()
	clock.Set(time.Date(2026, 12, 25, 23, 59, 30, 0, time.UTC))
	inv := &t03Inventory{slots: map[string]uint64{}}
	for i := 0; i < 6; i++ {
		inv.slots["rw-"+string(rune('a'+i))] = 1
	}
	var started int32
	block := make(chan struct{})
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		atomic.AddInt32(&started, 1)
		<-block
		return t03OKReport(mm)
	})
	opts := Options{Path: t.TempDir() + "/pq.db", Nodes: t03Nodes(), ProfileVersion: "pv1",
		DailyMiB: 500, DailyEchoes: 30, Download: false, Inventory: inv, Measurer: m, Now: clock.Now}
	s, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	targets := make([]Target, 0, 5)
	for i := 0; i < 5; i++ {
		targets = append(targets, Target{ID: "rw-" + string(rune('a'+i)), Generation: 1})
	}
	if _, err := s.Create(CreateRequest{OperationID: "rw-a", Mode: Standard, ProfileVersion: "pv1", Targets: targets}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&started) < 5 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if atomic.LoadInt32(&started) < 5 {
		t.Fatalf("only %d of 5 measurements started", started)
	}
	v, err := s.Create(CreateRequest{OperationID: "rw-b", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "rw-f", Generation: 1}}})
	if err != nil {
		t.Fatalf("queued job create: %v", err)
	}
	crb := v.(*CreateResponse)
	// New UTC day: the queued item must acquire fresh quota before it runs.
	clock.Set(time.Date(2026, 12, 26, 0, 0, 5, 0, time.UTC))
	close(block)
	t03WaitJob(t, s, crb.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	ov, _ := s.Overview()
	if b := ov.(*OverviewResponse).Budget; b.RemainingEchoes != 30 || b.ReservedEchoes != 0 {
		t.Fatalf("new-day budget after rollover=%+v", b)
	}
	var old budgetRecord
	if err := s.db.View(func(tx *bolt.Tx) error {
		var err error
		old, err = loadBudget(tx, "2026-12-25")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if old.EchoReserved != 0 || old.EchoUsed != 0 {
		t.Fatalf("old day reservation not released: %+v", old)
	}
}

func TestQualityBudgetCorruptionFailsClosed(t *testing.T) {
	clock := newT03Clock()
	m := &t03Measurer{}
	s := t03Open(t, t03DefaultInv(), m, clock.Now)
	day := dayKey(clock.Now())
	for _, bad := range []string{
		`{`, `{"day":"` + day + `"}`,
		`{"day":"1970-01-01","echo_reserved":0,"echo_used":0,"bytes_reserved":0,"bytes_used":0,"bytes_actual":0}`,
		`{"day":"` + day + `","echo_reserved":0,"echo_used":-1,"bytes_reserved":0,"bytes_used":0,"bytes_actual":0}`,
		`{"day":"` + day + `","echo_reserved":0,"echo_used":0,"bytes_reserved":0,"bytes_used":9223372036854775807,"bytes_actual":0}`,
	} {
		if err := s.db.Update(func(tx *bolt.Tx) error {
			return tx.Bucket([]byte(bucketBudgets)).Put([]byte(day), []byte(bad))
		}); err != nil {
			t.Fatal(err)
		}
		_, err := s.Create(CreateRequest{OperationID: "corrupt", Mode: Quick, ProfileVersion: "pv1", Targets: []Target{{ID: "slot-1", Generation: 3}}})
		if ae, ok := asAPIError(err); !ok || ae.Status != 503 || ae.Code != "budget_unavailable" {
			t.Fatalf("create: %v", err)
		}
		if _, err := s.Overview(); err == nil {
			t.Fatal("corrupt quota shown as available")
		}
		if err := s.db.View(func(tx *bolt.Tx) error {
			if string(tx.Bucket([]byte(bucketBudgets)).Get([]byte(day))) != bad {
				return errors.New("damaged record replaced")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if m.count() != 0 || t03CountBucket(t, s, bucketJobs) != 0 {
		t.Fatal("sent or scheduled requests")
	}
}

func TestQualityBudgetCommitUnderflowStopsDispatch(t *testing.T) {
	clock := newT03Clock()
	started, resume := make(chan struct{}), make(chan struct{})
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		close(started)
		select {
		case <-ctx.Done():
		case <-resume:
		}
		return t03OKReport(mm)
	})
	s := t03Open(t, t03DefaultInv(), m, clock.Now)
	t03CreateQuick(t, s, "underflow")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("not started")
	}
	if err := s.db.Update(func(tx *bolt.Tx) error {
		return saveBudget(tx, budgetRecord{Day: dayKey(clock.Now())})
	}); err != nil {
		t.Fatal(err)
	}
	close(resume)
	select {
	case <-s.rootCtx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("failure not isolated")
	}
	if _, err := s.Create(CreateRequest{}); err == nil {
		t.Fatal("store still accepts work")
	}
	if t03CountBucket(t, s, bucketReports) != 0 {
		t.Fatal("partial result committed")
	}
}

func TestQualityBudgetDeepDownloadDay(t *testing.T) {
	clock := newT03Clock()
	day := dayKey(clock.Now())
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		rep := t03AdmitReport(ctx, mm)
		if mm.NodeID == "hk" {
			clock.Set(nextUTCMidnight(clock.Now()))
		}
		return rep
	})
	s := t03Open(t, t03DefaultInv(), m, clock.Now)
	v, err := s.Create(CreateRequest{OperationID: "deep-rollover", Mode: Deep, Download: true, ProfileVersion: "pv1", Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	t03WaitJob(t, s, v.(*CreateResponse).JobID, func(j *JobView) bool { return j.State == JobCompleted })
	if err := s.db.View(func(tx *bolt.Tx) error {
		for key, mib := range map[string]int64{day: 2, dayKey(clock.Now()): 6} {
			b, err := loadBudget(tx, key)
			if err != nil {
				return err
			}
			if b.BytesActual != mib<<20 || b.BytesUsed != b.BytesActual || b.BytesReserved != 0 || b.EchoReserved != 0 {
				t.Errorf("%s: %+v", key, b)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
