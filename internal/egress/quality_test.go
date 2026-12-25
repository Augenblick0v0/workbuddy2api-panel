package egress_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
)

// qualityProxy is a minimal HTTP CONNECT tunnel used only by these tests.
type qualityProxy struct {
	server  *httptest.Server
	connect atomic.Int64
	conns   sync.Map
}

func newQualityProxy(t *testing.T, secure bool) *qualityProxy {
	t.Helper()
	p := &qualityProxy{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "connect required", http.StatusMethodNotAllowed)
			return
		}
		p.connect.Add(1)
		dst, err := net.DialTimeout("tcp", r.Host, 3*time.Second)
		if err != nil {
			http.Error(w, "dial failed", http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			dst.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		client, rw, err := hj.Hijack()
		if err != nil {
			dst.Close()
			return
		}
		p.conns.Store(client, true)
		if _, err = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err == nil {
			_ = rw.Flush()
		}
		go func() { _, _ = io.Copy(dst, client); dst.Close() }()
		go func() { _, _ = io.Copy(client, dst); client.Close() }()
	})
	if secure {
		p.server = httptest.NewTLSServer(h)
	} else {
		p.server = httptest.NewServer(h)
	}
	t.Cleanup(func() {
		p.server.Close()
		p.conns.Range(func(k, _ any) bool { k.(net.Conn).Close(); return true })
	})
	return p
}

func newQualityRoots(certs ...*x509.Certificate) *x509.CertPool {
	roots := x509.NewCertPool()
	for _, c := range certs {
		roots.AddCert(c)
	}
	return roots
}

func qualityBaseTransport(roots *x509.CertPool) *http.Transport {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = &tls.Config{RootCAs: roots}
	return base
}

type qualityNode struct {
	server  *httptest.Server
	mu      sync.Mutex
	remotes map[string]int
	calls   atomic.Int64
	lastReq http.Header
	lastQ   string
}

func newQualityNode(t *testing.T) *qualityNode {
	t.Helper()
	n := &qualityNode{remotes: map[string]int{}}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.calls.Add(1)
		n.mu.Lock()
		n.remotes[r.RemoteAddr]++
		n.lastReq = r.Header.Clone()
		n.lastQ = r.URL.RawQuery
		n.mu.Unlock()
		rid := r.URL.Query().Get("request_id")
		switch {
		case r.URL.Path == "/v1/echo":
			_ = json.NewEncoder(w).Encode(map[string]string{"node_id": "hk", "request_id": rid, "ip": "8.8.8.8"})
		case r.URL.Path == "/v1/download/2":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", "16")
			_, _ = w.Write(make([]byte, 16))
		case r.URL.Path == "/v1/download/3":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", "16")
			_, _ = w.Write(make([]byte, 16))
		default:
			http.NotFound(w, r)
		}
	})
	n.server = httptest.NewTLSServer(h)
	t.Cleanup(n.server.Close)
	return n
}

func (n *qualityNode) distinctRemotes() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.remotes)
}

