package proxyquality

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
	"github.com/linguo2625469/workbuddy2api-panel/internal/qualityreceipt"
)

// Stable report states. The scheduler also owns job-level states
// (queued/running/canceling/interrupted); these are the ones an individual
// measurement report may carry.
const (
	ReportStateCompleted = "completed"
	ReportStateCanceled  = "canceled"
	ReportStateStale     = "stale"
	ReportStateSkipped   = "skipped"
	ReportStateError     = "error"
)

// Stable verdict vocabulary from the frozen API contract.
const (
	VerdictAllPassed    = "all_passed"
	VerdictPartial      = "partial"
	VerdictNonePassed   = "none_passed"
	VerdictInconclusive = "inconclusive"
	VerdictSourceError  = "source_error"
)

// Stable sample codes. The first group is shared with the scheduler for
// cross-slot circuit breaking: the same node, at the same stage, across three
// different slots, is evidence about the node rather than about a proxy.
const (
	CodeSourceTimeout   = "source_timeout"
	CodeInvalidResponse = "invalid_response"
	CodeSourceStatus    = "source_http_status"
	CodeSourceError     = "source_error"
	CodeTimeout         = "timeout"
	CodeCanceled        = "canceled"
	CodeInvalidExitIP   = "invalid_exit_ip"
	CodeNodeMismatch    = "node_mismatch"
	CodeRequestMismatch = "request_mismatch"
	CodeRedirect        = "redirect"
	CodeHTTPStatus      = "http_status"
)

// Download states. "ok" is the only state that permits speed scoring.
const (
	DownloadStateDisabled       = "disabled"
	DownloadStateSkipped        = "skipped"
	DownloadStateOK             = "ok"
	DownloadStateLimited        = "limited"
	DownloadStateTooFast        = "too_fast"
	DownloadStateTimeout        = "timeout"
	DownloadStateCanceled       = "canceled"
	DownloadStateLengthMismatch = "length_mismatch"
	DownloadStateEncoding       = "encoding"
	DownloadStateShortBody      = "short_body"
	DownloadStateExtraBytes     = "extra_bytes"
	DownloadStateReadError      = "read_error"
	DownloadStateAdmitDenied    = "admit_denied"
	DownloadStateSpeedQueue     = "speed_queue_timeout"
)

const (
	qualityHeaderNode      = "X-Quality-Node"
	qualityHeaderRequestID = "X-Quality-Request-Id"
	qualityHeaderIP        = "X-Quality-Observed-IP"
	qualityHeaderLimited   = "X-Quality-Limited"
	qualityHeaderMaxMbps   = "X-Quality-Max-Mbps"
)

// Timeouts and work budget from the plan (§3.2). Variables so focused unit
// tests can shorten them without changing the production values.
var (
	echoTimeout          = 5 * time.Second
	downloadTimeout      = 10 * time.Second
	downloadAdmitTimeout = 15 * time.Second
	nodeWorkBudget       = 35 * time.Second
)

// NodeConfig is one deployment-registered detection node read from the
// read-only startup configuration. TokenFile points at a separately mounted,
// revocable test-only credential; its content never leaves this process.
type NodeConfig struct {
	ID        string `json:"id"`
	Region    string `json:"region"`
	Origin    string `json:"origin"`
	TokenFile string `json:"token_file"`
}

// EngineConfig is the immutable startup configuration the main coordinator
// assembles. It never comes from browser input.
type EngineConfig struct {
	Domestic bool         `json:"domestic,omitempty"`
	Nodes    []NodeConfig `json:"nodes"`
	CityDB   string       `json:"city_db"`
	ASNDB    string       `json:"asn_db"`
	ISPDB    string       `json:"isp_db"`
	// MaxMbps caps the local download read rate (0 disables the local cap).
	// The deployment config normally selects the plan's 100 Mbps default.
	MaxMbps int `json:"max_mbps"`
}

type engineNode struct {
	domestic bool
	cfg      NodeConfig
	origin   string
	token    string
}

// Engine is the no-side-effect measurement engine. It owns no account state:
// all access to egress is a read-only admission query plus a per-sample
// transport clone.
type Engine struct {
	m        qualityTransport
	nodes    map[string]*engineNode
	geo      *geoDatabases
	maxMbps  float64 // bits per second cap for local download reads (0 = none)
	closed   atomic.Bool
	once     sync.Once
	geoMu    sync.RWMutex
	paceMu   sync.Mutex
	nextRead time.Time
	// Only populated by an isolated acceptance run, never by the gateway.
	receipt func(node, stage, correlation string)
}

var _ Measurer = (*Engine)(nil)

