package proxyquality

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
)

// ---- four-protocol controlled fixtures -------------------------------------

type t02Proxy struct {
	srv      *httptest.Server
	connects atomic.Int64
	mu       sync.Mutex
	conns    []net.Conn
}

func newT02Proxy(t *testing.T, secure bool) *t02Proxy {
	t.Helper()
	p := &t02Proxy{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "connect required", http.StatusMethodNotAllowed)
			return
		}
		p.connects.Add(1)
		dst, err := net.DialTimeout("tcp", r.Host, 3*time.Second)
		if err != nil {
			http.Error(w, "dial failed", http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			dst.Close()
			return
		}
		client, rw, err := hj.Hijack()
		if err != nil {
			dst.Close()
			return
		}
		p.mu.Lock()
		p.conns = append(p.conns, client)
		p.mu.Unlock()
		_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = rw.Flush()
		go func() { _, _ = io.Copy(dst, client); dst.Close() }()
		go func() { _, _ = io.Copy(client, dst); client.Close() }()
	})
	if secure {
		p.srv = httptest.NewTLSServer(h)
	} else {
		p.srv = httptest.NewServer(h)
	}
	t.Cleanup(func() {
		p.srv.Close()
		p.mu.Lock()
		for _, c := range p.conns {
			c.Close()
		}
		p.mu.Unlock()
	})
	return p
}

type t02Socks struct {
	ln    net.Listener
	conns atomic.Int64
	mu    sync.Mutex
	live  map[net.Conn]bool
}

func newT02Socks(t *testing.T) *t02Socks {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &t02Socks{ln: ln, live: map[net.Conn]bool{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.conns.Add(1)
			s.mu.Lock()
			s.live[c] = true
			s.mu.Unlock()
			go s.serve(c)
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		s.mu.Lock()
		for c := range s.live {
			c.Close()
		}
		s.mu.Unlock()
	})
	return s
}

