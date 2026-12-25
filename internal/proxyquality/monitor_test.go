package proxyquality

import (
	"context"
	"errors"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func t03AllJobs(t *testing.T, s *Service) []*jobRecord {
	t.Helper()
	var out []*jobRecord
	_ = s.db.View(func(tx *bolt.Tx) error {
		jobs, err := s.loadAllJobsTx(tx)
		out = jobs
		return err
	})
	return out
}

func TestQualityMonitorScheduleDedupe(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	_, err := s.SaveSettings(SettingsRequest{ExpectedRevision: 1, OperationID: "mon-1", Enabled: true,
		IntervalMinutes: 5, Targets: []string{"slot-1"}, DailyHourUTC: 0, DailyMiB: 500, PrimaryNode: "hk", Download: true})
	if err != nil {
		t.Fatal(err)
	}
	s.monitorTick(clock.Now())
	jobs := t03AllJobs(t, s)
	if len(jobs) == 0 {
		t.Fatal("monitor did not create a quick job")
	}
	var autoQuick int
	for _, j := range jobs {
		if j.Auto && j.Mode == Quick {
			autoQuick++
		}
	}
	if autoQuick < 1 {
		t.Fatalf("no auto quick job: %+v", jobs)
	}
	before := len(jobs)
	s.monitorTick(clock.Now())
	if got := len(t03AllJobs(t, s)); got != before {
		t.Fatalf("same minute bucket produced duplicate: %d -> %d", before, got)
	}
	t03WaitJob(t, s, jobs[0].JobID, func(j *JobView) bool { return j.State == JobCompleted })
	clock.Add(5 * time.Minute)
	s.monitorTick(clock.Now())
	if got := len(t03AllJobs(t, s)); got != before+1 {
		t.Fatalf("next minute did not produce exactly one job: %d -> %d", before, got)
	}
	// Disabled monitor creates nothing new.
	if _, err := s.SaveSettings(SettingsRequest{ExpectedRevision: 2, OperationID: "mon-off", Enabled: false,
		IntervalMinutes: 5, Targets: []string{"slot-1"}, DailyHourUTC: 0, DailyMiB: 500, PrimaryNode: "hk", Download: true}); err != nil {
		t.Fatal(err)
	}
	before = len(t03AllJobs(t, s))
	clock.Add(5 * time.Minute)
	s.monitorTick(clock.Now())
	if got := len(t03AllJobs(t, s)); got != before {
		t.Fatalf("disabled monitor still created job: %d -> %d", before, got)
	}
}

func TestQualityMonitorDailyStandard(t *testing.T) {
	clock := newT03Clock()
	clock.Set(time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC))

	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	if _, err := s.SaveSettings(SettingsRequest{ExpectedRevision: 1, OperationID: "mon-daily", Enabled: true,
		IntervalMinutes: 60, Targets: []string{"slot-1"}, DailyStandard: true, DailyHourUTC: 5,
		DailyMiB: 500, PrimaryNode: "hk", Download: false}); err != nil {
		t.Fatal(err)
	}
	s.monitorTick(clock.Now())
	for _, j := range t03AllJobs(t, s) {
		if j.Mode == Standard {
			t.Fatal("daily standard ran before its hour")
		}
		// Advance the synthetic clock only after 04:00's quick task has
		// finished. Otherwise the same slot is legitimately still busy.
		t03WaitJob(t, s, j.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	}
	clock.Set(time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC))
	s.monitorTick(clock.Now())
	found := false
	for _, j := range t03AllJobs(t, s) {
		if j.Auto && j.Mode == Standard {
			found = true
			t03WaitJob(t, s, j.JobID, func(v *JobView) bool { return v.State == JobCompleted })
		}
	}
	if !found {
		t.Fatal("daily standard did not run at its hour")
	}
	s.monitorTick(clock.Now())
	if n := len(t03AllJobs(t, s)); n != 2 {
		t.Fatalf("expected 04:00 quick and 05:00 daily only, got %d", n)
	}
	clock.Add(24*time.Hour + time.Minute)
	s.monitorTick(clock.Now())
	for _, j := range t03AllJobs(t, s) {
		if j.RunSeq > 2 {
			t.Fatal("missed minutes must not be backfilled")
		}
	}
}

