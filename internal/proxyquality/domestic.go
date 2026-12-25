package proxyquality

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
)

const (
	domesticID      = "cn-baidu-v1"
	domesticSamples = 5
	domesticCalls   = domesticSamples + 1
)

type qualityTransport interface {
	QualityCheck(string, uint64) string
	QualityRoundTrip(context.Context, egress.QualityCall) (*http.Response, error)
}

func (c EngineConfig) registeredNodes() []NodeConfig {
	if c.Domestic {
		return []NodeConfig{{ID: domesticID, Region: "国内 · 百度"}}
	}
	return c.Nodes
}

func (n *engineNode) target() egress.QualityTarget {
	return egress.QualityTarget{NodeID: n.cfg.ID, Origin: n.origin, Domestic: n.domestic}
}

func (n *engineNode) requestID() string {
	if n.domestic {
		return ""
	}
	return randomHex(16)
}

func validBaiduHeader(r *http.Response) bool {
	format, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "image/x-icon", "image/vnd.microsoft.icon", "image/png", "image/ico":
		return r.ContentLength != 0
	default:
		return false
	}
}

// Pin the range; the total may change when COSCLI is updated. Ignore public headers
// claiming to identify a private node or to have observed a download IP.
func validDomesticRange(r *http.Response) bool {
	format, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	total, ok := strings.CutPrefix(r.Header.Get("Content-Range"), "bytes 0-2097151/")
	size, err := strconv.ParseUint(total, 10, 63)
	return ok && err == nil && size >= 2<<20 && r.StatusCode == http.StatusPartialContent &&
		strings.EqualFold(format, "application/octet-stream")
}

// Only extract the caller address and a short display hint. Never persist the
// raw response. This one independent observation is not an echo from Baidu.
func parseDomesticExit(text string) (Exit, bool) {
	const prefix = "当前 IP："
	line := strings.TrimSpace(text)
	if !strings.HasPrefix(line, prefix) || strings.ContainsAny(line, "\r\n") {
		return Exit{}, false
	}
	raw, hint, ok := strings.Cut(strings.TrimPrefix(line, prefix), "来自于：")
	ip, valid := normalizeExitIP(raw)
	if !ok || !valid {
		return Exit{}, false
	}
	out := Exit{IP: ip, Count: 1, Source: "IPIP"}
	hint = strings.Join(strings.Fields(hint), " ")
	if len(hint) > 160 {
		return out, true
	}
	for _, r := range hint {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" -·./()（）", r) {
			return out, true
		}
	}
	out.LocationHint = hint
	return out, true
}

func (e *Engine) domesticExit(ctx context.Context, mm Measurement, rep *Report) {
	if ctx.Err() != nil {
		return
	}
	if code := e.m.QualityCheck(mm.Target.ID, mm.Target.Generation); code != "" {
		rep.State = stateForAdmissionCode(code)
		rep.Warnings = append(rep.Warnings, code)
		return
	}
	if mm.Admit != nil {
		release, err := mm.Admit(ctx, 0)
		if err != nil {
			rep.State = ReportStateSkipped
			rep.Warnings = append(rep.Warnings, "admit_denied")
			return
		}
		if release != nil {
			defer release()
		}
	}
	opCtx, cancel := context.WithTimeout(ctx, echoTimeout)
	defer cancel()
	s := Sample{Index: len(rep.Samples) + 1, Stage: "exit"}
	start := time.Now()
	defer func() {
		s.ElapsedMS = float64(time.Since(start)) / float64(time.Millisecond)
		rep.Samples = append(rep.Samples, s)
		if !s.OK {
			rep.Warnings = append(rep.Warnings, "exit_unavailable")
		}
	}()
	resp, err := e.m.QualityRoundTrip(opCtx, egress.QualityCall{SlotID: mm.Target.ID, Generation: mm.Target.Generation, Node: e.nodes[mm.NodeID].target(), Op: egress.QualityExit})
	if err != nil {
		s.Code = sampleCodeFromError(ctx, opCtx, err)
		if isPreflightCode(s.Code) {
			rep.State = stateForAdmissionCode(s.Code)
		}
		return
	}
	defer resp.Body.Close()
	s.HTTPStatus = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		s.Code = echoHTTPStatus(resp.StatusCode)
		return
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1025))
	if err != nil || len(body) > 1024 {
		s.Code = CodeInvalidResponse
		return
	}
	exit, ok := parseDomesticExit(string(body))
	if !ok {
		s.Code = CodeInvalidExitIP
		return
	}
	e.geoMu.RLock()
	e.geo.enrich(&exit)
	e.geoMu.RUnlock()
	if exit.Source != "IPIP" {
		exit.Source = "IPIP+" + exit.Source
	}
	s.OK, s.IP = true, exit.IP
	rep.Exits = []Exit{exit}
}
