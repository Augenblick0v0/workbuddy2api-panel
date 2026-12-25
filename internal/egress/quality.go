package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// Stable admission codes returned by QualityCheck. They are deliberately
// plain strings: callers may store them, but never parse free-form errors.
const (
	QualitySlotRequired       = "quality_slot_required"
	QualitySlotMissing        = "quality_slot_missing"
	QualitySlotDisabled       = "quality_slot_disabled"
	QualityGenerationMismatch = "quality_generation_mismatch"
	QualitySlotUnavailable    = "quality_slot_unavailable"
	QualitySlotWAFBlocked     = "quality_slot_waf_blocked"
)

// QualityCheck is the side-effect-free admission query for a quality
// measurement. It returns "" only when id is an existing, enabled, ready,
// current-generation slot. An empty id is explicitly rejected: in egress an
// empty slot means direct, and quality measurement must never fall back to it.
func (m *Manager) QualityCheck(id string, generation uint64) string {
	if m == nil {
		return QualitySlotMissing
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.qualityCheckLocked(m.snapshot.Load(), id, generation)
}

func (m *Manager) qualityCheckLocked(c *Config, id string, generation uint64) string {
	if id == "" {
		return QualitySlotRequired
	}
	slot, ok := c.Slots[id]
	if !ok {
		return QualitySlotMissing
	}
	if !slot.Enabled {
		return QualitySlotDisabled
	}
	if slot.TransportGeneration != generation {
		return QualityGenerationMismatch
	}
	switch m.statusLocked(c, id).State {
	case "ready":
		return ""
	case "waf_blocked":
		return QualitySlotWAFBlocked
	case "unavailable":
		return QualitySlotUnavailable
	default:
		return QualitySlotUnavailable
	}
}

// QualityTarget is one deployment-registered HTTPS detection node. Origin is
// an https origin only (scheme://host[:port]); paths are fixed below.
type QualityTarget struct {
	NodeID   string
	Origin   string
	Domestic bool
}

// QualityOp enumerates the only requests the quality transport will ever send.
type QualityOp string

const (
	QualityEcho     QualityOp = "echo"
	QualityDownload QualityOp = "download"
	QualityExit     QualityOp = "exit"
)

// QualityCall is a single-use measurement operation bound to a slot generation.
// The engine builds it from immutable startup configuration; browser input
// never reaches these fields.
type QualityCall struct {
	SlotID      string
	Generation  uint64
	Node        QualityTarget
	Op          QualityOp
	DownloadMiB int
	RequestID   string
	Token       string
}

// QualityError is the sanitized error shape returned by the quality transport.
// Only stable codes and stage names escape; URLs, proxy credentials and raw
// network errors are never exposed.
type QualityError struct {
	Code  string
	Stage string
}

func (e *QualityError) Error() string { return "quality: " + e.Code }

type qualityResponseBody struct {
	io.ReadCloser
	once    sync.Once
	cleanup func()
}

func (b *qualityResponseBody) release() {
	b.once.Do(func() {
		if b.cleanup != nil {
			b.cleanup()
		}
	})
}

func (b *qualityResponseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.release()
	}
	return n, err
}

func (b *qualityResponseBody) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

// QualityRoundTrip performs exactly one enumerated measurement request through
// an independent transport cloned from the same makeTransport path used by
// business routing. It never consults the shared connection pool, never calls
// Manager.RoundTrip (so no unavailable/WAF/success side effects happen), and
// never follows redirects (http.Transport.RoundTrip does not).
//
// Admission is linearized with config updates: the check and the clone happen
// under the manager lock, while all network I/O happens after it is released.
func (m *Manager) QualityRoundTrip(ctx context.Context, call QualityCall) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if m == nil {
		return nil, &QualityError{Code: QualitySlotMissing, Stage: "admit"}
	}
	req, qerr := qualityRequest(ctx, call)
	if qerr != nil {
		return nil, qerr
	}
	return m.qualitySend(ctx, call, req)
}

func qualityRequest(ctx context.Context, call QualityCall) (*http.Request, *QualityError) {
	if call.Node.Domestic {
		return domesticRequest(ctx, call)
	}
	origin, qerr := qualityOrigin(call.Node.Origin)
	if qerr != nil {
		return nil, qerr
	}
	var path string
	switch call.Op {
	case QualityEcho:
		path = "/v1/echo"
	case QualityDownload:
		if call.DownloadMiB != 2 && call.DownloadMiB != 3 {
			return nil, &QualityError{Code: "quality_invalid_request", Stage: "request"}
		}
		path = "/v1/download/" + strconv.Itoa(call.DownloadMiB)
	default:
		return nil, &QualityError{Code: "quality_invalid_request", Stage: "request"}
	}
	if !validQualityRequestID(call.RequestID) {
		return nil, &QualityError{Code: "quality_invalid_request", Stage: "request"}
	}
	if strings.ContainsAny(call.Token, "\r\n") {
		return nil, &QualityError{Code: "quality_invalid_request", Stage: "request"}
	}
	u := origin + path + "?request_id=" + url.QueryEscape(call.RequestID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, &QualityError{Code: "quality_invalid_request", Stage: "request"}
	}
	// Fixed headers only. No browser, account or business header is accepted
	// or forwarded.
	req.Header.Set("Accept", "application/json")
	if call.Op == QualityDownload {
		req.Header.Set("Accept", "application/octet-stream")
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("User-Agent", "workbuddy-quality/1")
	if call.Token != "" {
		req.Header.Set("Authorization", "Bearer "+call.Token)
	}
	return req, nil
}

// Public checks have no configurable destination or credentials. In particular,
// never send a private node's bearer, request ID, slot ID or account headers.
func domesticRequest(ctx context.Context, c QualityCall) (*http.Request, *QualityError) {
	invalid := &QualityError{Code: "quality_invalid_request", Stage: "request"}
	if c.Node.Origin != "" || c.Token != "" || c.RequestID != "" {
		return nil, invalid
	}
	var target string
	method := http.MethodGet
	switch {
	case c.Op == QualityEcho && c.DownloadMiB == 0:
		method, target = http.MethodHead, "https://www.baidu.com/favicon.ico"
	case c.Op == QualityExit && c.DownloadMiB == 0:
		target = "https://myip.ipip.net/"
	case c.Op == QualityDownload && c.DownloadMiB == 2:
		target = "https://cosbrowser-1253960454.cos.ap-shanghai.myqcloud.com/software/coscli/coscli-linux-amd64"
	default:
		return nil, invalid
	}
	r, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, invalid
	}
	r.Header.Set("Accept-Encoding", "identity")
	r.Header.Set("User-Agent", "workbuddy-quality/1")
	if c.Op == QualityDownload {
		r.Header.Set("Range", "bytes=0-2097151")
	}
	return r, nil
}