func TestQualityTransportProtocols(t *testing.T) {
	node := newQualityNode(t)
	for _, scheme := range []string{"http", "https", "socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			var roots = newQualityRoots(node.server.Certificate())
			var proxyAddr string
			var connects *atomic.Int64
			var socks *socksFixture
			switch scheme {
			case "http", "https":
				p := newQualityProxy(t, scheme == "https")
				proxyAddr = p.server.URL
				connects = &p.connect
				if scheme == "https" {
					roots.AddCert(p.server.Certificate())
				}
			default:
				socks = newSocksFixture(t, node.server.Listener.Addr().String(), "")
				proxyAddr = scheme + "://" + socks.listener.Addr().String()
			}
			slot := slotFor(t, proxyAddr)
			m := managerWithSlot(t, slot, egress.Options{BaseTransport: qualityBaseTransport(roots), AllowedCIDRs: []string{"127.0.0.0/8"}})
			before := node.calls.Load()
			resp, err := m.QualityRoundTrip(context.Background(), egress.QualityCall{
				SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: node.server.URL},
				Op: egress.QualityEcho, RequestID: "quality-echo-1", Token: "synthetic-token",
			})
			if err != nil {
				t.Fatalf("echo via %s: %v", scheme, err)
			}
			if !m.InUse("slot-1") {
				t.Error("quality response must count towards deletion guard")
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if m.InUse("slot-1") {
				t.Error("quality response still active after close")
			}
			if resp.StatusCode != 200 || !strings.Contains(string(body), "quality-echo-1") {
				t.Fatalf("echo response wrong: %d %q", resp.StatusCode, body)
			}
			if got := node.calls.Load() - before; got != 1 {
				t.Fatalf("node calls=%d want 1", got)
			}
			node.mu.Lock()
			auth := node.lastReq.Get("Authorization")
			proxyAuth := node.lastReq.Get("Proxy-Authorization")
			rawQ := node.lastQ
			node.mu.Unlock()
			if auth != "Bearer synthetic-token" || proxyAuth != "" {
				t.Fatalf("auth header wrong: %q proxy=%q", auth, proxyAuth)
			}
			if !strings.Contains(rawQ, "request_id=quality-echo-1") {
				t.Fatalf("request id not sent: %q", rawQ)
			}
			// Download through the same protocol path, proving /v1/download/{mib}.
			dl, err := m.QualityRoundTrip(context.Background(), egress.QualityCall{
				SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: node.server.URL},
				Op: egress.QualityDownload, DownloadMiB: 2, RequestID: "quality-dl-1", Token: "synthetic-token",
			})
			if err != nil {
				t.Fatalf("download via %s: %v", scheme, err)
			}
			b, _ := io.ReadAll(dl.Body)
			dl.Body.Close()
			if len(b) != 16 {
				t.Fatalf("download len=%d", len(b))
			}
			if connects != nil && connects.Load() != 2 {
				t.Fatalf("proxy connects=%d want 2", connects.Load())
			}
			if socks != nil {
				select {
				case <-socks.seen:
				default:
				}
			}
		})
	}
}

func TestQualityTransportColdConnectionPerCall(t *testing.T) {
	node := newQualityNode(t)
	roots := newQualityRoots(node.server.Certificate())
	p := newQualityProxy(t, false)
	slot := slotFor(t, p.server.URL)
	m := managerWithSlot(t, slot, egress.Options{BaseTransport: qualityBaseTransport(roots), AllowedCIDRs: []string{"127.0.0.0/8"}})
	for i := 0; i < 3; i++ {
		resp, err := m.QualityRoundTrip(context.Background(), egress.QualityCall{
			SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: node.server.URL},
			Op: egress.QualityEcho, RequestID: fmt.Sprintf("cold-%d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	if n := node.distinctRemotes(); n != 3 {
		t.Fatalf("distinct TLS connections=%d want 3 (keep-alive reused)", n)
	}
	if p.connect.Load() != 3 {
		t.Fatalf("proxy connects=%d want 3", p.connect.Load())
	}
}

func TestQualityTransportNoRedirect(t *testing.T) {
	var other atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { other.Add(1) }))
	defer target.Close()
	node := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer node.Close()
	roots := newQualityRoots(node.Certificate())
	p := newQualityProxy(t, false)
	m := managerWithSlot(t, slotFor(t, p.server.URL), egress.Options{BaseTransport: qualityBaseTransport(roots), AllowedCIDRs: []string{"127.0.0.0/8"}})
	resp, err := m.QualityRoundTrip(context.Background(), egress.QualityCall{
		SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: node.URL},
		Op: egress.QualityEcho, RequestID: "redirect-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if other.Load() != 0 {
		t.Fatal("quality transport followed a redirect")
	}
}