// NewEngine validates and loads the read-only startup configuration. Missing
// geo databases are allowed (attribution is unknown; network scoring is not
// affected). Malformed nodes or unreadable configured databases are rejected.
func NewEngine(m *egress.Manager, c EngineConfig) (*Engine, error) {
	if m == nil {
		return nil, errors.New("proxyquality: nil egress manager")
	}
	if c.MaxMbps < 0 {
		return nil, errors.New("proxyquality: negative max_mbps")
	}
	e := &Engine{m: m, nodes: map[string]*engineNode{}}
	if c.Domestic && len(c.Nodes) != 0 {
		return nil, errors.New("proxyquality: mixed public and private nodes")
	}
	for _, n := range c.registeredNodes() {
		if c.Domestic {
			e.nodes[n.ID] = &engineNode{cfg: n, domestic: true}
			continue
		}
		id := strings.TrimSpace(n.ID)
		if id == "" || id != n.ID || len(id) > 128 || strings.ContainsAny(id, "\r\n\t ") {
			return nil, errors.New("proxyquality: invalid node id")
		}
		if _, dup := e.nodes[id]; dup {
			return nil, errors.New("proxyquality: duplicate node id")
		}
		origin, err := normalizeNodeOrigin(n.Origin)
		if err != nil {
			return nil, err
		}
		token, err := readNodeToken(n.TokenFile)
		if err != nil {
			return nil, err
		}
		e.nodes[id] = &engineNode{cfg: n, origin: origin, token: token}
	}
	geo, err := openGeoDatabases(c.CityDB, c.ASNDB, c.ISPDB)
	if err != nil {
		return nil, err
	}
	e.geo = geo
	if c.MaxMbps > 0 {
		e.maxMbps = float64(c.MaxMbps) * 1e6
	}
	return e, nil
}

// Close releases the MMDB readers. It is idempotent.
func (e *Engine) Close() {
	if e == nil {
		return
	}
	e.once.Do(func() {
		e.closed.Store(true)
		e.geoMu.Lock()
		if e.geo != nil {
			e.geo.close()
			e.geo = nil
		}
		e.geoMu.Unlock()
	})
}

// GeoStatus reports which attribution databases were loaded at startup.
// Keys: "city", "asn", "isp".
func (e *Engine) GeoStatus() map[string]bool {
	if e == nil {
		return map[string]bool{"city": false, "asn": false, "isp": false}
	}
	e.geoMu.RLock()
	defer e.geoMu.RUnlock()
	g := e.geo
	return map[string]bool{
		"city": g != nil && g.city != nil,
		"asn":  g != nil && g.asn != nil,
		"isp":  g != nil && g.isp != nil,
	}
}

func normalizeNodeOrigin(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n") {
		return "", errors.New("proxyquality: invalid node origin")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return "", errors.New("proxyquality: node origin must be a bare https origin")
	}
	return "https://" + u.Host, nil
}

func readNodeToken(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("proxyquality: node token_file required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("proxyquality: node token_file unreadable")
	}
	if len(raw) > 64<<10 {
		return "", errors.New("proxyquality: node token_file too large")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return "", errors.New("proxyquality: node token invalid")
	}
	return token, nil
}