func (m *Manager) qualitySend(ctx context.Context, call QualityCall, req *http.Request) (*http.Response, error) {
	m.mu.Lock()
	c := m.snapshot.Load()
	code := m.qualityCheckLocked(c, call.SlotID, call.Generation)
	var slot Slot
	if code == "" {
		slot = c.Slots[call.SlotID]
		if m.qualityInUse == nil {
			m.qualityInUse = make(map[string]int)
		}
		m.qualityInUse[call.SlotID]++
	}
	m.mu.Unlock()
	if code != "" {
		return nil, &QualityError{Code: code, Stage: "admit"}
	}

	tr := m.makeTransport(slot)
	release := func() {
		tr.CloseIdleConnections()
		m.mu.Lock()
		defer m.mu.Unlock()
		m.qualityInUse[call.SlotID]--
		if m.qualityInUse[call.SlotID] == 0 {
			delete(m.qualityInUse, call.SlotID)
		}
	}
	// One transport per sample, no connection reuse, no transparent
	// decompression and a bounded response header budget.
	tr.DisableKeepAlives = true
	tr.MaxIdleConns = 0
	tr.MaxIdleConnsPerHost = 0
	tr.MaxConnsPerHost = 1
	tr.DisableCompression = true
	tr.ForceAttemptHTTP2 = false
	tr.MaxResponseHeaderBytes = 64 << 10

	// net/http detaches connection creation from the request context. Keep a
	// reference to the caller context for the SOCKS handshake so cancellation
	// and deadlines still close a stalled proxy socket.
	req = req.WithContext(context.WithValue(req.Context(), requestDialContextKey{}, req.Context()))

	resp, err := tr.RoundTrip(req)
	if err != nil {
		release()
		return nil, qualityTransportError(ctx, err)
	}
	if resp.StatusCode == http.StatusProxyAuthRequired {
		resp.Body.Close()
		release()
		return nil, &QualityError{Code: "proxy_auth_failed", Stage: "proxy_response"}
	}
	resp.Body = &qualityResponseBody{ReadCloser: resp.Body, cleanup: release}
	return resp, nil
}

func qualityOrigin(raw string) (string, *QualityError) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n") {
		return "", &QualityError{Code: "quality_invalid_target", Stage: "request"}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return "", &QualityError{Code: "quality_invalid_target", Stage: "request"}
	}
	return "https://" + u.Host, nil
}

func validQualityRequestID(id string) bool {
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

func qualityTransportError(ctx context.Context, err error) *QualityError {
	if errors.Is(ctx.Err(), context.Canceled) {
		return &QualityError{Code: "canceled", Stage: "transport"}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &QualityError{Code: "timeout", Stage: "transport"}
	}
	var qe *QualityError
	if errors.As(err, &qe) {
		return qe
	}
	var ee *EgressError
	if errors.As(err, &ee) {
		return &QualityError{Code: ee.Code, Stage: ee.Stage}
	}
	var de *proxyDialError
	if errors.As(err, &de) {
		var ne net.Error
		if errors.As(de.cause, &ne) && ne.Timeout() {
			return &QualityError{Code: "proxy_timeout", Stage: "connect"}
		}
		if errors.Is(de.cause, context.DeadlineExceeded) {
			return &QualityError{Code: "proxy_timeout", Stage: "connect"}
		}
		return &QualityError{Code: "proxy_connect_failed", Stage: "connect"}
	}
	if isQualityTLSError(err) {
		return &QualityError{Code: "tls_error", Stage: "tls"}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &QualityError{Code: "timeout", Stage: "transport"}
	}
	if errors.Is(err, context.Canceled) {
		return &QualityError{Code: "canceled", Stage: "transport"}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &QualityError{Code: "timeout", Stage: "transport"}
	}
	return &QualityError{Code: "quality_transport_error", Stage: "transport"}
}

func isQualityTLSError(err error) bool {
	var cv *tls.CertificateVerificationError
	if errors.As(err, &cv) {
		return true
	}
	var ua x509.UnknownAuthorityError
	if errors.As(err, &ua) {
		return true
	}
	var ci x509.CertificateInvalidError
	if errors.As(err, &ci) {
		return true
	}
	var rh tls.RecordHeaderError
	if errors.As(err, &rh) {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "x509:") || strings.Contains(s, "tls:")
}
