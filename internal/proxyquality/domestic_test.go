package proxyquality

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
)

type domesticFixture struct {
	calls          []egress.QualityOp
	failExit, html bool
	span           string
	length         int64
}

func (*domesticFixture) QualityCheck(string, uint64) string { return "" }
func (f *domesticFixture) QualityRoundTrip(_ context.Context, c egress.QualityCall) (*http.Response, error) {
	f.calls = append(f.calls, c.Op)
	r := &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, ContentLength: 32}
	switch c.Op {
	case egress.QualityEcho:
		r.Header.Set("Content-Type", "image/x-icon")
		if f.html {
			r.Header.Set("Content-Type", "text/html")
		}
	case egress.QualityExit:
		if f.failExit {
			return nil, &egress.QualityError{Code: "timeout"}
		}
		r.Body = io.NopCloser(strings.NewReader("当前 IP： 223.5.5.5   来自于：中国  浙江\n"))
	case egress.QualityDownload:
		r.StatusCode = 206
		r.Header.Set("Content-Range", f.span)
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set(qualityHeaderIP, "223.5.5.5")
		r.ContentLength = f.length
		r.Body = io.NopCloser(bytes.NewReader(make([]byte, 2<<20)))
	}
	return r, nil
}

func TestQualityDomesticMeasures(t *testing.T) {
	for _, mode := range []string{Quick, Standard} {
		f := &domesticFixture{failExit: mode == Quick, span: "bytes 0-2097151/14212085", length: 2 << 20}
		n := &engineNode{cfg: NodeConfig{ID: domesticID}, domestic: true}
		e := &Engine{nodes: map[string]*engineNode{domesticID: n}, m: f, maxMbps: 100e6}
		m := Measurement{Mode: mode, NodeID: domesticID, Target: Target{ID: "slot-1", Generation: 1}}
		if mode == Standard {
			m.DownloadMiB = 2
		}
		r := e.Measure(context.Background(), m)
		if r.Success != 5 || r.Attempted != 5 || r.Verdict != VerdictAllPassed || r.LatencyMS.MAD == nil || len(f.calls) < 6 || f.calls[5] != egress.QualityExit {
			t.Fatalf("wrong measurement: %+v", r)
		}
		for _, call := range f.calls[:5] {
			if call != egress.QualityEcho {
				t.Fatal("non-echo timed")
			}
		}
		if mode == Quick {
			if len(f.calls) != 6 || len(r.Exits) != 0 || r.Download.State != DownloadStateDisabled || r.Samples[5].Code != CodeSourceTimeout || !strings.Contains(strings.Join(r.Warnings, ","), "exit_unavailable") {
				t.Fatal("exit error not isolated")
			}
			continue
		}
		if len(f.calls) != 7 || f.calls[6] != egress.QualityDownload || len(r.Exits) != 1 || r.Exits[0].LocationHint != "中国 浙江" || r.Download.IP != "" || r.Download.Bytes != 2<<20 || r.Download.Mbps == nil {
			t.Fatalf("incomplete evidence %+v", r)
		}
		f.span = "bytes 1-2097152/14212085"
		if d, _, _ := e.downloadAttempt(context.Background(), n, m, 2, 7); d.State != CodeInvalidResponse || d.Bytes != 0 {
			t.Fatal("unexpected range accepted")
		}
		f.span = "bytes 0-2097151/14212085"
		f.length--
		if d, _, _ := e.downloadAttempt(context.Background(), n, m, 2, 7); d.State != DownloadStateLengthMismatch || d.Bytes != 0 {
			t.Fatal("unexpected length accepted")
		}
	}
}