func newReportID() string {
	return "rq-" + randomHex(16)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func stateForAdmissionCode(code string) string {
	switch code {
	case egress.QualitySlotRequired, egress.QualitySlotMissing, egress.QualitySlotDisabled, egress.QualityGenerationMismatch:
		return ReportStateStale
	default:
		return ReportStateSkipped
	}
}

func isPreflightCode(code string) bool {
	switch code {
	case egress.QualitySlotRequired, egress.QualitySlotMissing, egress.QualitySlotDisabled,
		egress.QualityGenerationMismatch, egress.QualitySlotUnavailable, egress.QualitySlotWAFBlocked,
		"quality_invalid_request", "quality_invalid_target":
		return true
	}
	return false
}

// Measure executes one node's measurement. It never mutates egress state: all
// admission checks are read-only and the transport is a private clone per
// attempt. Every network operation is preceded by Measurement.Admit and its
// release is called as soon as that operation finishes.
func (e *Engine) Measure(ctx context.Context, mm Measurement) (rep Report) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now().UTC()
	rep = Report{
		ReportID:      newReportID(),
		SlotID:        mm.Target.ID,
		Generation:    mm.Target.Generation,
		NodeID:        mm.NodeID,
		Mode:          mm.Mode,
		MethodVersion: MethodVersion,
		StartedAt:     now,
		State:         ReportStateCompleted,
		Verdict:       VerdictInconclusive,
		Quality:       Score{Parts: map[string]int{}, Missing: []string{}},
		Warnings:      []string{},
		Exits:         []Exit{},
		Samples:       []Sample{},
	}
	if e == nil {
		rep.State = ReportStateError
		rep.Warnings = append(rep.Warnings, "engine_nil")
		return finalizeMeasure(rep)
	}
	if e.closed.Load() {
		rep.State = ReportStateError
		rep.Warnings = append(rep.Warnings, "engine_closed")
		return finalizeMeasure(rep)
	}
	node := e.nodes[mm.NodeID]
	if node == nil {
		rep.State = ReportStateError
		rep.Warnings = append(rep.Warnings, "node_missing")
		return finalizeMeasure(rep)
	}
	planned := 0
	switch mm.Mode {
	case Quick:
		planned = 1
		if node.domestic {
			planned = domesticSamples
		}
	case Standard, Deep:
		planned = 5
	default:
		rep.State = ReportStateError
		rep.Warnings = append(rep.Warnings, "invalid_mode")
		return finalizeMeasure(rep)
	}
	rep.Planned = planned
	dmib := mm.DownloadMiB
	if mm.Mode == Quick {
		if dmib != 0 {
			rep.Warnings = append(rep.Warnings, "quick_requires_no_download")
		}
		dmib = 0
	}
	if dmib != 0 && dmib != 2 && dmib != 3 || node.domestic && (dmib == 3 || mm.Mode == Deep) {
		rep.State = ReportStateError
		rep.Warnings = append(rep.Warnings, "invalid_download_size")
		return finalizeMeasure(rep)
	}
	if dmib == 0 {
		rep.Download.State = DownloadStateDisabled
	}

	if code := e.m.QualityCheck(mm.Target.ID, mm.Target.Generation); code != "" {
		rep.State = stateForAdmissionCode(code)
		rep.Warnings = append(rep.Warnings, code)
		return finalizeMeasure(rep)
	}

	workDeadline := time.Now().Add(nodeWorkBudget)
	attempted, success := 0, 0
	refused := false
	var latencies []float64
	exitCounts := map[string]int{}
	var exitOrder []string

	for i := 1; i <= planned; i++ {
		if node.domestic && i > 1 {
			select {
			case <-ctx.Done():
			case <-time.After(400 * time.Millisecond):
			}
		}
		if ctx.Err() != nil {
			rep.State = ReportStateCanceled
			rep.Warnings = append(rep.Warnings, contextOutcome(ctx))
			break
		}
		if time.Now().After(workDeadline) {
			rep.Warnings = append(rep.Warnings, "work_budget_exhausted")
			break
		}
		if code := e.m.QualityCheck(mm.Target.ID, mm.Target.Generation); code != "" {
			rep.State = stateForAdmissionCode(code)
			rep.Warnings = append(rep.Warnings, code)
			break
		}
		var release func()
		if mm.Admit != nil {
			r, err := mm.Admit(ctx, 0)
			if err != nil {
				if ctx.Err() != nil {
					rep.State = ReportStateCanceled
				} else {
					rep.State = ReportStateSkipped
				}
				rep.Warnings = append(rep.Warnings, "admit_denied")
				break
			}
			release = r
		}
		sample, ip, latency, ok, sent := e.echoAttempt(ctx, node, mm, len(rep.Samples)+1, release)
		if !sent {
			rep.State = stateForAdmissionCode(sample.Code)
			rep.Warnings = append(rep.Warnings, sample.Code)
			break
		}
		rep.Samples = append(rep.Samples, sample)
		attempted++
		if sample.Code == "proxy_auth_failed" {
			rep.Warnings = append(rep.Warnings, sample.Code)
			break
		}
		refused = node.domestic && !ok && sample.HTTPStatus != 0
		if nodeHardFailure(sample) || refused {
			break
		}
		if ok {
			success++
			latencies = append(latencies, latency)
			if ip == "" {
				continue
			}
			if exitCounts[ip] == 0 {
				exitOrder = append(exitOrder, ip)
			}
			exitCounts[ip]++
		}
	}
	rep.Attempted = attempted
	rep.Success = success

	e.geoMu.RLock()
	rep.Exits = buildExits(exitOrder, exitCounts, e.geo)
	e.geoMu.RUnlock()
	rep.LatencyMS = summarizeLatency(latencies)
	if node.domestic && success > 0 && !refused && rep.State == ReportStateCompleted && !hasHardFailure(&rep) && !proxyAuthRejected(&rep) {
		e.domesticExit(ctx, mm, &rep)
	}

	if dmib > 0 {
		switch {
		case rep.State != ReportStateCompleted:
			rep.Download.State = DownloadStateSkipped
		case success == 0 || refused || hasHardFailure(&rep) || proxyAuthRejected(&rep):
			rep.Download.State = DownloadStateSkipped
			rep.Warnings = append(rep.Warnings, "download_skipped_no_echo")
		default:
			dl, sample, abortCode := e.downloadAttempt(ctx, node, mm, dmib, len(rep.Samples)+1)
			rep.Download = dl
			if sample != nil {
				rep.Samples = append(rep.Samples, *sample)
			}
			if abortCode != "" {
				rep.State = stateForAdmissionCode(abortCode)
				rep.Warnings = append(rep.Warnings, abortCode)
			}
			switch dl.State {
			case DownloadStateLimited:
				rep.Warnings = append(rep.Warnings, "download_limited")
			case DownloadStateTooFast:
				rep.Warnings = append(rep.Warnings, "download_too_fast")
			}
			if dl.State == DownloadStateOK && dl.IP != "" && exitCounts[dl.IP] == 0 {
				rep.Warnings = append(rep.Warnings, "download_other_exit")
			}
		}
	}

	// Final admission check before the report is handed back for commit.
	if rep.State == ReportStateCompleted && ctx.Err() != nil {
		rep.State = ReportStateCanceled
		rep.Warnings = append(rep.Warnings, contextOutcome(ctx))
	}
	if rep.State == ReportStateCompleted {
		if code := e.m.QualityCheck(mm.Target.ID, mm.Target.Generation); code != "" {
			rep.State = stateForAdmissionCode(code)
			rep.Warnings = append(rep.Warnings, code)
		}
	}

	return finalizeMeasure(rep)
}

