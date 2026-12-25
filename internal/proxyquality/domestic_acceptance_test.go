package proxyquality

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
)

// Opt in only on the authorized host. The input is a private, isolated
// two-slot snapshot with no bindings, account data, probes or operations.
func TestQualityDomesticAuthorized(t *testing.T) {
	path := os.Getenv("WB_QUALITY_CN_SLOTS")
	if path == "" || os.Getenv("WB_QUALITY_CN_ACCEPTANCE") != "1" {
		t.Skip("domestic acceptance requires explicit authorization and two isolated slots")
	}
	m, err := egress.Open(path, egress.Options{})
	if err != nil {
		t.Fatal("private test snapshot unavailable")
	}
	defer m.CloseIdleConnections()
	snap := m.Snapshot()
	if len(snap.Slots) != 2 || len(snap.Bindings)+len(snap.PendingAccounts)+len(snap.ProbeResults)+len(snap.Operations) != 0 {
		t.Fatal("requires exactly two unbound isolated definitions")
	}
	var ids []string
	for id, slot := range snap.Slots {
		if m.QualityCheck(id, slot.TransportGeneration) != "" {
			t.Fatal("slot not ready")
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	dir := t.TempDir()
	file := filepath.Join(dir, "domestic.json")
	if os.WriteFile(file, []byte(`{"domestic":true,"admin_isolated":true,"profile_version":"acceptance-v1","daily_mib":4,"daily_echoes":18,"download":true}`), 0600) != nil {
		t.Fatal("cannot set test budget")
	}
	cfg, err := LoadDeployment(file)
	if err != nil {
		t.Fatal(err)
	}
	s, stop, err := cfg.Start(m, filepath.Join(dir, "quality.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for i, mode := range []string{Quick, Standard, Standard} {
		id := ids[i/2]
		target := Target{ID: id, Generation: snap.Slots[id].TransportGeneration}
		raw, err := s.Create(CreateRequest{OperationID: "domestic-" + string(rune('a'+i)), Mode: mode, ProfileVersion: cfg.ProfileVersion, Download: mode == Standard, Targets: []Target{target}})
		if err != nil {
			t.Fatal("domestic job not admitted")
		}
		jobID := raw.(*CreateResponse).JobID
		until := time.Now().Add(70 * time.Second)
		var j *JobView
		for time.Now().Before(until) {
			v, err := s.Job(jobID, 0)
			if err != nil {
				t.Fatal("job lookup failed")
			}
			j = v.(*JobView)
			if isTerminalJobState(j.State) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if j == nil || len(j.Items) != 1 {
			t.Fatal("domestic job incomplete")
		}
		if j.Completed != 1 {
			t.Logf("job=%s item=%s code=%s", j.State, j.Items[0].State, j.Items[0].Code)
		}
		v, err := s.Report(j.Items[0].ReportID)
		if err != nil {
			t.Fatal("missing report")
		}
		r := v.(*ReportDetail).Report
		for _, sample := range r.Samples {
			if !sample.OK {
				t.Logf("stage=%s status=%d code=%s", sample.Stage, sample.HTTPStatus, sample.Code)
			}
		}
		t.Logf("round=%d mode=%s success=%d/%d exits=%d bytes=%d state=%s", i+1, mode, r.Success, r.Attempted, len(r.Exits), r.Download.Bytes, r.Download.State)
		if j.Completed != 1 || r.NodeID != domesticID || r.Verdict != VerdictAllPassed || r.Success != 5 || len(r.Exits) != 1 || r.Exits[0].Count != 1 || r.LatencyMS.Median == nil || r.LatencyMS.MAD == nil || r.Download.IP != "" {
			t.Fatal("missing domestic evidence")
		}
		t.Logf("median_ms=%.1f MAD_ms=%.1f", *r.LatencyMS.Median, *r.LatencyMS.MAD)
		if mode == Quick {
			if r.Download.State != DownloadStateDisabled || len(r.Samples) != 6 {
				t.Fatal("quick included download")
			}
		} else {
			if len(r.Samples) != 7 || r.Download.Bytes != 2<<20 || r.Download.Mbps == nil || r.Download.State != DownloadStateOK && r.Download.State != DownloadStateLimited {
				t.Fatal("download evidence missing")
			}
			t.Logf("download_mbps=%.2f", *r.Download.Mbps)
		}
	}
	ov, err := s.Overview()
	if err != nil {
		t.Fatal(err)
	}
	b := ov.(*OverviewResponse).Budget
	if b.UsedEchoes != 18 || b.UsedBytes != 4<<20 || b.ActualBytes != 4<<20 || b.ReservedBytes != 0 || b.ReservedEchoes != 0 || snap.Revision != m.Snapshot().Revision {
		t.Fatal("accounting or configuration changed")
	}
	t.Log("18 lightweight requests; 4 MiB; no reservations; isolated revision unchanged")
}