func (s *t02Socks) serve(c net.Conn) {
	defer func() {
		c.Close()
		s.mu.Lock()
		delete(s.live, c)
		s.mu.Unlock()
	}()
	var h [4]byte
	if _, err := io.ReadFull(c, h[:2]); err != nil || h[0] != 5 {
		return
	}
	methods := make([]byte, int(h[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	if _, err := io.ReadFull(c, h[:]); err != nil || h[0] != 5 || h[1] != 1 {
		return
	}
	var host string
	switch h[3] {
	case 1:
		b := make([]byte, 4)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = net.IP(b).String()
	case 4:
		b := make([]byte, 16)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = net.IP(b).String()
	case 3:
		if _, err := io.ReadFull(c, h[:1]); err != nil {
			return
		}
		b := make([]byte, int(h[0]))
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = string(b)
	default:
		return
	}
	var pb [2]byte
	if _, err := io.ReadFull(c, pb[:]); err != nil {
		return
	}
	port := int(pb[0])<<8 | int(pb[1])
	dst, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer dst.Close()
	if _, err := c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	done := make(chan struct{}, 1)
	go func() { _, _ = io.Copy(dst, c); done <- struct{}{} }()
	_, _ = io.Copy(c, dst)
	<-done
}

// ---- engine/manager fixtures ------------------------------------------------

func t02TokenFile(t *testing.T, token string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "quality-token")
	if err := os.WriteFile(p, []byte(token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func t02SlotFromURL(t *testing.T, raw string) egress.Slot {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return egress.Slot{ID: "slot-1", Name: "quality-fixture", Enabled: true, Scheme: u.Scheme, Host: u.Hostname(), Port: port}
}

func t02Manager(t *testing.T, slot egress.Slot, certs ...*x509.Certificate) *egress.Manager {
	t.Helper()
	roots := x509.NewCertPool()
	for _, c := range certs {
		roots.AddCert(c)
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = &tls.Config{RootCAs: roots}
	m, err := egress.Open(filepath.Join(t.TempDir(), "proxies.json"), egress.Options{
		BaseTransport: base,
		AllowedCIDRs:  []string{"127.0.0.0/8"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Update(0, func(c *egress.Config) error {
		c.NextSlotSeq = 2
		c.Slots[slot.ID] = slot
		c.Bindings["acct"] = slot.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.CloseIdleConnections)
	return m
}

func t02Engine(t *testing.T, m *egress.Manager, nodeOrigin string, maxMbps int) *Engine {
	t.Helper()
	e, err := NewEngine(m, EngineConfig{
		Nodes:   []NodeConfig{{ID: "hk", Region: "HK", Origin: nodeOrigin, TokenFile: t02TokenFile(t, "synthetic-quality-token")}},
		MaxMbps: maxMbps,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}

func t02EchoOK(w http.ResponseWriter, r *http.Request, nodeID, ip string) {
	rid := r.URL.Query().Get("request_id")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"node_id": nodeID, "request_id": rid, "ip": ip})
}

func t02WriteDownload(w http.ResponseWriter, r *http.Request, nodeID, ip string, mib int, pace time.Duration) {
	rid := r.URL.Query().Get("request_id")
	want := mib << 20
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Cache-Control", "no-store")
	h.Set(qualityHeaderNode, nodeID)
	h.Set(qualityHeaderRequestID, rid)
	h.Set(qualityHeaderIP, ip)
	h.Set("Content-Length", strconv.Itoa(want))
	w.WriteHeader(http.StatusOK)
	block := make([]byte, 64<<10)
	for i := range block {
		block[i] = byte(i*7 + 0x5a)
	}
	written := 0
	if pace > 0 {
		n, _ := w.Write(block)
		written += n
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(pace)
	}
	for written < want {
		n, err := w.Write(block[:minInt(len(block), want-written)])
		if err != nil {
			return
		}
		written += n
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func t02SuccessNode(t *testing.T, pace time.Duration) (*httptest.Server, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	var echoes, downloads atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/echo":
			echoes.Add(1)
			t02EchoOK(w, r, "hk", "8.8.8.8")
		case strings.HasPrefix(r.URL.Path, "/v1/download/"):
			downloads.Add(1)
			mib, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/v1/download/"))
			if err != nil || (mib != 2 && mib != 3) {
				http.Error(w, "bad mib", http.StatusBadRequest)
				return
			}
			t02WriteDownload(w, r, "hk", "8.8.8.8", mib, pace)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &echoes, &downloads
}

type t02Admit struct {
	mu       sync.Mutex
	echo     int
	download int
	released int
	bytes    []int64
	denyAt   int
	cancelAt int
	cancel   context.CancelFunc
	onCall   func(call int)
}

func (a *t02Admit) admit(_ context.Context, bytes int64) (func(), error) {
	a.mu.Lock()
	a.bytes = append(a.bytes, bytes)
	call := len(a.bytes)
	if bytes == 0 {
		a.echo++
	} else {
		a.download++
	}
	a.mu.Unlock()
	if a.onCall != nil {
		a.onCall(call)
	}
	if a.denyAt != 0 && call == a.denyAt {
		return nil, errors.New("fixture denied")
	}
	if a.cancelAt != 0 && call == a.cancelAt && a.cancel != nil {
		a.cancel()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			a.mu.Lock()
			a.released++
			a.mu.Unlock()
		})
	}, nil
}

func t02Measurement(mode string, dmib int, admit *t02Admit) Measurement {
	mm := Measurement{
		Target:      Target{ID: "slot-1", Generation: 1},
		NodeID:      "hk",
		Mode:        mode,
		DownloadMiB: dmib,
	}
	if admit != nil {
		mm.Admit = admit.admit
	}
	return mm
}

// ---- scoring tests ----------------------------------------------------------

func TestQualityScoreExamples(t *testing.T) {
	// §3.3 example one: 82,94,86,79,92 -> 96/A.
	a := scoreV1(scoreInput{
		Mode: Standard, State: ReportStateCompleted, Planned: 5, Attempted: 5, Success: 5,
		Median: floatPtr(86), MAD: floatPtr(6), DownloadState: DownloadStateOK, DownloadMbps: floatPtr(33.55),
	})
	if a.Score == nil || *a.Score != 96 || a.Grade != "A" {
		t.Fatalf("example1 score=%v grade=%s", a.Score, a.Grade)
	}
	wantParts := map[string]int{"success": 40, "latency": 25, "stability": 13, "speed": 18}
	for k, v := range wantParts {
		if a.Parts[k] != v {
			t.Fatalf("example1 part %s=%d want %d", k, a.Parts[k], v)
		}
	}
	if a.Cap != nil || len(a.Missing) != 0 {
		t.Fatalf("example1 cap=%v missing=%v", a.Cap, a.Missing)
	}

	// §3.3 example two: 240,420,432,606,timeout -> 63/D (4/5 capped at 79).
	b := scoreV1(scoreInput{
		Mode: Standard, State: ReportStateCompleted, Planned: 5, Attempted: 5, Success: 4,
		Median: floatPtr(426), MAD: floatPtr(93), DownloadState: DownloadStateOK, DownloadMbps: floatPtr(6.20),
	})
	if b.Score == nil || *b.Score != 63 || b.Grade != "D" {
		t.Fatalf("example2 score=%v grade=%s", b.Score, b.Grade)
	}
	if b.Cap == nil || *b.Cap != 79 {
		t.Fatalf("example2 cap=%v", b.Cap)
	}
	if b.Parts["success"] != 32 || b.Parts["latency"] != 17 || b.Parts["stability"] != 5 || b.Parts["speed"] != 9 {
		t.Fatalf("example2 parts=%v", b.Parts)
	}
}

func TestQualityScoreRules(t *testing.T) {
	base := scoreInput{Mode: Standard, State: ReportStateCompleted, Planned: 5, Attempted: 5, Success: 5,
		Median: floatPtr(100), MAD: floatPtr(3), DownloadState: DownloadStateOK, DownloadMbps: floatPtr(60)}

	// 4/5 caps at 79 and can never be A.
	c4 := base
	c4.Success = 4
	s4 := scoreV1(c4)
	if s4.Score == nil || *s4.Score > 79 || s4.Grade == "A" {
		t.Fatalf("4/5 cap failed: %v %s", s4.Score, s4.Grade)
	}
	// 3/5 caps at 59.
	c3 := base
	c3.Success = 3
	s3 := scoreV1(c3)
	if s3.Score == nil || *s3.Score > 59 {
		t.Fatalf("3/5 cap failed: %v", s3.Score)
	}
	// 1-2 successes are never rated.
	low := base
	low.Success = 2
	if sl := scoreV1(low); sl.Score != nil || len(sl.Missing) == 0 {
		t.Fatalf("2/5 must not be rated: %+v", sl)
	}
	// A full 0/5 with definitive proxy-side failures is F0.
	f := base
	f.Success = 0
	f.Median, f.MAD, f.DownloadMbps = nil, nil, nil
	f.DownloadState = DownloadStateDisabled
	f.AllDefinitiveProxyFailures = true
	sf := scoreV1(f)
	if sf.Score == nil || *sf.Score != 0 || sf.Grade != "F" {
		t.Fatalf("F0 failed: %+v", sf)
	}
	// Timeouts alone do not prove the proxy broken: unrated.
	f.AllDefinitiveProxyFailures = false
	if st := scoreV1(f); st.Score != nil || st.Grade == "F" {
		t.Fatalf("timeout-only must not be F: %+v", st)
	}
	// Download invalid means no rating but a score is not fabricated as zero.
	nd := base
	nd.DownloadState = DownloadStateTimeout
	nd.DownloadMbps = nil
	if sn := scoreV1(nd); sn.Score != nil || len(sn.Missing) == 0 {
		t.Fatalf("invalid download must be unrated: %+v", sn)
	}
	// Missing attribution never affects the network score.
	mn := base
	mn.SourceAnomaly = false
	if sm := scoreV1(mn); sm.Score == nil {
		t.Fatal("geo absence must not block scoring")
	}
	// Source anomaly blocks rating.
	sa := base
	sa.SourceAnomaly = true
	if ss := scoreV1(sa); ss.Score != nil {
		t.Fatal("source anomaly must block rating")
	}
	// Quick is never rated.
	q := base
	q.Mode = Quick
	q.Planned, q.Attempted, q.Success = 1, 1, 1
	if sq := scoreV1(q); sq.Score != nil {
		t.Fatal("quick must not be rated")
	}
}

func TestQualityScoreLatencySummary(t *testing.T) {
	l := summarizeLatency([]float64{82, 94, 86, 79, 92})
	if l.Median == nil || *l.Median != 86 || l.MAD == nil || *l.MAD != 6 {
		t.Fatalf("latency summary=%+v", l)
	}
	l2 := summarizeLatency([]float64{240, 420, 432, 606})
	if l2.Median == nil || *l2.Median != 426 || l2.MAD == nil || *l2.MAD != 93 {
		t.Fatalf("latency summary2=%+v", l2)
	}
	if l2.Min == nil || *l2.Min != 240 || l2.Max == nil || *l2.Max != 606 || l2.Mean == nil {
		t.Fatalf("latency min/max=%+v", l2)
	}
	if l3 := summarizeLatency([]float64{100, 120}); l3.MAD != nil || l3.Median == nil || *l3.Median != 110 {
		t.Fatalf("2-point MAD must be nil: %+v", l3)
	}
}

// ---- end-to-end measurement tests -------------------------------------------

func TestQualityMeasureStandard(t *testing.T) {
	node, echoes, downloads := t02SuccessNode(t, 60*time.Millisecond)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e := t02Engine(t, m, node.URL, 1000)
	admit := &t02Admit{}
	rep := e.Measure(context.Background(), t02Measurement(Standard, 2, admit))

	if rep.ReportID == "" || !strings.HasPrefix(rep.ReportID, "rq-") {
		t.Fatalf("report id=%q", rep.ReportID)
	}
	if rep.SlotID != "slot-1" || rep.Generation != 1 || rep.NodeID != "hk" || rep.Mode != Standard || rep.MethodVersion != MethodVersion {
		t.Fatalf("report identity wrong: %+v", rep)
	}
	if rep.StartedAt.IsZero() || rep.FinishedAt.IsZero() || rep.FinishedAt.Before(rep.StartedAt) {
		t.Fatalf("timestamps wrong: %v %v", rep.StartedAt, rep.FinishedAt)
	}
	if rep.State != ReportStateCompleted || rep.Verdict != VerdictAllPassed {
		t.Fatalf("state/verdict=%s/%s", rep.State, rep.Verdict)
	}
	if rep.Planned != 5 || rep.Attempted != 5 || rep.Success != 5 || rep.Skipped != 0 {
		t.Fatalf("counts=%d/%d/%d/%d", rep.Planned, rep.Attempted, rep.Success, rep.Skipped)
	}
	if rep.LatencyMS.Median == nil || rep.LatencyMS.MAD == nil || rep.LatencyMS.Min == nil || rep.LatencyMS.Max == nil || rep.LatencyMS.Mean == nil {
		t.Fatalf("latency missing: %+v", rep.LatencyMS)
	}
	if rep.Download.State != DownloadStateOK || rep.Download.Bytes != 2<<20 || rep.Download.Mbps == nil || *rep.Download.Mbps <= 0 {
		t.Fatalf("download wrong: %+v", rep.Download)
	}
	if rep.Quality.Score == nil || rep.Quality.Grade == "" || len(rep.Quality.Parts) != 4 || len(rep.Quality.Missing) != 0 {
		t.Fatalf("quality wrong: %+v", rep.Quality)
	}
	if len(rep.Exits) != 1 || rep.Exits[0].IP != "8.8.8.8" || rep.Exits[0].Count != 5 {
		t.Fatalf("exits=%+v", rep.Exits)
	}
	if len(rep.Samples) != 6 {
		t.Fatalf("samples=%d", len(rep.Samples))
	}
	echoOK, dlOK := 0, 0
	for _, s := range rep.Samples {
		if s.OK && s.Stage == "echo" {
			echoOK++
		}
		if s.OK && s.Stage == "download" {
			dlOK++
		}
	}
	if echoOK != 5 || dlOK != 1 {
		t.Fatalf("sample stages echoOK=%d dlOK=%d", echoOK, dlOK)
	}
	if admit.echo != 5 || admit.download != 1 || admit.released != 6 {
		t.Fatalf("admit echo=%d download=%d released=%d", admit.echo, admit.download, admit.released)
	}
	if len(admit.bytes) != 6 || admit.bytes[5] != int64(2<<20) {
		t.Fatalf("admit bytes=%v", admit.bytes)
	}
	if echoes.Load() != 5 || downloads.Load() != 1 {
		t.Fatalf("node calls echo=%d download=%d", echoes.Load(), downloads.Load())
	}
	if proxy.connects.Load() != 6 {
		t.Fatalf("proxy connects=%d want 6 (all traffic proxied)", proxy.connects.Load())
	}
}

func TestQualityMeasureReportJSONFields(t *testing.T) {
	node, _, _ := t02SuccessNode(t, 60*time.Millisecond)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e := t02Engine(t, m, node.URL, 1000)
	rep := e.Measure(context.Background(), t02Measurement(Standard, 2, &t02Admit{}))
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"report_id", "slot_id", "generation", "job_id", "run_seq", "mode", "node_id",
		"profile_version", "method_version", "started_at", "finished_at", "state", "verdict", "planned",
		"attempted", "success", "skipped", "latency_ms", "download", "exits", "samples", "quality", "warnings"} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("report JSON missing %q", key)
		}
	}
	q, _ := obj["quality"].(map[string]any)
	for _, key := range []string{"score", "grade", "parts", "cap", "missing"} {
		if _, ok := q[key]; !ok {
			t.Fatalf("quality JSON missing %q", key)
		}
	}
	d, _ := obj["download"].(map[string]any)
	for _, key := range []string{"state", "bytes", "elapsed_ms", "mbps", "ip"} {
		if _, ok := d[key]; !ok {
			t.Fatalf("download JSON missing %q", key)
		}
	}
}

func TestQualityMeasureQuick(t *testing.T) {
	node, echoes, downloads := t02SuccessNode(t, 0)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e := t02Engine(t, m, node.URL, 1000)
	admit := &t02Admit{}
	rep := e.Measure(context.Background(), t02Measurement(Quick, 0, admit))
	if rep.Planned != 1 || rep.Attempted != 1 || rep.Success != 1 || rep.Skipped != 0 {
		t.Fatalf("quick counts=%d/%d/%d/%d", rep.Planned, rep.Attempted, rep.Success, rep.Skipped)
	}
	if rep.Download.State != DownloadStateDisabled || rep.Download.Bytes != 0 {
		t.Fatalf("quick download=%+v", rep.Download)
	}
	if rep.Quality.Score != nil || rep.Quality.Grade != "" {
		t.Fatalf("quick must not be rated: %+v", rep.Quality)
	}
	if admit.echo != 1 || admit.download != 0 || echoes.Load() != 1 || downloads.Load() != 0 {
		t.Fatalf("quick traffic: admit=%d/%d node=%d/%d", admit.echo, admit.download, echoes.Load(), downloads.Load())
	}
	if rep.Verdict != VerdictAllPassed {
		t.Fatalf("quick verdict=%s", rep.Verdict)
	}
}

func TestQualityMeasureDeepDownload3(t *testing.T) {
	node, _, downloads := t02SuccessNode(t, 60*time.Millisecond)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e := t02Engine(t, m, node.URL, 1000)
	rep := e.Measure(context.Background(), t02Measurement(Deep, 3, &t02Admit{}))
	if rep.State != ReportStateCompleted || rep.Success != 5 || rep.Download.State != DownloadStateOK {
		t.Fatalf("deep result=%+v", rep.Download)
	}
	if rep.Download.Bytes != 3<<20 || downloads.Load() != 1 {
		t.Fatalf("deep bytes=%d calls=%d", rep.Download.Bytes, downloads.Load())
	}
	if rep.Quality.Score == nil {
		t.Fatal("deep must score like standard")
	}
}

func TestQualityMeasureSharedDownloadClock(t *testing.T) {
	e := &Engine{maxMbps: 8e6}
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, _, err := e.readDownloadBody(context.Background(), strings.NewReader(strings.Repeat("a", 50000)), 50000, start)
			if got != 50000 || err != nil {
				t.Errorf("got=%d err=%v", got, err)
			}
		}()
	}
	wg.Wait()
	if d := e.nextRead.Sub(start); d < 99*time.Millisecond || d > 101*time.Millisecond || time.Since(start) < 99*time.Millisecond {
		t.Fatalf("combined charge %s", d)
	}
}

func TestQualityMeasureDownloadDisabled(t *testing.T) {
	node, _, downloads := t02SuccessNode(t, 0)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e := t02Engine(t, m, node.URL, 1000)
	rep := e.Measure(context.Background(), t02Measurement(Standard, 0, &t02Admit{}))
	if rep.Success != 5 {
		t.Fatalf("success=%d", rep.Success)
	}
	if rep.Download.State != DownloadStateDisabled || downloads.Load() != 0 {
		t.Fatalf("download state=%s calls=%d", rep.Download.State, downloads.Load())
	}
	if rep.Quality.Score != nil {
		t.Fatalf("download-disabled report must not be rated: %+v", rep.Quality)
	}
}

func TestQualityMeasureSourceFailures(t *testing.T) {
	old := echoTimeout
	echoTimeout = 80 * time.Millisecond
	t.Cleanup(func() { echoTimeout = old })

	cases := []struct {
		name        string
		handler     http.HandlerFunc
		wantCode    string
		wantVerdict string
	}{
		{
			name: "invalid_response",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, "<html>not json</html>")
			},
			wantCode:    CodeInvalidResponse,
			wantVerdict: VerdictSourceError,
		},
		{
			name: "wrong_node_id",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"node_id": "other", "request_id": r.URL.Query().Get("request_id"), "ip": "8.8.8.8"})
			},
			wantCode:    CodeNodeMismatch,
			wantVerdict: VerdictSourceError,
		},
		{
			name: "wrong_request_id",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"node_id": "hk", "request_id": "someone-else", "ip": "8.8.8.8"})
			},
			wantCode:    CodeRequestMismatch,
			wantVerdict: VerdictSourceError,
		},
		{
			name: "source_http_status",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
			},
			wantCode:    CodeSourceStatus,
			wantVerdict: VerdictSourceError,
		},
		{
			name: "invalid_exit_ip",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"node_id": "hk", "request_id": r.URL.Query().Get("request_id"), "ip": "127.0.0.1"})
			},
			wantCode:    CodeInvalidExitIP,
			wantVerdict: VerdictSourceError,
		},
		{
			name: "source_timeout",
			handler: func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
			},
			wantCode:    CodeSourceTimeout,
			wantVerdict: VerdictSourceError,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := httptest.NewTLSServer(tc.handler)
			defer node.Close()
			proxy := newT02Proxy(t, false)
			m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
			e := t02Engine(t, m, node.URL, 1000)
			rep := e.Measure(context.Background(), t02Measurement(Quick, 0, &t02Admit{}))
			if len(rep.Samples) != 1 || rep.Samples[0].Code != tc.wantCode {
				t.Fatalf("samples=%+v want code %s", rep.Samples, tc.wantCode)
			}
			if rep.Verdict != tc.wantVerdict {
				t.Fatalf("verdict=%s want %s", rep.Verdict, tc.wantVerdict)
			}
			if rep.Quality.Score != nil {
				t.Fatalf("must not be rated: %+v", rep.Quality)
			}
			if rep.State != ReportStateCompleted {
				t.Fatalf("state=%s", rep.State)
			}
		})
	}
}