func TestQualityMonitorSkipsBusyManualSlot(t *testing.T) {
	clock := newT03Clock()
	m := &t03Measurer{}
	release := make(chan struct{})
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return t03OKReport(mm)
	})
	s := t03Open(t, t03DefaultInv(), m, clock.Now)
	cr := t03CreateQuick(t, s, "manual-in-progress")
	if _, err := s.SaveSettings(SettingsRequest{ExpectedRevision: 1, OperationID: "daily-overlap", Enabled: true,
		IntervalMinutes: 60, Targets: []string{"slot-1"}, DailyStandard: true, DailyHourUTC: 12,
		DailyMiB: 500, PrimaryNode: "hk", Download: true}); err != nil {
		t.Fatal(err)
	}
	s.monitorTick(clock.Now())
	close(release)
	t03WaitJob(t, s, cr.JobID, func(j *JobView) bool { return j.State == JobCompleted })
	s.monitorTick(clock.Now())
	if s.monitorMetaGet("monitor_last_daily_error") != "busy" || len(t03AllJobs(t, s)) != 1 || m.count() != 1 {
		t.Fatal("busy manual slot must not be retested")
	}
}

func TestQualityMonitorFaultAndRecoveryAlerts(t *testing.T) {
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		return Report{State: "completed", Verdict: "none_passed", Planned: 5, Attempted: 5, Success: 0}
	})
	s := t03Open(t, t03DefaultInv(), m, newT03Clock().Now)
	// Same slot, same generation, three consecutive clearly-proxy failures.
	for i := 0; i < 3; i++ {
		v, err := s.Create(CreateRequest{OperationID: "fault-" + string(rune('0'+i)), Mode: Standard, ProfileVersion: "pv1",
			Targets: []Target{{ID: "slot-1", Generation: 3}}})
		if err != nil {
			t.Fatal(err)
		}
		t03WaitJob(t, s, v.(*CreateResponse).JobID, func(v *JobView) bool { return v.State == JobCompleted })
	}
	ov, _ := s.Overview()
	if n := countAlertCode(ov.(*OverviewResponse).Alerts, "fault"); n != 1 {
		t.Fatalf("fault alerts=%d, alerts=%+v", n, ov.(*OverviewResponse).Alerts)
	}
	// One successful round recovers and alerts once.
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		rep := t03OKReport(mm)
		return rep
	})
	v, err := s.Create(CreateRequest{OperationID: "recover-1", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	t03WaitJob(t, s, v.(*CreateResponse).JobID, func(v *JobView) bool { return v.State == JobCompleted })
	ov2, _ := s.Overview()
	if n := countAlertCode(ov2.(*OverviewResponse).Alerts, "recovered"); n != 1 {
		t.Fatalf("recovered alerts=%d alerts=%+v", n, ov2.(*OverviewResponse).Alerts)
	}
}

func countAlertCode(alerts []Alert, code string) int {
	n := 0
	for _, a := range alerts {
		if a.Code == code {
			n++
		}
	}
	return n
}

func TestQualityMonitorNodeAnomalyPause(t *testing.T) {
	inv := &t03Inventory{slots: map[string]uint64{"slot-1": 3, "slot-2": 3, "slot-3": 3}}
	m := &t03Measurer{}
	m.setFn(func(ctx context.Context, mm Measurement) Report {
		return Report{State: "completed", Verdict: "source_error", Planned: 5, Attempted: 5, Success: 0,
			Samples: []Sample{{Index: 1, Stage: "echo", Code: "invalid_response"}}}
	})
	s := t03Open(t, inv, m, newT03Clock().Now)
	for i, id := range []string{"slot-1", "slot-2", "slot-3"} {
		v, err := s.Create(CreateRequest{OperationID: "node-anom-" + string(rune('0'+i)), Mode: Standard, ProfileVersion: "pv1",
			Targets: []Target{{ID: id, Generation: 3}}})
		if err != nil {
			t.Fatal(err)
		}
		t03WaitJob(t, s, v.(*CreateResponse).JobID, func(v *JobView) bool { return v.State == JobCompleted })
	}
	if !s.nodeHealth["hk"].Paused {
		t.Fatalf("node should be paused after 3 distinct slot source errors: %+v", s.nodeHealth["hk"])
	}
	ov, _ := s.Overview()
	if countAlertCode(ov.(*OverviewResponse).Alerts, "node_anomaly") != 1 {
		t.Fatalf("node_anomaly alert missing: %+v", ov.(*OverviewResponse).Alerts)
	}
	// After the pause, one probe from a new job is allowed; success clears it.
	m.setFn(func(ctx context.Context, mm Measurement) Report { return t03OKReport(mm) })
	v, err := s.Create(CreateRequest{OperationID: "node-probe", Mode: Standard, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	t03WaitJob(t, s, v.(*CreateResponse).JobID, func(v *JobView) bool { return v.State == JobCompleted })
	if s.nodeHealth["hk"].Paused {
		t.Fatal("successful probe should clear node pause")
	}
}

func TestQualityMonitorExpiryAlertAndAck(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	now := clock.Now()
	exp := now.Add(2 * time.Hour).UTC().Format(time.RFC3339)
	pv, err := s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 0, OperationID: "exp-prev",
		Rows: []MetadataRow{{ID: "slot-1", ExpiresAt: exp}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Metadata(MetadataRequest{ExpectedRevision: 0, OperationID: "exp-commit",
		PreviewID: pv.(*MetadataResponse).PreviewID, Rows: []MetadataRow{{ID: "slot-1", ExpiresAt: exp}}}); err != nil {
		t.Fatal(err)
	}
	s.monitorTick(now)
	ov, _ := s.Overview()
	var alert *Alert
	for i := range ov.(*OverviewResponse).Alerts {
		a := ov.(*OverviewResponse).Alerts[i]
		if a.Code == "expiry_1d" && a.SlotID == "slot-1" {
			alert = &a
		}
	}
	if alert == nil {
		t.Fatalf("expiry_1d alert missing: %+v", ov.(*OverviewResponse).Alerts)
	}
	v, err := s.Ack(alert.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !v.(*Alert).Acknowledged {
		t.Fatal("ack did not set acknowledged")
	}
	ov2, _ := s.Overview()
	found := false
	for _, a := range ov2.(*OverviewResponse).Alerts {
		if a.ID == alert.ID {
			found = a.Acknowledged
		}
	}
	if !found {
		t.Fatal("acknowledged state not persisted")
	}
	if _, err := s.Ack(alert.ID); err != nil {
		t.Fatal("ack must be idempotent")
	}
	_, err = s.Ack("missing-alert")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("missing ack err=%v", err)
	}
}

func TestQualityMonitorExitNeedsSameFamilyEvidence(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	if err := s.db.Update(func(tx *bolt.Tx) error {
		if err := putJSON(tx, bucketSlotMeta, "slot-1", SlotMetadata{FixedIPs: []string{"203.0.113.1", "2001:db8::1"}}); err != nil {
			return err
		}
		st := monitorSlotState{}
		for i, v := range []struct {
			exits   []Exit
			alerted bool
		}{
			{[]Exit{{IP: "203.0.113.2", Count: 1}, {IP: "2001:db8::2", Count: 1}}, false},
			{[]Exit{{IP: "203.0.113.2", Count: 2}}, true},
			{[]Exit{{IP: "2001:db8::1", Count: 3}}, true},
			{[]Exit{{IP: "203.0.113.1", Count: 2}, {IP: "2001:db8::1", Count: 2}}, false},
		} {
			r := Report{SlotID: "slot-1", State: ReportStateCompleted, Exits: v.exits}
			if err := s.noteExitChangeTx(tx, &r, &st, clock.Now()); err != nil {
				return err
			}
			if st.ExitAlerted != v.alerted {
				t.Errorf("step %d: alerted=%t", i, st.ExitAlerted)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