func TestQualityDomesticRefusalAndCancel(t *testing.T) {
	for _, text := range []string{"<html>", "当前 IP：127.0.0.1 来自于：本地", "当前 IP：223.5.5.5 来自于：test\nother"} {
		if _, ok := parseDomesticExit(text); ok {
			t.Fatal("invalid public address accepted")
		}
	}
	f := &domesticFixture{html: true}
	e := &Engine{m: f, nodes: map[string]*engineNode{domesticID: {domestic: true}}}
	m := Measurement{NodeID: domesticID, Mode: Standard, DownloadMiB: 2}
	r := e.Measure(context.Background(), m)
	if len(f.calls) != 1 || r.Verdict != VerdictSourceError || r.Download.State != DownloadStateSkipped {
		t.Fatalf("HTML accepted or retried: %+v", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r = e.Measure(ctx, m); r.State != ReportStateCanceled || len(f.calls) != 1 {
		t.Fatal("canceled call sent")
	}
}

func TestQualityDomesticDeployment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	load := func(extra string) (Deployment, error) {
		if err := os.WriteFile(path, []byte(`{"admin_isolated":true,"profile_version":"v1","domestic":true`+extra+`}`), 0600); err != nil {
			t.Fatal(err)
		}
		return LoadDeployment(path)
	}
	for _, extra := range []string{`,"nodes":[{}]`, `,"daily_mib":61`, `,"daily_echoes":1201`} {
		if _, err := load(extra); err == nil {
			t.Fatalf("accepted %s", extra)
		}
	}
	cfg, err := load("")
	if err != nil || cfg.ProfileVersion != "cn:v1" || cfg.DailyEchoes != 600 || *cfg.DailyMiB != 30 {
		t.Fatal("invalid defaults")
	}
	cfg, err = load(`,"download":true,"daily_mib":0`)
	if err != nil || cfg.Download {
		t.Fatal("download must be disabled")
	}
	s := &Service{opts: Options{Domestic: true, DailyEchoes: 600}}
	req := SettingsRequest{Enabled: true, Targets: []string{"a", "b"}, IntervalMinutes: 60}
	if err := s.validateSettingsRequest(nil, settingsRecord{}, req); err != nil {
		t.Fatal(err)
	}
	if n, b := s.estimateSettings(settingsRecord{Enabled: true, Targets: req.Targets, IntervalMinutes: 60}); n != 288 || b != 0 {
		t.Fatalf("daily estimate %d / %d", n, b)
	}
	req.IntervalMinutes = 59
	if s.validateSettingsRequest(nil, settingsRecord{}, req) == nil {
		t.Fatal("fast schedule allowed")
	}
	req.IntervalMinutes, req.DailyStandard = 60, true
	if s.validateSettingsRequest(nil, settingsRecord{}, req) == nil {
		t.Fatal("automatic public download allowed")
	}
}

func TestQualityDomesticSerialBudget(t *testing.T) {
	m := &t03Measurer{fn: func(ctx context.Context, mm Measurement) Report {
		<-ctx.Done()
		return Report{State: ReportStateCanceled}
	}}
	inv := t03DefaultInv()
	inv.setGen("slot-2", 3)
	s, err := Open(Options{Path: filepath.Join(t.TempDir(), "quality.db"), Inventory: inv, Measurer: m, Domestic: true, Nodes: []Node{{ID: domesticID}}, ProfileVersion: "pv1", DailyEchoes: 12, DailyMiB: 4, Download: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	raw, err := s.Create(CreateRequest{OperationID: "budget-cn", Mode: Standard, Download: true, ProfileVersion: "pv1", Targets: []Target{{ID: "slot-1", Generation: 3}, {ID: "slot-2", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	id := raw.(*CreateResponse).JobID
	j := t03WaitJob(t, s, id, func(j *JobView) bool { return j.Running > 0 })
	if j.Running != 1 || j.Queued != 1 {
		t.Fatal("concurrent public sites")
	}
	check := func(echo int, b int64) {
		v, err := s.Overview()
		if err != nil {
			t.Fatal(err)
		}
		budget := v.(*OverviewResponse).Budget
		if budget.ReservedEchoes != echo || budget.ReservedBytes != b {
			t.Fatalf("bad reservation: %+v", budget)
		}
	}
	check(12, 4<<20)
	if _, err := s.Cancel(id); err != nil {
		t.Fatal(err)
	}
	t03WaitJob(t, s, id, func(j *JobView) bool { return isTerminalJobState(j.State) })
	check(0, 0)
}