func TestQualityMeasureDownloadFailures(t *testing.T) {
	old := downloadTimeout
	downloadTimeout = 120 * time.Millisecond
	t.Cleanup(func() { downloadTimeout = old })

	type dlCase struct {
		name     string
		write    func(w http.ResponseWriter, r *http.Request)
		want     string
		wantByte int64
	}
	cases := []dlCase{
		{
			name: "length_mismatch",
			write: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(qualityHeaderNode, "hk")
				w.Header().Set(qualityHeaderRequestID, r.URL.Query().Get("request_id"))
				w.Header().Set(qualityHeaderIP, "8.8.8.8")
				w.Header().Set("Content-Length", "1024")
				w.WriteHeader(200)
				_, _ = w.Write(make([]byte, 1024))
			},
			want: DownloadStateLengthMismatch,
		},
		{
			name: "encoding",
			write: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(qualityHeaderNode, "hk")
				w.Header().Set(qualityHeaderRequestID, r.URL.Query().Get("request_id"))
				w.Header().Set(qualityHeaderIP, "8.8.8.8")
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Length", strconv.Itoa(2<<20))
				w.WriteHeader(200)
				_, _ = w.Write([]byte("small"))
			},
			want: DownloadStateEncoding,
		},
		{
			name: "request_mismatch",
			write: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(qualityHeaderNode, "hk")
				w.Header().Set(qualityHeaderRequestID, "wrong")
				w.Header().Set(qualityHeaderIP, "8.8.8.8")
				w.Header().Set("Content-Length", strconv.Itoa(2<<20))
				w.WriteHeader(200)
			},
			want: CodeRequestMismatch,
		},
		{
			name: "node_mismatch",
			write: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(qualityHeaderNode, "other")
				w.Header().Set(qualityHeaderRequestID, r.URL.Query().Get("request_id"))
				w.Header().Set(qualityHeaderIP, "8.8.8.8")
				w.Header().Set("Content-Length", strconv.Itoa(2<<20))
				w.WriteHeader(200)
			},
			want: CodeNodeMismatch,
		},
		{
			name: "invalid_exit_ip",
			write: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(qualityHeaderNode, "hk")
				w.Header().Set(qualityHeaderRequestID, r.URL.Query().Get("request_id"))
				w.Header().Set(qualityHeaderIP, "10.0.0.1")
				w.Header().Set("Content-Length", strconv.Itoa(2<<20))
				w.WriteHeader(200)
			},
			want: CodeInvalidExitIP,
		},
		{
			name: "redirect",
			write: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "http://127.0.0.1:1/never", http.StatusFound)
			},
			want: CodeRedirect,
		},
		{
			name: "short_body",
			write: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(qualityHeaderNode, "hk")
				w.Header().Set(qualityHeaderRequestID, r.URL.Query().Get("request_id"))
				w.Header().Set(qualityHeaderIP, "8.8.8.8")
				w.Header().Set("Content-Length", strconv.Itoa(2<<20))
				w.WriteHeader(200)
				_, _ = w.Write(make([]byte, 1<<20))
			},
			want:     DownloadStateShortBody,
			wantByte: 1 << 20,
		},
		{
			name: "timeout",
			write: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(qualityHeaderNode, "hk")
				w.Header().Set(qualityHeaderRequestID, r.URL.Query().Get("request_id"))
				w.Header().Set(qualityHeaderIP, "8.8.8.8")
				w.Header().Set("Content-Length", strconv.Itoa(2<<20))
				w.WriteHeader(200)
				_, _ = w.Write(make([]byte, 4096))
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-r.Context().Done()
			},
			want: DownloadStateTimeout,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var echoes atomic.Int64
			node := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/echo" {
					echoes.Add(1)
					t02EchoOK(w, r, "hk", "8.8.8.8")
					return
				}
				tc.write(w, r)
			}))
			defer node.Close()
			proxy := newT02Proxy(t, false)
			m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
			e := t02Engine(t, m, node.URL, 1000)
			rep := e.Measure(context.Background(), t02Measurement(Standard, 2, &t02Admit{}))
			if rep.Download.State != tc.want {
				t.Fatalf("download state=%s want %s (bytes=%d)", rep.Download.State, tc.want, rep.Download.Bytes)
			}
			if tc.wantByte != 0 && rep.Download.Bytes != tc.wantByte {
				t.Fatalf("download got=%d want %d", rep.Download.Bytes, tc.wantByte)
			}
			if rep.Quality.Score != nil {
				t.Fatalf("failed download must not be rated: %+v", rep.Quality)
			}
			if rep.Success != 5 {
				t.Fatalf("echo success=%d", rep.Success)
			}
		})
	}
}