func (e *Engine) geoSnapshot() *geoDatabases {
	e.geoMu.RLock()
	defer e.geoMu.RUnlock()
	return e.geo
}

func contextOutcome(ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "context_deadline"
	}
	return "context_canceled"
}

func buildExits(order []string, counts map[string]int, geo *geoDatabases) []Exit {
	exits := make([]Exit, 0, len(order))
	for _, ip := range order {
		x := Exit{IP: ip, Count: counts[ip]}
		geo.enrich(&x)
		exits = append(exits, x)
	}
	return exits
}

func (e *Engine) echoAttempt(ctx context.Context, node *engineNode, mm Measurement, index int, release func()) (sample Sample, ip string, latencyMS float64, ok bool, sent bool) {
	sample = Sample{Index: index, Stage: "echo"}
	if release != nil {
		defer release()
	}
	rid := node.requestID()
	opCtx, cancel := context.WithTimeout(ctx, echoTimeout)
	defer cancel()
	start := time.Now()
	resp, err := e.m.QualityRoundTrip(opCtx, egress.QualityCall{
		SlotID:     mm.Target.ID,
		Generation: mm.Target.Generation,
		Node:       node.target(),
		Op:         egress.QualityEcho,
		RequestID:  rid,
		Token:      node.token,
	})
	latencyMS = float64(time.Since(start)) / float64(time.Millisecond)
	sample.ElapsedMS = latencyMS
	if err != nil {
		sample.Code = sampleCodeFromError(ctx, opCtx, err)
		return sample, "", latencyMS, false, !isPreflightCode(sample.Code)
	}
	defer resp.Body.Close()
	sample.HTTPStatus = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		sample.Code = echoHTTPStatus(resp.StatusCode)
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return sample, "", latencyMS, false, true
	}
	if node.domestic {
		// A captive portal or an anti-bot page can also return a 200.
		if !validBaiduHeader(resp) {
			sample.Code = CodeInvalidResponse
			return sample, "", latencyMS, false, true
		}
		sample.OK = true
		return sample, "", latencyMS, true, true
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4096+1))
	if rerr != nil {
		sample.Code = readErrorCode(ctx, opCtx, rerr)
		return sample, "", latencyMS, false, true
	}
	if len(body) > 4096 {
		sample.Code = CodeInvalidResponse
		return sample, "", latencyMS, false, true
	}
	var obj struct {
		NodeID    string `json:"node_id"`
		RequestID string `json:"request_id"`
		IP        string `json:"ip"`
	}
	switch {
	case json.Unmarshal(body, &obj) != nil || obj.NodeID == "" || obj.RequestID == "":
		sample.Code = CodeInvalidResponse
	case obj.NodeID != node.cfg.ID:
		sample.Code = CodeNodeMismatch
	case obj.RequestID != rid:
		sample.Code = CodeRequestMismatch
	}
	if sample.Code != "" {
		return sample, "", latencyMS, false, true
	}
	norm, valid := normalizeExitIP(obj.IP)
	if !valid {
		sample.Code = CodeInvalidExitIP
		return sample, "", latencyMS, false, true
	}
	sample.IP = norm
	sample.OK = true
	if e.receipt != nil {
		e.receipt(node.cfg.ID, "echo", qualityreceipt.ID(rid, norm))
	}
	return sample, norm, latencyMS, true, true
}

