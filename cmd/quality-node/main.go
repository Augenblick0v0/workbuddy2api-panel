// Command quality-node is a standalone, minimal HTTPS measurement target for
// the proxy quality feature. It is configured only from a read-only JSON file
// named by WB_QUALITY_CONFIG; it never accepts URLs, headers or credentials
// from browser requests.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/qualityreceipt"
)

const qualityConfigEnv = "WB_QUALITY_CONFIG"

const (
	headerNode      = "X-Quality-Node"
	headerRequestID = "X-Quality-Request-Id"
	headerObserved  = "X-Quality-Observed-IP"
	headerMaxMbps   = "X-Quality-Max-Mbps"
)

type nodeConfig struct {
	NodeID        string `json:"node_id"`
	Region        string `json:"region"`
	Listen        string `json:"listen"`
	CertFile      string `json:"cert_file"`
	KeyFile       string `json:"key_file"`
	TokenFile     string `json:"token_file"`
	MaxConcurrent int    `json:"max_concurrent"`
	MaxMbps       int    `json:"max_mbps"`
	DownloadMiB   []int  `json:"download_mib"`
	DailyBytes    int64  `json:"daily_bytes"`
	EmitReceipts  bool   `json:"emit_receipts"`
}

func loadNodeConfig(path string) (nodeConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nodeConfig{}, errors.New("quality-node: config unreadable")
	}
	if len(raw) > 64<<10 {
		return nodeConfig{}, errors.New("quality-node: config too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var c nodeConfig
	if err := dec.Decode(&c); err != nil {
		return nodeConfig{}, errors.New("quality-node: config invalid JSON")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nodeConfig{}, errors.New("quality-node: config trailing content")
	}
	if c.MaxConcurrent == 0 {
		c.MaxConcurrent = 16
	}
	if c.DownloadMiB == nil {
		c.DownloadMiB = []int{2, 3}
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8443"
	}
	return c, nil
}

func validateNodeConfig(c nodeConfig) error {
	if c.NodeID == "" || len(c.NodeID) > 128 || strings.ContainsAny(c.NodeID, " \t\r\n") {
		return errors.New("quality-node: invalid node_id")
	}
	if c.MaxConcurrent < 0 || c.MaxMbps < 0 || c.DailyBytes < 0 {
		return errors.New("quality-node: negative limit")
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return errors.New("quality-node: invalid listen address")
	}
	if c.CertFile == "" || c.KeyFile == "" || c.TokenFile == "" {
		return errors.New("quality-node: cert_file, key_file and token_file are required")
	}
	for _, mib := range c.DownloadMiB {
		if mib != 2 && mib != 3 {
			return errors.New("quality-node: download_mib accepts only 2 or 3")
		}
	}
	return nil
}

func readTokenFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("quality-node: token_file unreadable")
	}
	if len(raw) > 64<<10 {
		return "", errors.New("quality-node: token_file too large")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return "", errors.New("quality-node: token invalid")
	}
	return token, nil
}

type byteBudget struct {
	mu    sync.Mutex
	limit int64
	day   string
	used  int64
}

func newByteBudget(limit int64) *byteBudget { return &byteBudget{limit: limit} }

func (b *byteBudget) reserve(n int64, now time.Time) bool {
	if b == nil || b.limit <= 0 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	day := now.UTC().Format("2006-01-02")
	if b.day != day {
		b.day = day
		b.used = 0
	}
	if b.used+n > b.limit {
		return false
	}
	b.used += n
	return true
}

type nodeServer struct {
	cfg       nodeConfig
	token     []byte
	sem       chan struct{}
	downloads map[int]bool
	budget    *byteBudget
	receipts  *log.Logger
}

func newNodeServer(cfg nodeConfig, token string) (*nodeServer, error) {
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("quality-node: empty token")
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 16
	}
	s := &nodeServer{
		cfg:       cfg,
		token:     []byte(token),
		sem:       make(chan struct{}, cfg.MaxConcurrent),
		downloads: map[int]bool{},
		budget:    newByteBudget(cfg.DailyBytes),
	}
	for _, mib := range cfg.DownloadMiB {
		if mib != 2 && mib != 3 {
			return nil, errors.New("quality-node: unsupported download size")
		}
		s.downloads[mib] = true
	}
	if len(s.downloads) == 0 {
		s.downloads[2] = true
		s.downloads[3] = true
	}
	if cfg.EmitReceipts {
		s.receipts = log.New(os.Stdout, "", log.LUTC|log.Ldate|log.Ltime)
	}
	return s, nil
}

func (s *nodeServer) receipt(r *http.Request, rid, stage string, bytes int64) {
	if s.receipts == nil {
		return
	}
	s.receipts.Printf("node=%q receipt=%s stage=%s bytes=%d", s.cfg.NodeID, qualityreceipt.ID(rid, remoteIP(r.RemoteAddr)), stage, bytes)
}

