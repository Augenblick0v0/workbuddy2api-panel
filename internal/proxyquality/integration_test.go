package proxyquality

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Synthetic end-to-end: three independent TLS origins, one local CONNECT
// fixture, the actual scheduler, read-only engine and durable report API.
func TestQualityIntegratedDeep(t *testing.T) {
	var echoes, downloads atomic.Int32
	token := t02TokenFile(t, "synthetic-only")
	nodes := t03Nodes()
	cfg := EngineConfig{}
	var certs []*x509.Certificate
	for _, n := range nodes {
		id := n.ID
		node := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer synthetic-only" || r.Header.Get("Cookie") != "" {
				t.Error("unexpected headers")
				w.WriteHeader(403)
				return
			}
			if r.URL.Path == "/v1/echo" {
				echoes.Add(1)
				t02EchoOK(w, r, id, "8.8.8.8")
				return
			}
			mb, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/v1/download/"))
			if mb != 2 && mb != 3 {
				t.Error("unexpected download")
				w.WriteHeader(404)
				return
			}
			downloads.Add(1)
			t02WriteDownload(w, r, id, "8.8.8.8", mb, 70*time.Millisecond)
		}))
		t.Cleanup(node.Close)
		certs = append(certs, node.Certificate())
		cfg.Nodes = append(cfg.Nodes, NodeConfig{ID: id, Region: n.Region, Origin: node.URL, TokenFile: token})
	}
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), certs...)
	s, closeFn, err := (Deployment{EngineConfig: cfg, ProfileVersion: "integration", Download: true}).Start(m, filepath.Join(t.TempDir(), "quality.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	v, err := s.Create(CreateRequest{OperationID: "integrated", Mode: Deep, Download: true, ProfileVersion: "integration", Targets: []Target{{ID: "slot-1", Generation: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	j := t03WaitJob(t, s, v.(*CreateResponse).JobID, func(v *JobView) bool { return isTerminalJobState(v.State) })
	if j.Completed != 1 || len(j.Items) != 1 || j.Items[0].ReportID == "" {
		t.Fatalf("job=%+v", j)
	}
	d, err := s.Report(j.Items[0].ReportID)
	if err != nil {
		t.Fatal(err)
	}
	detail := d.(*ReportDetail)
	if len(detail.PeerReports) != 2 || detail.Success != 5 || detail.NodeID != nodes[0].ID {
		t.Fatalf("primary or peers missing: %+v", detail)
	}
	for _, rep := range append([]Report{detail.Report}, detail.PeerReports...) {
		if rep.Success != 5 || rep.Download.State != "ok" || len(rep.Samples) != 6 || rep.Quality.Score == nil {
			t.Fatalf("report %s: %s %d %v", rep.NodeID, rep.Download.State, rep.Success, rep.Warnings)
		}
	}
	ov, _ := s.Overview()
	budget := ov.(*OverviewResponse).Budget
	t.Logf("echo=%d downloads=%d CONNECT=%d used=%d actual=%d reserved=%d revision=%d", echoes.Load(), downloads.Load(), proxy.connects.Load(), budget.UsedBytes, budget.ActualBytes, budget.ReservedBytes, m.Snapshot().Revision)
	if echoes.Load() != 15 || downloads.Load() != 3 || proxy.connects.Load() != 18 || budget.UsedBytes != 8<<20 || budget.ActualBytes != 8<<20 || budget.ReservedBytes != 0 || budget.UsedEchoes != 15 || m.Snapshot().Revision != 1 {
		t.Fatal("unreconciled")
	}
}
func TestQualityInFlightMidnight(t *testing.T) {
	clock := newT03Clock()
	measurer := &t03Measurer{}
	measurer.setFn(func(ctx context.Context, m Measurement) Report {
		for i := 0; i < 5; i++ {
			if i == 1 {
				clock.Add(24 * time.Hour)
			}
			release, err := m.Admit(ctx, 0)
			if err != nil {
				t.Error(err)
				return Report{State: "failed"}
			}
			release()
		}
		release, err := m.Admit(ctx, 2<<20)
		if err != nil {
			t.Error(err)
			return Report{State: "failed"}
		}
		release()
		return t03OKReport(m)
	})
	s := t03Open(t, t03DefaultInv(), measurer, clock.Now)
	v, err := s.Create(CreateRequest{OperationID: "midnight", Mode: Standard, Download: true, ProfileVersion: "pv1", Targets: []Target{{ID: "slot-1", Generation: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	t03WaitJob(t, s, v.(*CreateResponse).JobID, func(j *JobView) bool { return isTerminalJobState(j.State) })
	ov, _ := s.Overview()
	b := ov.(*OverviewResponse).Budget
	if b.UsedEchoes != 4 || b.UsedBytes != 2<<20 || b.ReservedEchoes != 0 || b.ReservedBytes != 0 {
		t.Fatalf("%+v", b)
	}
}