func echoHTTPStatus(status int) string {
	if status >= 300 && status < 400 {
		return CodeRedirect
	}
	if status == http.StatusTooManyRequests || status >= 500 {
		return CodeSourceStatus
	}
	return CodeHTTPStatus
}

func sampleCodeFromError(parent, opCtx context.Context, err error) string {
	var qe *egress.QualityError
	if errors.As(err, &qe) {
		switch qe.Code {
		case "timeout":
			return CodeSourceTimeout
		case "canceled":
			return CodeCanceled
		default:
			return qe.Code
		}
	}
	if errors.Is(opCtx.Err(), context.DeadlineExceeded) || errors.Is(parent.Err(), context.DeadlineExceeded) {
		return CodeSourceTimeout
	}
	if errors.Is(opCtx.Err(), context.Canceled) || errors.Is(parent.Err(), context.Canceled) {
		return CodeCanceled
	}
	return "transport_error"
}

func readErrorCode(parent, opCtx context.Context, err error) string {
	if errors.Is(opCtx.Err(), context.DeadlineExceeded) || errors.Is(parent.Err(), context.DeadlineExceeded) {
		return CodeSourceTimeout
	}
	if errors.Is(opCtx.Err(), context.Canceled) || errors.Is(parent.Err(), context.Canceled) {
		return CodeCanceled
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return CodeInvalidResponse
	}
	return CodeInvalidResponse
}

func (e *Engine) downloadAttempt(ctx context.Context, node *engineNode, mm Measurement, mib, index int) (DownloadResult, *Sample, string) {
	res := DownloadResult{State: DownloadStateSkipped}
	if code := e.m.QualityCheck(mm.Target.ID, mm.Target.Generation); code != "" {
		return res, nil, code
	}
	var release func()
	if mm.Admit != nil {
		actx, acancel := context.WithTimeout(ctx, downloadAdmitTimeout)
		r, err := mm.Admit(actx, int64(mib)<<20)
		expired := actx.Err() == context.DeadlineExceeded
		acancel()
		if err != nil {
			switch {
			case expired:
				res.State = DownloadStateSpeedQueue
			case ctx.Err() != nil:
				res.State = DownloadStateCanceled
			default:
				res.State = DownloadStateAdmitDenied
			}
			return res, nil, ""
		}
		release = r
	}
	if release != nil {
		defer release()
	}
	rid := node.requestID()
	opCtx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	resp, err := e.m.QualityRoundTrip(opCtx, egress.QualityCall{
		SlotID:      mm.Target.ID,
		Generation:  mm.Target.Generation,
		Node:        node.target(),
		Op:          egress.QualityDownload,
		DownloadMiB: mib,
		RequestID:   rid,
		Token:       node.token,
	})
	sample := &Sample{Index: index, Stage: "download"}
	if err != nil {
		res.State = sampleCodeFromError(ctx, opCtx, err)
		sample.Code = res.State
		return res, sample, ""
	}
	defer resp.Body.Close()
	sample.HTTPStatus = resp.StatusCode
	headerAt := time.Now()
	if node.domestic {
		if !validDomesticRange(resp) {
			res.State = CodeInvalidResponse
			if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
				res.State = downloadHTTPStatus(resp.StatusCode)
			}
			sample.Code = res.State
			return res, sample, ""
		}
	} else {
		if resp.StatusCode != http.StatusOK {
			res.State = downloadHTTPStatus(resp.StatusCode)
			sample.Code = res.State
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
			return res, sample, ""
		}
		if resp.Header.Get(qualityHeaderNode) != node.cfg.ID {
			res.State = CodeNodeMismatch
			sample.Code = res.State
			return res, sample, ""
		}
		if resp.Header.Get(qualityHeaderRequestID) != rid {
			res.State = CodeRequestMismatch
			sample.Code = res.State
			return res, sample, ""
		}
		ip, valid := normalizeExitIP(resp.Header.Get(qualityHeaderIP))
		if !valid {
			res.State = CodeInvalidExitIP
			sample.Code = res.State
			return res, sample, ""
		}
		res.IP = ip
	}
	if enc := strings.TrimSpace(resp.Header.Get("Content-Encoding")); enc != "" && !strings.EqualFold(enc, "identity") {
		res.State = DownloadStateEncoding
		sample.Code = res.State
		return res, sample, ""
	}
	want := int64(mib) << 20
	if resp.ContentLength != want {
		res.State = DownloadStateLengthMismatch
		sample.Code = res.State
		return res, sample, ""
	}

	got, limited, err := e.readDownloadBody(opCtx, resp.Body, want, headerAt)
	res.Bytes = got
	elapsed := time.Since(headerAt).Seconds()
	res.ElapsedMS = elapsed * 1000
	sample.ElapsedMS = res.ElapsedMS
	if err != nil && !(got == want && errors.Is(err, io.EOF)) {
		switch {
		case errors.Is(opCtx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
			res.State = DownloadStateTimeout
		case errors.Is(opCtx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
			res.State = DownloadStateCanceled
		case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
			res.State = DownloadStateShortBody
		default:
			res.State = DownloadStateReadError
		}
		sample.Code = res.State
		return res, sample, ""
	}
	if got == want {
		var one [1]byte
		n, e2 := resp.Body.Read(one[:])
		if n > 0 {
			res.State = DownloadStateExtraBytes
			sample.Code = res.State
			return res, sample, ""
		}
		if e2 != nil && !errors.Is(e2, io.EOF) {
			res.State = DownloadStateReadError
			sample.Code = res.State
			return res, sample, ""
		}
	}
	mbps := 0.0
	if elapsed > 0 {
		mbps = float64(got) * 8 / elapsed / 1e6
	}
	trailerLimited := !node.domestic && resp.Trailer.Get(qualityHeaderLimited) == "1"
	nodeCap := 0
	if raw := strings.TrimSpace(resp.Header.Get(qualityHeaderMaxMbps)); !node.domestic && raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			nodeCap = v
		}
	}
	atNodeCap := nodeCap > 0 && mbps >= float64(nodeCap)*0.95
	if elapsed < 0.05 {
		res.State = DownloadStateTooFast
	} else if trailerLimited || limited || atNodeCap {
		res.State = DownloadStateLimited
	} else {
		res.State = DownloadStateOK
	}
	if res.State == DownloadStateOK || res.State == DownloadStateLimited || res.State == DownloadStateTooFast {
		if elapsed > 0 {
			res.Mbps = &mbps
		}
	}
	sample.Code = res.Code()
	sample.OK = res.State == DownloadStateOK
	sample.IP = res.IP
	if e.receipt != nil && !node.domestic {
		e.receipt(node.cfg.ID, "download", qualityreceipt.ID(rid, res.IP))
	}
	return res, sample, ""
}