func TestQualityMeasureLocalLimit(t *testing.T) {
	node, _, _ := t02SuccessNode(t, 0)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e := t02Engine(t, m, node.URL, 50) // 50 Mbps local cap -> 2 MiB needs ~0.34s
	rep := e.Measure(context.Background(), t02Measurement(Standard, 2, &t02Admit{}))
	if rep.Download.State != DownloadStateLimited {
		t.Fatalf("state=%s bytes=%d elapsed=%v", rep.Download.State, rep.Download.Bytes, rep.Download.ElapsedMS)
	}
	if rep.Download.Mbps == nil || rep.Download.Bytes != 2<<20 {
		t.Fatalf("limited lower bound lost: %+v", rep.Download)
	}
	if rep.Quality.Score != nil {
		t.Fatal("limited download must not be speed-scored")
	}
	found := false
	for _, w := range rep.Warnings {
		if w == "download_limited" {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings=%v", rep.Warnings)
	}
}

func TestQualityMeasureCancelAndAdmit(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		node, echoes, _ := t02SuccessNode(t, 0)
		proxy := newT02Proxy(t, false)
		m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
		e := t02Engine(t, m, node.URL, 1000)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		admit := &t02Admit{cancelAt: 4, cancel: cancel}
		before := m.Snapshot().Revision
		rep := e.Measure(ctx, t02Measurement(Standard, 2, admit))
		if rep.State != ReportStateCanceled {
			t.Fatalf("state=%s", rep.State)
		}
		if rep.Attempted != 4 || rep.Success != 3 || rep.Skipped != 1 {
			t.Fatalf("counts=%d/%d/%d", rep.Attempted, rep.Success, rep.Skipped)
		}
		if rep.Verdict != VerdictInconclusive || rep.Quality.Score != nil {
			t.Fatalf("verdict=%s quality=%+v", rep.Verdict, rep.Quality)
		}
		if echoes.Load() != 3 {
			t.Fatalf("echoes=%d want 3", echoes.Load())
		}
		if admit.released != 4 {
			t.Fatalf("released=%d want 4", admit.released)
		}
		if m.Snapshot().Revision != before {
			t.Fatal("cancellation touched config")
		}
		if m.Status("acct").State == "unavailable" {
			t.Fatal("caller cancellation marked the proxy unavailable")
		}
	})
	t.Run("admit_denied", func(t *testing.T) {
		node, echoes, _ := t02SuccessNode(t, 0)
		proxy := newT02Proxy(t, false)
		m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
		e := t02Engine(t, m, node.URL, 1000)
		admit := &t02Admit{denyAt: 3}
		rep := e.Measure(context.Background(), t02Measurement(Standard, 2, admit))
		if rep.State != ReportStateSkipped {
			t.Fatalf("state=%s", rep.State)
		}
		if rep.Attempted != 2 || rep.Success != 2 || rep.Skipped != 3 {
			t.Fatalf("counts=%d/%d/%d", rep.Attempted, rep.Success, rep.Skipped)
		}
		if echoes.Load() != 2 {
			t.Fatalf("echoes=%d want 2", echoes.Load())
		}
		if rep.Quality.Score != nil {
			t.Fatal("partial run must not be rated")
		}
	})
}