func TestQualityTransportCIDRAndEmptySlot(t *testing.T) {
	node := newQualityNode(t)
	var direct atomic.Int64
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { direct.Add(1) }))
	defer directSrv.Close()
	p := newQualityProxy(t, false)
	base := qualityBaseTransport(newQualityRoots(node.server.Certificate()))

	// No allowed CIDR: the loopback proxy address is rejected before any dial.
	m := managerWithSlot(t, slotFor(t, p.server.URL), egress.Options{BaseTransport: base})
	_, err := m.QualityRoundTrip(context.Background(), egress.QualityCall{
		SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: node.server.URL},
		Op: egress.QualityEcho, RequestID: "cidr-1",
	})
	var qe *egress.QualityError
	if !errors.As(err, &qe) || qe.Code != "proxy_connect_failed" {
		t.Fatalf("cidr blocked err=%v", err)
	}
	if p.connect.Load() != 0 {
		t.Fatal("proxy contacted despite CIDR denial")
	}

	// An empty slot means direct in egress. Quality must reject it and never
	// fall back to a direct connection to the node.
	m2 := managerWithSlot(t, slotFor(t, p.server.URL), egress.Options{BaseTransport: base, AllowedCIDRs: []string{"127.0.0.0/8"}})
	_, err = m2.QualityRoundTrip(context.Background(), egress.QualityCall{
		SlotID: "", Generation: 0, Node: egress.QualityTarget{NodeID: "hk", Origin: node.server.URL},
		Op: egress.QualityEcho, RequestID: "empty-1",
	})
	if !errors.As(err, &qe) || qe.Code != egress.QualitySlotRequired {
		t.Fatalf("empty slot err=%v", err)
	}
	if direct.Load() != 0 || node.calls.Load() != 0 {
		t.Fatal("empty slot reached network")
	}
}