func (r DownloadResult) Code() string {
	if r.State == DownloadStateOK {
		return ""
	}
	return r.State
}

func (e *Engine) maxBps() float64 {
	if e == nil || e.maxMbps <= 0 {
		return 0
	}
	return e.maxMbps / 8
}

func downloadHTTPStatus(status int) string {
	if status >= 300 && status < 400 {
		return CodeRedirect
	}
	if status == http.StatusTooManyRequests || status >= 500 {
		return CodeSourceStatus
	}
	return CodeHTTPStatus
}

// readDownloadBody reads exactly want bytes, never one byte beyond, and paces
// the read at maxBps when the deployment cap is configured. "limited" means
// the local cap actually throttled this sample; it is a lower bound, not a
// proxy limit, so speed scoring is disabled.
func (e *Engine) readDownloadBody(ctx context.Context, r io.Reader, want int64, headerAt time.Time) (got int64, limited bool, err error) {
	maxBps := e.maxBps()
	var throttled time.Duration
	buf := make([]byte, 32<<10)
	for got < want {
		if ctx.Err() != nil {
			return got, limited, ctx.Err()
		}
		n := int64(len(buf))
		if rem := want - got; rem < n {
			n = rem
		}
		k, rerr := r.Read(buf[:n])
		got += int64(k)
		if rerr != nil && k == 0 {
			return got, limited, rerr
		}
		if k == 0 {
			continue
		}
		if maxBps > 0 {
			// One deployment-wide clock, not a separate cap per worker.
			// Each chunk consumes time once; never hold the lock during I/O.
			e.paceMu.Lock()
			if e.nextRead.Before(headerAt) {
				e.nextRead = headerAt
			}
			due := e.nextRead.Add(time.Duration(float64(k) / maxBps * float64(time.Second)))
			e.nextRead = due
			e.paceMu.Unlock()
			if d := time.Until(due); d > 0 {
				throttled += d
				t := time.NewTimer(d)
				select {
				case <-t.C:
				case <-ctx.Done():
					t.Stop()
					return got, limited, ctx.Err()
				}
			}
		}
		if rerr != nil && !(got == want && errors.Is(rerr, io.EOF)) {
			return got, limited, rerr
		}
	}
	limited = throttled > time.Since(headerAt)/20
	return got, limited, nil
}