func TestQualityMeasureStaleGeneration(t *testing.T) {
	node, echoes, _ := t02SuccessNode(t, 0)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e := t02Engine(t, m, node.URL, 1000)
	admit := &t02Admit{}
	admit.onCall = func(call int) {
		if call != 2 {
			return
		}
		s := m.Snapshot()
		_, _ = m.Update(s.Revision, func(c *egress.Config) error {
			x := c.Slots["slot-1"]
			x.Enabled = false
			c.Slots[x.ID] = x
			return nil
		})
	}
	rep := e.Measure(context.Background(), t02Measurement(Standard, 2, admit))
	if rep.State != ReportStateStale {
		t.Fatalf("state=%s", rep.State)
	}
	if rep.Attempted != 1 || rep.Success != 1 {
		t.Fatalf("attempted=%d success=%d", rep.Attempted, rep.Success)
	}
	if echoes.Load() != 1 {
		t.Fatalf("echoes=%d want 1 after disable", echoes.Load())
	}
	hasCode := false
	for _, w := range rep.Warnings {
		if w == egress.QualitySlotDisabled || w == egress.QualityGenerationMismatch {
			hasCode = true
		}
	}
	if !hasCode {
		t.Fatalf("warnings=%v", rep.Warnings)
	}
	if rep.Quality.Score != nil {
		t.Fatal("stale report must not be rated")
	}
}