func TestQualityTransportAdmissionAndStale(t *testing.T) {
	node := newQualityNode(t)
	roots := newQualityRoots(node.server.Certificate())
	p := newQualityProxy(t, false)
	m := managerWithSlot(t, slotFor(t, p.server.URL), egress.Options{BaseTransport: qualityBaseTransport(roots), AllowedCIDRs: []string{"127.0.0.0/8"}})

	if got := m.QualityCheck("slot-1", 1); got != "" {
		t.Fatalf("fresh slot rejected: %s", got)
	}
	if got := m.QualityCheck("", 0); got != egress.QualitySlotRequired {
		t.Fatalf("empty=%s", got)
	}
	if got := m.QualityCheck("slot-9", 1); got != egress.QualitySlotMissing {
		t.Fatalf("missing=%s", got)
	}
	if got := m.QualityCheck("slot-1", 2); got != egress.QualityGenerationMismatch {
		t.Fatalf("generation=%s", got)
	}
	before := m.Snapshot()
	if got := m.QualityCheck("slot-1", 1); got != "" {
		t.Fatalf("check changed state: %s", got)
	}
	after := m.Snapshot()
	if after.Revision != before.Revision || len(after.ProbeResults) != len(before.ProbeResults) || after.Slots["slot-1"] != before.Slots["slot-1"] {
		t.Fatal("QualityCheck had a side effect")
	}

	// Stale generation is rejected before any dial.
	oldCalls := node.calls.Load()
	_, err := m.QualityRoundTrip(context.Background(), egress.QualityCall{
		SlotID: "slot-1", Generation: 9, Node: egress.QualityTarget{NodeID: "hk", Origin: node.server.URL},
		Op: egress.QualityEcho, RequestID: "stale-1",
	})
	var qe *egress.QualityError
	if !errors.As(err, &qe) || qe.Code != egress.QualityGenerationMismatch {
		t.Fatalf("stale err=%v", err)
	}
	if node.calls.Load() != oldCalls || p.connect.Load() != 0 {
		t.Fatal("stale generation reached network")
	}

	// Disable: admission must stop new work, and the old generation is dead.
	s := m.Snapshot()
	if _, e := m.Update(s.Revision, func(c *egress.Config) error {
		x := c.Slots["slot-1"]
		x.Enabled = false
		c.Slots[x.ID] = x
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if got := m.QualityCheck("slot-1", 1); got == "" {
		t.Fatal("disabled slot allowed")
	}
	if got := m.QualityCheck("slot-1", 2); got == "" {
		t.Fatal("disabled slot allowed after generation bump")
	}

	// Re-enable to get a fresh generation and block it via WAF.
	s = m.Snapshot()
	if _, e := m.Update(s.Revision, func(c *egress.Config) error {
		x := c.Slots["slot-1"]
		x.Enabled = true
		c.Slots[x.ID] = x
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	cur := m.Snapshot().Slots["slot-1"].TransportGeneration
	m.BlockWAF(fmt.Sprintf("slot-1:%d", cur), time.Now().Add(time.Minute))
	if got := m.QualityCheck("slot-1", cur); got != egress.QualitySlotWAFBlocked {
		t.Fatalf("waf=%s", got)
	}
}

func TestQualityTransportUnavailableCode(t *testing.T) {
	// A dead proxy makes the ordinary business path mark the slot unavailable;
	// QualityCheck must report that state without clearing it.
	m := managerWithSlot(t, egress.Slot{ID: "slot-1", Enabled: true, Scheme: "http", Host: "127.0.0.1", Port: 1, TransportGeneration: 1}, egress.Options{AllowedCIDRs: []string{"127.0.0.0/8"}})
	h, err := m.ResolveAccount("account")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	req, _ := http.NewRequestWithContext(egress.WithRoute(context.Background(), h), http.MethodGet, "http://upstream.invalid/", nil)
	_, _ = (&http.Client{Transport: m}).Do(req)
	if st := m.Status("account").State; st != "unavailable" {
		t.Fatalf("state=%s", st)
	}
	if got := m.QualityCheck("slot-1", 1); got != egress.QualitySlotUnavailable {
		t.Fatalf("unavailable=%s", got)
	}
}

func TestQualityTransportProxyAuthRejected(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(fmt.Sprintf("tls=%v", secure), func(t *testing.T) {
			node := newQualityNode(t)
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusProxyAuthRequired) })
			var proxy *httptest.Server
			if secure {
				proxy = httptest.NewTLSServer(h)
			} else {
				proxy = httptest.NewServer(h)
			}
			defer proxy.Close()
			certs := []*x509.Certificate{node.server.Certificate()}
			if secure {
				certs = append(certs, proxy.Certificate())
			}
			m := managerWithSlot(t, slotFor(t, proxy.URL), egress.Options{BaseTransport: qualityBaseTransport(newQualityRoots(certs...)), AllowedCIDRs: []string{"127.0.0.0/8"}})
			_, err := m.QualityRoundTrip(context.Background(), egress.QualityCall{
				SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: node.server.URL},
				Op: egress.QualityEcho, RequestID: "auth-1",
			})
			want := "proxy_auth_failed"
			var qe *egress.QualityError
			if !errors.As(err, &qe) || qe.Code != want {
				t.Fatalf("proxy auth err=%v want %s", err, want)
			}
		})
	}
}

