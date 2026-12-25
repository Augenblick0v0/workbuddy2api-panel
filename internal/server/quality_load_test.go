package server

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	pq "github.com/linguo2625469/workbuddy2api-panel/internal/proxyquality"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type qualityLoadResponse struct {
	*httptest.ResponseRecorder
	first time.Time
}

func (w *qualityLoadResponse) Write(b []byte) (int, error) {
	if w.first.IsZero() {
		w.first = time.Now()
	}
	return w.ResponseRecorder.Write(b)
}
func (w *qualityLoadResponse) WriteString(b string) (int, error) { return w.Write([]byte(b)) }

// Opt-in loopback baseline. No RPCs leave httptest; compare the same driver on the candidate.
func TestQualityLoad(t *testing.T) {
	if os.Getenv("WB_QUALITY_LOAD") != "1" {
		t.Skip("opt-in local load fixture")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sseOK)
	}))
	defer srv.Close()
	c, m := serverProxyFixture(t, srv.URL)
	p := pool.New("")
	defer p.Close()
	p.SetMaxInFlight(0)
	p.SetRouteAvailable(m.Available)
	p.Add(&auth.Auth{UID: "A", AccessToken: "fixture", ExpiresAt: time.Now().Add(time.Hour).Unix()})
	q, beginBatch, finish := loadMeasurement(t)
	defer finish()
	h := NewHandler(Config{Pool: p, Upstream: c, Quality: q})
	run := func(n int) {
		begin := time.Now()
		lat, first := make([]time.Duration, n), make([]time.Duration, n)
		var wg sync.WaitGroup
		for k := 0; k < 10; k++ {
			wg.Add(1)
			go func(k int) {
				defer wg.Done()
				for i := k; i < n; i += 10 {
					body := speedSmall
					if i%2 == 1 {
						body = `{"stream":true,` + body[1:]
					}
					r := httptest.NewRequest("POST", "/u/A/v1/chat/completions", strings.NewReader(body))
					w := &qualityLoadResponse{ResponseRecorder: httptest.NewRecorder()}
					start := time.Now()
					h.ServeHTTP(w, r)
					lat[i] = time.Since(start)
					first[i] = w.first.Sub(start)
					if w.Code != 200 || w.first.IsZero() || !strings.Contains(w.Body.String(), "你好") {
						t.Errorf("bad response %d: code=%d, bytes=%d", i, w.Code, w.Body.Len())
						return
					}
				}
			}(k)
		}
		wg.Wait()
		if t.Failed() {
			t.FailNow()
		}
		for _, a := range [][]time.Duration{lat, first} {
			sort.Slice(a, func(i, j int) bool { return a[i] < a[j] })
		}
		if n == 1000 && (first[949] > 28051900*time.Nanosecond || lat[949] > 28180600*time.Nanosecond) {
			t.Error("p95 exceeds baseline + 20ms")
		}
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		t.Logf("samples=%d elapsed=%v first p50=%v p95=%v total p50=%v p95=%v heap=%d goroutines=%d", n, time.Since(begin), first[n/2-1], first[n*95/100-1], lat[n/2-1], lat[n*95/100-1], mem.Alloc, runtime.NumGoroutine())
	}
	for _, parallel := range []bool{false, true} {
		t.Logf("parallel=%v", parallel)
		if parallel {
			beginBatch()
		}
		run(50)
		run(1000)
	}
}