func TestQualityMeasureNoSideEffects(t *testing.T) {
	node, _, _ := t02SuccessNode(t, 0)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e := t02Engine(t, m, node.URL, 1000)
	before, _ := json.Marshal(m.Snapshot())
	statusBefore := m.Status("acct")
	_ = e.Measure(context.Background(), t02Measurement(Standard, 0, &t02Admit{}))
	after, _ := json.Marshal(m.Snapshot())
	if string(before) != string(after) {
		t.Fatalf("snapshot changed:\n%s\n%s", before, after)
	}
	if m.Status("acct") != statusBefore || m.Status("acct").State != "ready" {
		t.Fatalf("status changed: %+v", m.Status("acct"))
	}
	if m.InUse("slot-1") {
		t.Fatal("quality measurement leaked an egress handle")
	}
	if got := m.QualityCheck("slot-1", 1); got != "" {
		t.Fatalf("slot became unavailable after measure: %s", got)
	}
	if m.Available("acct") != true {
		t.Fatal("account availability changed")
	}
}

func TestQualityMeasureProtocols(t *testing.T) {
	for _, scheme := range []string{"http", "https", "socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			node, echoes, downloads := t02SuccessNode(t, 60*time.Millisecond)
			certs := []*x509.Certificate{node.Certificate()}
			var slot egress.Slot
			var proxyConnects *atomic.Int64
			switch scheme {
			case "http", "https":
				p := newT02Proxy(t, scheme == "https")
				if scheme == "https" {
					certs = append(certs, p.srv.Certificate())
				}
				slot = t02SlotFromURL(t, p.srv.URL)
				proxyConnects = &p.connects
			default:
				s := newT02Socks(t)
				slot = egress.Slot{ID: "slot-1", Name: "quality-fixture", Enabled: true, Scheme: scheme,
					Host: "127.0.0.1", Port: s.ln.Addr().(*net.TCPAddr).Port}
			}
			m := t02Manager(t, slot, certs...)
			e := t02Engine(t, m, node.URL, 1000)
			rep := e.Measure(context.Background(), t02Measurement(Standard, 2, &t02Admit{}))
			if rep.State != ReportStateCompleted || rep.Success != 5 || rep.Download.State != DownloadStateOK {
				t.Fatalf("protocol %s failed: state=%s success=%d download=%s", scheme, rep.State, rep.Success, rep.Download.State)
			}
			if echoes.Load() != 5 || downloads.Load() != 1 {
				t.Fatalf("protocol %s node calls echo=%d dl=%d", scheme, echoes.Load(), downloads.Load())
			}
			if proxyConnects != nil && proxyConnects.Load() != 6 {
				t.Fatalf("protocol %s proxy connects=%d want 6", scheme, proxyConnects.Load())
			}
		})
	}
}