func TestQualityTransportCancelKeepsProxyHealthy(t *testing.T) {
	t.Run("http", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var mu sync.Mutex
		var conn net.Conn
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			c, _, err := hj.Hijack()
			if err != nil {
				return
			}
			mu.Lock()
			conn = c
			mu.Unlock()
			started <- struct{}{}
			<-release
			c.Close()
		}))
		defer func() { close(release); srv.Close() }()
		m := managerWithSlot(t, slotFor(t, srv.URL), egress.Options{AllowedCIDRs: []string{"127.0.0.0/8"}})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := m.QualityRoundTrip(ctx, egress.QualityCall{
				SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: "https://192.0.2.1"},
				Op: egress.QualityEcho, RequestID: "cancel-1",
			})
			done <- err
		}()
		<-started
		cancel()
		select {
		case err := <-done:
			var qe *egress.QualityError
			if !errors.As(err, &qe) || qe.Code != "canceled" {
				t.Fatalf("cancel err=%v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("canceled quality call hung")
		}
		if st := m.Status("account").State; st != "ready" {
			t.Fatalf("canceled measurement changed slot state: %s", st)
		}
		mu.Lock()
		if conn != nil {
			conn.Close()
		}
		mu.Unlock()
	})
	t.Run("socks5", func(t *testing.T) {
		f := newSocksFixture(t, "", "stall")
		m := managerWithSlot(t, slotFor(t, "socks5://"+f.listener.Addr().String()), egress.Options{AllowedCIDRs: []string{"127.0.0.0/8"}})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := m.QualityRoundTrip(ctx, egress.QualityCall{
				SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: "https://192.0.2.1"},
				Op: egress.QualityEcho, RequestID: "cancel-socks-1",
			})
			done <- err
		}()
		<-f.started
		cancel()
		select {
		case err := <-done:
			var qe *egress.QualityError
			if !errors.As(err, &qe) || qe.Code != "canceled" {
				t.Fatalf("socks cancel err=%v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("canceled SOCKS quality call hung")
		}
		select {
		case <-f.closed:
		case <-time.After(2 * time.Second):
			t.Fatal("canceled SOCKS handshake leaked a socket")
		}
	})
	t.Run("timeout", func(t *testing.T) {
		block := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hj, ok := w.(http.Hijacker); ok {
				c, _, err := hj.Hijack()
				if err == nil {
					<-block
					c.Close()
				}
			}
		}))
		defer func() { close(block); srv.Close() }()
		m := managerWithSlot(t, slotFor(t, srv.URL), egress.Options{AllowedCIDRs: []string{"127.0.0.0/8"}})
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := m.QualityRoundTrip(ctx, egress.QualityCall{
			SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: "https://192.0.2.1"},
			Op: egress.QualityEcho, RequestID: "timeout-1",
		})
		var qe *egress.QualityError
		if !errors.As(err, &qe) || qe.Code != "timeout" {
			t.Fatalf("timeout err=%v", err)
		}
	})
}

func TestQualityTransportInvalidRequest(t *testing.T) {
	m := managerWithSlot(t, egress.Slot{ID: "slot-1", Enabled: true, Scheme: "http", Host: "127.0.0.1", Port: 1, TransportGeneration: 1}, egress.Options{AllowedCIDRs: []string{"127.0.0.0/8"}})
	cases := []struct {
		name string
		call egress.QualityCall
		code string
	}{
		{"bad origin", egress.QualityCall{SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: "http://example.invalid"}, Op: egress.QualityEcho, RequestID: "x"}, "quality_invalid_target"},
		{"path origin", egress.QualityCall{SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: "https://example.invalid/x"}, Op: egress.QualityEcho, RequestID: "x"}, "quality_invalid_target"},
		{"bad request id", egress.QualityCall{SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: "https://example.invalid"}, Op: egress.QualityEcho, RequestID: "bad id!"}, "quality_invalid_request"},
		{"bad mib", egress.QualityCall{SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: "https://example.invalid"}, Op: egress.QualityDownload, DownloadMiB: 1, RequestID: "x"}, "quality_invalid_request"},
		{"bad op", egress.QualityCall{SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: "https://example.invalid"}, Op: "other", RequestID: "x"}, "quality_invalid_request"},
		{"crlf token", egress.QualityCall{SlotID: "slot-1", Generation: 1, Node: egress.QualityTarget{NodeID: "hk", Origin: "https://example.invalid"}, Op: egress.QualityEcho, RequestID: "x", Token: "a\r\nb"}, "quality_invalid_request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.QualityRoundTrip(context.Background(), tc.call)
			var qe *egress.QualityError
			if !errors.As(err, &qe) || qe.Code != tc.code {
				t.Fatalf("got %v want %s", err, tc.code)
			}
		})
	}
}