// This is a separate, entirely loopback, quality plane. The chat driver and
// 5 ms upstream above stay identical to the original baseline.
func loadMeasurement(t *testing.T) (*pq.Service, func(), func()) {
	dir := t.TempDir()
	var active, downloads, echoes, peakEchoes, peakDownloads, tunnels atomic.Int32
	peak := func(v int32, p *atomic.Int32) {
		for old := p.Load(); old < v; old = p.Load() {
			if p.CompareAndSwap(old, v) {
				break
			}
		}
	}
	node := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rid := r.URL.Query().Get("request_id")
		if r.Header.Get("Authorization") != "Bearer load-node-only" || rid == "" {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/v1/echo" {
			peak(echoes.Add(1), &peakEchoes)
			defer echoes.Add(-1)
			time.Sleep(18 * time.Millisecond)
			fmt.Fprintf(w, `{"node_id":"load","request_id":%q,"ip":"8.8.8.8"}`, rid)
			return
		}
		if r.URL.Path != "/v1/download/2" {
			w.WriteHeader(404)
			return
		}
		peak(downloads.Add(1), &peakDownloads)
		defer downloads.Add(-1)
		w.Header().Set("X-Quality-Node", "load")
		w.Header().Set("X-Quality-Request-Id", rid)
		w.Header().Set("X-Quality-Observed-IP", "8.8.8.8")
		w.Header().Set("Content-Length", "2097152")
		w.Header().Set("Content-Type", "application/octet-stream")
		block := make([]byte, 64<<10)
		for i := 0; i < 32; i++ {
			if _, err := w.Write(block); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(5 * time.Millisecond)
		}
	}))
	t.Cleanup(node.Close)
	dest := node.Listener.Addr().String()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != dest {
			w.WriteHeader(403)
			return
		}
		remote, err := net.DialTimeout("tcp", dest, time.Second)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer remote.Close()
		client, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		active.Add(1)
		defer active.Add(-1)
		tunnels.Add(1)
		_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = rw.Flush()
		go func() { _, _ = io.Copy(remote, rw.Reader); _ = remote.Close() }()
		_, _ = io.Copy(client, remote)
	}))
	t.Cleanup(proxy.Close)
	roots := x509.NewCertPool()
	roots.AddCert(node.Certificate())
	inv, err := egress.Open(filepath.Join(dir, "proxies.json"), egress.Options{BaseTransport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}, AllowedCIDRs: []string{"127.0.0.0/8"}})
	if err != nil {
		t.Fatal(err)
	}
	var targets []pq.Target
	_, err = inv.Update(0, func(c *egress.Config) error {
		for i := 1; i <= 50; i++ {
			id := fmt.Sprintf("slot-%d", i)
			c.Slots[id] = egress.Slot{ID: id, Name: id, Scheme: "http", Host: "127.0.0.1", Port: proxy.Listener.Addr().(*net.TCPAddr).Port, Enabled: true}
			targets = append(targets, pq.Target{ID: id, Generation: 1})
		}
		c.NextSlotSeq = 51
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("load-node-only"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := pq.Deployment{EngineConfig: pq.EngineConfig{MaxMbps: 100, Nodes: []pq.NodeConfig{{ID: "load", Region: "local", Origin: node.URL, TokenFile: token}}}, ProfileVersion: "load", Download: true}
	q, stop, err := cfg.Start(inv, filepath.Join(dir, "quality.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	var job string
	begin := func() {
		v, err := q.Create(pq.CreateRequest{Mode: pq.Standard, OperationID: "load-50", ProfileVersion: "load", Download: true, Targets: targets})
		if err != nil {
			t.Fatal(err)
		}
		created := v.(*pq.CreateResponse)
		job = created.JobID
		if created.ReservedBytes != 100<<20 {
			t.Fatal("wrong reservation")
		}
		t.Logf("reserved=%d", created.ReservedBytes)
		deadline := time.Now().Add(4 * time.Second)
		for peakDownloads.Load() < 2 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
	}
	finish := func() {
		if job == "" {
			return
		}
		deadline := time.Now().Add(40 * time.Second)
		completed := 0
		for time.Now().Before(deadline) {
			v, err := q.Job(job, 0)
			if err != nil {
				t.Error(err)
				return
			}
			j := v.(*pq.JobView)
			completed = j.Completed
			if j.State == pq.JobCompleted {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		o, err := q.Overview()
		if err != nil {
			t.Error(err)
			return
		}
		ov := o.(*pq.OverviewResponse)
		stop()
		inv.CloseIdleConnections()
		for i := 0; i < 100 && (active.Load()+downloads.Load()+echoes.Load()) > 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		t.Logf("completed=%d peak_echoes=%d peak_downloads=%d tunnels=%d active=%d actual=%d reserved=%d observed_chats=%d goroutines_after_close=%d", completed, peakEchoes.Load(), peakDownloads.Load(), tunnels.Load(), active.Load(), ov.Budget.ActualBytes, ov.Budget.ReservedBytes, ov.Business.Total, runtime.NumGoroutine())
		if completed != 50 || peakEchoes.Load() != 5 || peakDownloads.Load() != 2 || active.Load() != 0 || tunnels.Load() != 300 || ov.Budget.ActualBytes != 100<<20 || ov.Budget.ReservedBytes != 0 || ov.Business.Total != 2100 {
			t.Error("quality load accounting or concurrency mismatch")
		}
	}
	return q, begin, finish
}