func summarizeLatency(vals []float64) Latency {
	if len(vals) == 0 {
		return Latency{}
	}
	xs := append([]float64(nil), vals...)
	sort.Float64s(xs)
	med := medianOf(xs)
	mean := 0.0
	for _, v := range xs {
		mean += v
	}
	mean /= float64(len(xs))
	minv, maxv := xs[0], xs[len(xs)-1]
	out := Latency{Median: floatPtr(med), Mean: floatPtr(mean), Min: floatPtr(minv), Max: floatPtr(maxv)}
	if len(xs) >= 3 {
		dev := make([]float64, len(xs))
		for i, v := range xs {
			dev[i] = math.Abs(v - med)
		}
		sort.Float64s(dev)
		mad := medianOf(dev)
		out.MAD = floatPtr(mad)
	}
	return out
}

func medianOf(sorted []float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

func floatPtr(v float64) *float64 { return &v }
func intPtr(v int) *int           { return &v }

type scoreInput struct {
	Mode                       string
	State                      string
	Planned                    int
	Attempted                  int
	Success                    int
	Median                     *float64
	MAD                        *float64
	DownloadState              string
	DownloadMbps               *float64
	SourceAnomaly              bool
	AllDefinitiveProxyFailures bool
}

// scoreV1 is the §3.3 scoring table, exported to the summary layer through the
// Report.Quality field. Threshold comparisons use the raw unrounded values.
func scoreV1(in scoreInput) Score {
	sc := Score{Parts: map[string]int{}, Missing: []string{}}
	if in.Mode == Quick {
		sc.Missing = append(sc.Missing, "quick_not_rated")
		return sc
	}
	if in.State != ReportStateCompleted {
		sc.Missing = append(sc.Missing, "measurement_not_completed")
		return sc
	}
	if in.Planned <= 0 || in.Attempted != in.Planned {
		sc.Missing = append(sc.Missing, "attempts_incomplete")
		return sc
	}
	if in.SourceAnomaly {
		sc.Missing = append(sc.Missing, "source_anomaly")
		return sc
	}
	if in.Success == 0 {
		if in.AllDefinitiveProxyFailures {
			zero := 0
			sc.Score = &zero
			sc.Grade = "F"
			sc.Parts = map[string]int{"success": 0, "latency": 0, "stability": 0, "speed": 0}
			return sc
		}
		sc.Missing = append(sc.Missing, "success_below_3")
		return sc
	}
	if in.Success < 3 {
		sc.Missing = append(sc.Missing, "success_below_3")
		return sc
	}
	if in.Median == nil {
		sc.Missing = append(sc.Missing, "latency_missing")
		return sc
	}
	if in.MAD == nil {
		sc.Missing = append(sc.Missing, "stability_missing")
		return sc
	}
	if in.DownloadState != DownloadStateOK || in.DownloadMbps == nil {
		sc.Missing = append(sc.Missing, "download_"+safeReason(in.DownloadState))
		return sc
	}
	parts := map[string]int{
		"success":   int(math.Round(40 * float64(in.Success) / 5)),
		"latency":   latencyPart(*in.Median),
		"stability": stabilityPart(*in.MAD),
		"speed":     speedPart(*in.DownloadMbps),
	}
	total := parts["success"] + parts["latency"] + parts["stability"] + parts["speed"]
	var capValue *int
	switch in.Success {
	case 4:
		capValue = intPtr(79)
	case 3:
		capValue = intPtr(59)
	}
	if capValue != nil && total > *capValue {
		total = *capValue
	}
	sc.Parts = parts
	sc.Cap = capValue
	sc.Score = &total
	sc.Grade = gradeFor(total)
	return sc
}

func safeReason(s string) string {
	if s == "" {
		return "missing"
	}
	return s
}

func latencyPart(ms float64) int {
	switch {
	case ms <= 150:
		return 25
	case ms <= 300:
		return 22
	case ms <= 600:
		return 17
	case ms <= 1500:
		return 10
	default:
		return 4
	}
}

func stabilityPart(mad float64) int {
	switch {
	case mad <= 5:
		return 15
	case mad <= 15:
		return 13
	case mad <= 40:
		return 10
	case mad <= 100:
		return 5
	default:
		return 0
	}
}

func speedPart(mbps float64) int {
	switch {
	case mbps >= 50:
		return 20
	case mbps >= 20:
		return 18
	case mbps >= 10:
		return 14
	case mbps >= 3:
		return 9
	case mbps >= 1:
		return 4
	default:
		return 1
	}
}

func gradeFor(score int) string {
	switch {
	case score >= 90:
		return "A"
	case score >= 80:
		return "B"
	case score >= 70:
		return "C"
	case score >= 60:
		return "D"
	default:
		return "E"
	}
}

var sourceVerdictCodes = map[string]bool{
	CodeSourceTimeout:   true,
	CodeInvalidResponse: true,
	CodeSourceStatus:    true,
	CodeSourceError:     true,
	CodeNodeMismatch:    true,
	CodeRequestMismatch: true,
	CodeInvalidExitIP:   true,
}

var definitiveProxyCodes = map[string]bool{
	"proxy_auth_failed":    true,
	"proxy_connect_failed": true,
	"proxy_unavailable":    true,
	"proxy_waf_blocked":    true,
	"proxy_dns_failed":     true,
}

func nodeHardFailure(s Sample) bool {
	if s.Stage == "exit" {
		return false
	}
	return s.HTTPStatus == 429 || s.HTTPStatus >= 500 || s.HTTPStatus == 401 || s.HTTPStatus == 403 || s.Code == "tls_error" || s.Code == CodeNodeMismatch || s.Code == CodeRequestMismatch || s.Code == CodeRedirect
}
func hasHardFailure(rep *Report) bool {
	for _, sample := range rep.Samples {
		if nodeHardFailure(sample) {
			return true
		}
	}
	return false
}
func proxyAuthRejected(rep *Report) bool {
	for _, s := range rep.Samples {
		if s.Code == "proxy_auth_failed" {
			return true
		}
	}
	return false
}
func sourceAnomaly(rep *Report) bool {
	if hasHardFailure(rep) {
		return true
	}
	for _, s := range rep.Samples {
		if s.Stage == "echo" && !s.OK && (sourceVerdictCodes[s.Code] || rep.NodeID == domesticID && s.HTTPStatus != 0) {
			return true
		}
	}
	return false
}

func allDefinitiveProxyFailures(rep *Report) bool {
	n := 0
	for _, s := range rep.Samples {
		if s.Stage == "echo" && !s.OK {
			if !definitiveProxyCodes[s.Code] {
				return false
			}
			n++
		}
	}
	return overCount(rep) && n >= rep.Planned
}

func overCount(rep *Report) bool {
	return rep.Planned > 0 && rep.Attempted == rep.Planned && rep.Success == 0
}

func verdictOf(rep *Report) string {
	if rep.Planned <= 0 || rep.State != ReportStateCompleted {
		return VerdictInconclusive
	}
	if sourceAnomaly(rep) {
		return VerdictSourceError
	}
	if rep.Attempted == rep.Planned && rep.Success == rep.Planned {
		return VerdictAllPassed
	}
	if rep.Success > 0 {
		return VerdictPartial
	}
	if overCount(rep) && allDefinitiveProxyFailures(rep) {
		return VerdictNonePassed
	}
	return VerdictInconclusive
}

func computeScore(rep *Report) Score {
	return scoreV1(scoreInput{
		Mode:                       rep.Mode,
		State:                      rep.State,
		Planned:                    rep.Planned,
		Attempted:                  rep.Attempted,
		Success:                    rep.Success,
		Median:                     rep.LatencyMS.Median,
		MAD:                        rep.LatencyMS.MAD,
		DownloadState:              rep.Download.State,
		DownloadMbps:               rep.Download.Mbps,
		SourceAnomaly:              sourceAnomaly(rep),
		AllDefinitiveProxyFailures: overCount(rep) && allDefinitiveProxyFailures(rep),
	})
}

func finalizeMeasure(rep Report) Report {
	if rep.Planned > 0 && rep.Attempted <= rep.Planned {
		rep.Skipped = rep.Planned - rep.Attempted
	}
	if rep.Warnings == nil {
		rep.Warnings = []string{}
	}
	if rep.Exits == nil {
		rep.Exits = []Exit{}
	}
	if rep.Samples == nil {
		rep.Samples = []Sample{}
	}
	rep.Verdict = verdictOf(&rep)
	rep.Quality = computeScore(&rep)
	if rep.Quality.Parts == nil {
		rep.Quality.Parts = map[string]int{}
	}
	if rep.Quality.Missing == nil {
		rep.Quality.Missing = []string{}
	}
	rep.FinishedAt = time.Now().UTC()
	return rep
}
