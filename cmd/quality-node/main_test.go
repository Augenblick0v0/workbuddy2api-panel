package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/qualityreceipt"
)

func newTestNode(t *testing.T, mutate func(*nodeConfig)) (*httptest.Server, *nodeServer) {
	t.Helper()
	cfg := nodeConfig{
		NodeID:        "hk",
		Region:        "HK",
		MaxConcurrent: 4,
		DownloadMiB:   []int{2, 3},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	ns, err := newNodeServer(cfg, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(ns)
	t.Cleanup(srv.Close)
	return srv, ns
}

func nodeGet(t *testing.T, url, token string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, body
}

func TestQualityNodePrivateReceipt(t *testing.T) {
	_, off := newTestNode(t, nil)
	if off.receipts != nil {
		t.Fatal("receipts should default to off")
	}
	_, ns := newTestNode(t, func(c *nodeConfig) { c.EmitReceipts = true })
	var out bytes.Buffer
	ns.receipts.SetOutput(&out)
	req := httptest.NewRequest("GET", "/v1/echo?request_id=fixture-private", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("Authorization", "Bearer synthetic-token")
	w := httptest.NewRecorder()
	ns.ServeHTTP(w, req)
	got := out.String()
	if w.Code != 200 || !strings.Contains(got, `node="hk" receipt=`+qualityreceipt.ID("fixture-private", "203.0.113.9")+" stage=echo bytes=") {
		t.Fatal("missing correlation")
	}
	for _, v := range []string{"fixture-private", "203.0.113.9", "synthetic-token", "/v1/", "request_id"} {
		if strings.Contains(got, v) {
			t.Fatal("raw request data in log")
		}
	}
}

func TestQualityNodeEcho(t *testing.T) {
	srv, _ := newTestNode(t, nil)
	resp, body := nodeGet(t, srv.URL+"/v1/echo?request_id=abc-123_ok", "synthetic-token")
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if len(body) > 4096 {
		t.Fatalf("echo body too large: %d", len(body))
	}
	var got struct {
		NodeID    string `json:"node_id"`
		RequestID string `json:"request_id"`
		IP        string `json:"ip"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.NodeID != "hk" || got.RequestID != "abc-123_ok" || got.IP == "" {
		t.Fatalf("echo=%+v", got)
	}
	if got.IP == "8.8.8.8" {
		t.Fatal("echo trusted X-Forwarded-For")
	}
	if strings.Contains(got.IP, ":") && !strings.Contains(got.IP, ".") {
		t.Fatalf("unexpected loopback form: %s", got.IP)
	}

	// X-Forwarded-For must not influence the observed peer address.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/echo?request_id=spoof-1", nil)
	req.Header.Set("Authorization", "Bearer synthetic-token")
	req.Header.Set("X-Forwarded-For", "8.8.8.8")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var spoof struct {
		IP string `json:"ip"`
	}
	_ = json.NewDecoder(r2.Body).Decode(&spoof)
	r2.Body.Close()
	if spoof.IP == "8.8.8.8" || spoof.IP != got.IP {
		t.Fatalf("XFF was trusted: %+v", spoof)
	}

	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("cache/type headers missing: %v", resp.Header)
	}
}

func TestQualityNodeAuthAndRouting(t *testing.T) {
	srv, _ := newTestNode(t, nil)
	cases := []struct {
		method, path, token string
		want                int
	}{
		{http.MethodGet, "/v1/echo?request_id=ok-1", "", 401},
		{http.MethodGet, "/v1/echo?request_id=ok-1", "wrong", 401},
		{http.MethodPost, "/v1/echo?request_id=ok-1", "synthetic-token", 405},
		{http.MethodGet, "/v1/echo", "synthetic-token", 400},
		{http.MethodGet, "/v1/echo?request_id=bad%20id", "synthetic-token", 400},
		{http.MethodGet, "/v1/nope?request_id=ok-1", "synthetic-token", 404},
		{http.MethodGet, "/v1/download/1?request_id=ok-1", "synthetic-token", 404},
		{http.MethodGet, "/v1/download/4?request_id=ok-1", "synthetic-token", 404},
		{http.MethodGet, "/v1/download/2/x?request_id=ok-1", "synthetic-token", 404},
	}
	for _, tc := range cases {
		req, _ := http.NewRequest(tc.method, srv.URL+tc.path, nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%s %s token=%q status=%d want %d", tc.method, tc.path, tc.token, resp.StatusCode, tc.want)
		}
	}
}

func TestQualityNodeDownload(t *testing.T) {
	srv, _ := newTestNode(t, nil)
	resp, body := nodeGet(t, srv.URL+"/v1/download/2?request_id=dl-1", "synthetic-token")
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if resp.ContentLength != 2<<20 || int64(len(body)) != 2<<20 {
		t.Fatalf("length header=%d body=%d", resp.ContentLength, len(body))
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" && ce != "identity" {
		t.Fatalf("content-encoding=%q", ce)
	}
	if resp.Header.Get(headerNode) != "hk" || resp.Header.Get(headerRequestID) != "dl-1" || resp.Header.Get(headerObserved) == "" {
		t.Fatalf("correlation headers=%v", resp.Header)
	}
	diff := 0
	for i := 1; i < len(body); i++ {
		if body[i] != body[0] {
			diff++
			break
		}
	}
	if diff == 0 {
		t.Fatal("download body is constant")
	}
	if resp.Header.Get(headerMaxMbps) != "" {
		t.Fatal("unthrottled download reported a max-mbps cap")
	}
}

func TestQualityNodeDownloadConfig(t *testing.T) {
	srv, _ := newTestNode(t, func(c *nodeConfig) { c.DownloadMiB = []int{2} })
	resp, _ := nodeGet(t, srv.URL+"/v1/download/3?request_id=dl-2", "synthetic-token")
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("disabled size status=%d", resp.StatusCode)
	}
}

func TestQualityNodeConcurrentAndBudget(t *testing.T) {
	srv, ns := newTestNode(t, func(c *nodeConfig) { c.MaxConcurrent = 1 })
	ns.sem <- struct{}{}
	resp, _ := nodeGet(t, srv.URL+"/v1/echo?request_id=busy-1", "synthetic-token")
	resp.Body.Close()
	<-ns.sem
	if resp.StatusCode != 429 {
		t.Fatalf("busy status=%d", resp.StatusCode)
	}

	srv2, _ := newTestNode(t, func(c *nodeConfig) { c.DailyBytes = 1 << 20 })
	resp, _ = nodeGet(t, srv2.URL+"/v1/download/2?request_id=budget-1", "synthetic-token")
	resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Fatalf("quota status=%d", resp.StatusCode)
	}
	resp, _ = nodeGet(t, srv2.URL+"/v1/echo?request_id=budget-2", "synthetic-token")
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("echo after quota=%d", resp.StatusCode)
	}
}

func TestQualityNodeThrottleTrailer(t *testing.T) {
	srv, _ := newTestNode(t, func(c *nodeConfig) { c.MaxMbps = 400 })
	start := time.Now()
	resp, body := nodeGet(t, srv.URL+"/v1/download/2?request_id=slow-1", "synthetic-token")
	if resp.StatusCode != 200 || len(body) != 2<<20 {
		t.Fatalf("status=%d len=%d", resp.StatusCode, len(body))
	}
	if resp.Header.Get(headerMaxMbps) != "400" {
		t.Fatalf("max mbps header=%q", resp.Header.Get(headerMaxMbps))
	}
	if time.Since(start) < 30*time.Millisecond {
		t.Fatalf("throttle did not apply: %v", time.Since(start))
	}
}

func TestQualityNodeConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "node.json")
	raw := `{"node_id":"hk","region":"HK","listen":"127.0.0.1:8443","cert_file":"c.pem","key_file":"k.pem","token_file":"t.txt"}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := loadNodeConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxConcurrent != 16 || len(c.DownloadMiB) != 2 || c.Listen != "127.0.0.1:8443" {
		t.Fatalf("defaults=%+v", c)
	}
	if err := validateNodeConfig(c); err != nil {
		t.Fatal(err)
	}
	if _, err := loadNodeConfig(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("missing config accepted")
	}
	if err := os.WriteFile(path, []byte(`{"node_id":"hk","extra":1}`), 0600); err == nil {
		if _, err := loadNodeConfig(path); err == nil {
			t.Fatal("unknown field accepted")
		}
	}
	for _, c2 := range []nodeConfig{
		{NodeID: "bad id", Listen: "127.0.0.1:1", CertFile: "c", KeyFile: "k", TokenFile: "t"},
		{NodeID: "hk", Listen: "bad", CertFile: "c", KeyFile: "k", TokenFile: "t"},
		{NodeID: "hk", Listen: "127.0.0.1:1", CertFile: "c", KeyFile: "k", TokenFile: "t", DownloadMiB: []int{1}},
		{NodeID: "hk", Listen: "127.0.0.1:1", CertFile: "c", KeyFile: "k", TokenFile: "t", MaxConcurrent: -1},
	} {
		if err := validateNodeConfig(c2); err == nil {
			t.Fatalf("invalid config accepted: %+v", c2)
		}
	}
	tok := filepath.Join(dir, "token.txt")
	_ = os.WriteFile(tok, []byte("abc\n"), 0600)
	if got, err := readTokenFile(tok); err != nil || got != "abc" {
		t.Fatalf("token=%q err=%v", got, err)
	}
	_ = os.WriteFile(tok, []byte("  \n"), 0600)
	if _, err := readTokenFile(tok); err == nil {
		t.Fatal("empty token accepted")
	}
}

func TestQualityNodeBudget(t *testing.T) {
	b := newByteBudget(10)
	now := time.Date(2026, 12, 25, 23, 59, 0, 0, time.UTC)
	if !b.reserve(6, now) || b.reserve(5, now) {
		t.Fatal("daily budget accounting wrong")
	}
	if !b.reserve(6, now.Add(2*time.Minute)) {
		t.Fatal("utc day rollover did not reset budget")
	}
}