func TestQualityMeasureEngineValidation(t *testing.T) {
	node, _, _ := t02SuccessNode(t, 0)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())

	if _, err := NewEngine(nil, EngineConfig{}); err == nil {
		t.Fatal("nil manager accepted")
	}
	if _, err := NewEngine(m, EngineConfig{MaxMbps: -1}); err == nil {
		t.Fatal("negative max mbps accepted")
	}
	base := NodeConfig{ID: "hk", Region: "HK", Origin: node.URL, TokenFile: t02TokenFile(t, "tok")}
	for name, n := range map[string]NodeConfig{
		"http origin":   {ID: "n1", Origin: "http://example.invalid", TokenFile: base.TokenFile},
		"path origin":   {ID: "n1", Origin: node.URL + "/path", TokenFile: base.TokenFile},
		"empty id":      {ID: "", Origin: node.URL, TokenFile: base.TokenFile},
		"missing token": {ID: "n1", Origin: node.URL, TokenFile: ""},
	} {
		if _, err := NewEngine(m, EngineConfig{Nodes: []NodeConfig{n}}); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if _, err := NewEngine(m, EngineConfig{Nodes: []NodeConfig{base, base}}); err == nil {
		t.Fatal("duplicate node accepted")
	}
	if _, err := NewEngine(m, EngineConfig{Nodes: []NodeConfig{base}, CityDB: filepath.Join(t.TempDir(), "nope.mmdb")}); err == nil {
		t.Fatal("missing configured mmdb accepted")
	}
	e, err := NewEngine(m, EngineConfig{Nodes: []NodeConfig{base}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if got := e.GeoStatus(); got["city"] || got["asn"] || got["isp"] {
		t.Fatalf("geo status=%v", got)
	}
}

func TestQualityMeasureProxyFailureF0(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	m := t02Manager(t, egress.Slot{ID: "slot-1", Name: "dead", Enabled: true, Scheme: "http", Host: "127.0.0.1", Port: port})
	e := t02Engine(t, m, "https://127.0.0.1:1", 1000)
	rep := e.Measure(context.Background(), t02Measurement(Standard, 2, &t02Admit{}))
	if rep.Success != 0 || rep.Attempted != 5 || rep.Verdict != VerdictNonePassed {
		t.Fatalf("verdict=%s success=%d attempted=%d", rep.Verdict, rep.Success, rep.Attempted)
	}
	if rep.Quality.Score == nil || *rep.Quality.Score != 0 || rep.Quality.Grade != "F" {
		t.Fatalf("F0=%+v", rep.Quality)
	}
	for _, s := range rep.Samples {
		if s.Stage == "echo" && s.Code != "proxy_connect_failed" {
			t.Fatalf("sample code=%s", s.Code)
		}
	}
}

func TestQualityMeasureNodeMissing(t *testing.T) {
	node, _, _ := t02SuccessNode(t, 0)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e := t02Engine(t, m, node.URL, 1000)
	mm := t02Measurement(Quick, 0, &t02Admit{})
	mm.NodeID = "missing-node"
	rep := e.Measure(context.Background(), mm)
	if rep.State != ReportStateError {
		t.Fatalf("state=%s", rep.State)
	}
	if rep.Planned != 0 || rep.Attempted != 0 {
		t.Fatalf("counts changed: %+v", rep)
	}
}