func (s *nodeServer) authorized(r *http.Request) bool {
	const prefix = "Bearer "
	auth := r.Header.Get("Authorization")
	if len(auth) != len(prefix)+len(s.token) || !strings.HasPrefix(auth, prefix) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(auth[len(prefix):]), s.token) == 1
}

func validRequestID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	a, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return host
	}
	return a.Unmap().String()
}

func (s *nodeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	isEcho := r.URL.Path == "/v1/echo"
	isDownload := strings.HasPrefix(r.URL.Path, "/v1/download/")
	if !isEcho && !isDownload {
		http.NotFound(w, r)
		return
	}
	if !s.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	rid := r.URL.Query().Get("request_id")
	if !validRequestID(rid) {
		http.Error(w, "invalid request_id", http.StatusBadRequest)
		return
	}
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		w.Header().Set("Retry-After", "1")
		http.Error(w, "busy", http.StatusTooManyRequests)
		return
	}
	if isEcho {
		s.handleEcho(w, r, rid)
		return
	}
	s.handleDownload(w, r, rid)
}

func (s *nodeServer) handleEcho(w http.ResponseWriter, r *http.Request, rid string) {
	body, err := json.Marshal(struct {
		NodeID    string `json:"node_id"`
		RequestID string `json:"request_id"`
		IP        string `json:"ip"`
	}{NodeID: s.cfg.NodeID, RequestID: rid, IP: remoteIP(r.RemoteAddr)})
	if err != nil || len(body) > 4096 {
		http.Error(w, "echo unavailable", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set(headerNode, s.cfg.NodeID)
	h.Set(headerRequestID, rid)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if n, err := w.Write(body); err == nil && n == len(body) {
		s.receipt(r, rid, "echo", int64(n))
	}
}

func (s *nodeServer) handleDownload(w http.ResponseWriter, r *http.Request, rid string) {
	raw := strings.TrimPrefix(r.URL.Path, "/v1/download/")
	if raw == "" || strings.Contains(raw, "/") {
		http.NotFound(w, r)
		return
	}
	mib, err := strconv.Atoi(raw)
	if err != nil || (mib != 2 && mib != 3) || !s.downloads[mib] {
		http.NotFound(w, r)
		return
	}
	want := int64(mib) << 20
	if !s.budget.reserve(want, time.Now()) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "quota exhausted", http.StatusTooManyRequests)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set(headerNode, s.cfg.NodeID)
	h.Set(headerRequestID, rid)
	h.Set(headerObserved, remoteIP(r.RemoteAddr))
	h.Set("Content-Length", strconv.Itoa(int(want)))
	if s.cfg.MaxMbps > 0 {
		h.Set(headerMaxMbps, strconv.Itoa(s.cfg.MaxMbps))
	}
	w.WriteHeader(http.StatusOK)

	bps := float64(s.cfg.MaxMbps) * 1e6 / 8
	start := time.Now()
	buf := make([]byte, 64<<10)
	var x uint64 = seedFrom(rid)
	if x == 0 {
		x = 1
	}
	written := int64(0)
	for written < want {
		n := int64(len(buf))
		if rem := want - written; rem < n {
			n = rem
		}
		for i := int64(0); i < n; i += 8 {
			x ^= x << 13
			x ^= x >> 7
			x ^= x << 17
			binary.LittleEndian.PutUint64(buf[i:], x)
		}
		count, err := w.Write(buf[:n])
		written += int64(count)
		if err != nil || int64(count) != n {
			s.receipt(r, rid, "interrupted", written)
			return
		}
		if bps > 0 {
			due := start.Add(time.Duration(float64(written) / bps * float64(time.Second)))
			if d := time.Until(due); d > 0 {
				select {
				case <-time.After(d):
				case <-r.Context().Done():
					if written == want {
						s.receipt(r, rid, "download", written)
					} else {
						s.receipt(r, rid, "interrupted", written)
					}
					return
				}
			}
		}
	}
	s.receipt(r, rid, "download", written)
}

func seedFrom(rid string) uint64 {
	var h uint64 = 1469598103934665603
	for i := 0; i < len(rid); i++ {
		h ^= uint64(rid[i])
		h *= 1099511628211
	}
	return h
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "quality-node:", err)
		os.Exit(2)
	}
}

func run() error {
	path := os.Getenv(qualityConfigEnv)
	if path == "" {
		return fmt.Errorf("%s is not set", qualityConfigEnv)
	}
	cfg, err := loadNodeConfig(path)
	if err != nil {
		return err
	}
	if err = validateNodeConfig(cfg); err != nil {
		return err
	}
	token, err := readTokenFile(cfg.TokenFile)
	if err != nil {
		return err
	}
	handler, err := newNodeServer(cfg, token)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return errors.New("quality-node: listen failed")
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ServeTLS(ln, cfg.CertFile, cfg.KeyFile) }()
	select {
	case err = <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return errors.New("quality-node: serve failed")
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		if err = <-errCh; err != nil && err != http.ErrServerClosed {
			return errors.New("quality-node: shutdown failed")
		}
		return nil
	}
}
