package proxyquality

import (
	"errors"
	"testing"
	"time"
)

func TestQualitySettingsRevisionAndIdempotency(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	v, err := s.Settings()
	if err != nil {
		t.Fatal(err)
	}
	sv := v.(*SettingsView)
	if sv.Revision != 1 || sv.Enabled || sv.IntervalMinutes != 30 || sv.PrimaryNode != "hk" || sv.DailyMiB != 500 || !sv.Download {
		t.Fatalf("defaults=%+v", sv)
	}
	req := SettingsRequest{ExpectedRevision: 1, OperationID: "set-1", Enabled: false,
		IntervalMinutes: 60, Targets: []string{"slot-1"}, DailyHourUTC: 4, DailyMiB: 100, PrimaryNode: "hk", Download: false}
	v2, err := s.SaveSettings(req)
	if err != nil {
		t.Fatal(err)
	}
	sv2 := v2.(*SettingsView)
	if sv2.Revision != 2 || sv2.IntervalMinutes != 60 || sv2.DailyMiB != 100 || sv2.Download {
		t.Fatalf("saved=%+v", sv2)
	}
	// same op + same payload replays revision 2 without a bump
	v3, err := s.SaveSettings(req)
	if err != nil {
		t.Fatal(err)
	}
	if v3.(*SettingsView).Revision != 2 {
		t.Fatalf("replay rev=%d", v3.(*SettingsView).Revision)
	}
	// same op different payload -> 409
	diff := req
	diff.IntervalMinutes = 30
	if _, err := s.SaveSettings(diff); err == nil {
		t.Fatal("expected operation conflict")
	} else {
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != 409 {
			t.Fatalf("conflict err=%v", err)
		}
	}
	// stale expected_revision -> 409
	stale := req
	stale.OperationID = "set-stale"
	stale.ExpectedRevision = 1
	if _, err := s.SaveSettings(stale); err == nil {
		t.Fatal("expected revision conflict")
	} else {
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != 409 || ae.Code != "settings_revision_conflict" {
			t.Fatalf("stale err=%v", err)
		}
	}
	// invalid values rejected without a revision bump
	bad := req
	bad.OperationID = "set-bad"
	bad.ExpectedRevision = 2
	bad.IntervalMinutes = 0
	if _, err := s.SaveSettings(bad); err == nil {
		t.Fatal("expected invalid interval")
	}
	bad = req
	bad.OperationID = "set-bad2"
	bad.ExpectedRevision = 2
	bad.DailyMiB = 501
	if _, err := s.SaveSettings(bad); err == nil {
		t.Fatal("expected daily cap error")
	}
	svv, _ := s.Settings()
	if svv.(*SettingsView).Revision != 2 {
		t.Fatalf("rejected save moved revision: %d", svv.(*SettingsView).Revision)
	}
}

func TestQualitySettingsPrimarySwitchInvalidatesProfile(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	// A standard report first, then primary switch must clear summary pointers.
	cr := t03CreateQuick(t, s, "p-primary-1")
	t03WaitJob(t, s, cr.JobID, func(v *JobView) bool { return v.State == JobCompleted })
	before, _ := s.Overview()
	if before.(*OverviewResponse).ProfileVersion != "pv1" {
		t.Fatalf("initial profile=%s", before.(*OverviewResponse).ProfileVersion)
	}
	req := SettingsRequest{ExpectedRevision: 1, OperationID: "switch-1", IntervalMinutes: 30,
		Targets: []string{"slot-1"}, DailyHourUTC: 3, DailyMiB: 500, PrimaryNode: "jp", Download: true}
	v, err := s.SaveSettings(req)
	if err != nil {
		t.Fatal(err)
	}
	if v.(*SettingsView).Revision != 2 {
		t.Fatalf("rev=%d", v.(*SettingsView).Revision)
	}
	after, _ := s.Overview()
	ov := after.(*OverviewResponse)
	if ov.ProfileVersion == "pv1" || ov.ProfileVersion == "" {
		t.Fatalf("profile version not bumped: %q", ov.ProfileVersion)
	}
	if ov.SlotSummaries["slot-1"].Quick != nil || ov.SlotSummaries["slot-1"].Latest != nil {
		t.Fatal("old profile summary not invalidated")
	}
	if _, err := s.Create(CreateRequest{OperationID: "old-pv", Mode: Quick, ProfileVersion: "pv1",
		Targets: []Target{{ID: "slot-1", Generation: 3}}}); err == nil {
		t.Fatal("old profile version must be rejected")
	} else {
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != 409 {
			t.Fatalf("old profile err=%v", err)
		}
	}
	if _, err := s.Create(CreateRequest{OperationID: "new-pv", Mode: Quick, ProfileVersion: ov.ProfileVersion,
		Targets: []Target{{ID: "slot-1", Generation: 3}}}); err != nil {
		t.Fatalf("new profile create: %v", err)
	}
	// New report under "jp" should update summary again.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ov2, _ := s.Overview()
		if ov2.(*OverviewResponse).SlotSummaries["slot-1"].Quick != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("new primary report did not refresh quick summary")
}
