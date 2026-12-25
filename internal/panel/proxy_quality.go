package panel

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	pq "github.com/linguo2625469/workbuddy2api-panel/internal/proxyquality"
)

const maxSafeInteger = 1<<53 - 1

func (p *Panel) qualityRoutes() {
	register := func(pattern string, fn http.HandlerFunc) {
		handler := p.withAuth(p.proxyAdmin(fn))
		p.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			handler(w, r)
		})
	}
	register("POST /panel/api/proxies/bulk", p.proxyBulk)
	for _, route := range []string{"GET overview", "POST jobs", "GET jobs/{job}", "POST jobs/{job}/cancel", "GET slots/{id}/reports", "GET reports/{report}", "GET settings", "PUT settings", "POST metadata", "POST alerts/{id}/ack"} {
		split := strings.IndexByte(route, ' ')
		register(route[:split]+" /panel/api/proxy-quality/"+route[split+1:], func(w http.ResponseWriter, r *http.Request) { p.qualityAPI(w, r, route) })
	}
}

// Read the complete, bounded object before invoking any state-changing method.
func qualityDecode(w http.ResponseWriter, r *http.Request, dst any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		proxyError(w, 413, "request_too_large")
		return false
	}
	raw = bytes.TrimSpace(raw)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err != nil || len(raw) == 0 || raw[0] != '{' || dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		proxyError(w, 400, "invalid_quality_request")
		return false
	}
	return true
}

func qualityFailure(w http.ResponseWriter, err error) {
	var ae *pq.APIError
	if !errors.As(err, &ae) {
		proxyError(w, 503, "quality_unavailable")
		return
	}
	if ae.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(ae.RetryAfter))
	}
	writeJSON(w, ae.Status, ae)
}

func (p *Panel) qualityAPI(w http.ResponseWriter, r *http.Request, route string) {
	q := p.cfg.Quality
	if q == nil {
		if route == "GET overview" {
			writeJSON(w, 200, pq.OverviewResponse{AsOf: time.Now().UTC(), Nodes: []pq.Node{}, ActiveJobs: []pq.JobView{}, SlotSummaries: map[string]pq.SlotSummary{}, Groups: []pq.ExitGroup{}, Alerts: []pq.Alert{}})
			return
		}
		proxyError(w, 503, "quality_unavailable")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		proxyError(w, 400, "invalid_query")
		return
	}
	for k, vs := range query {
		if len(vs) != 1 || !(route == "GET jobs/{job}" && k == "after" || route == "GET slots/{id}/reports" && reportQueryField(k)) {
			proxyError(w, 400, "invalid_query")
			return
		}
	}
	var result any
	status := 200
	switch route {
	case "GET overview":
		result, err = q.Overview()
	case "POST jobs":
		var v pq.CreateRequest
		if !qualityDecode(w, r, &v) {
			return
		}
		for _, t := range v.Targets {
			if t.Generation == 0 || t.Generation > maxSafeInteger {
				proxyError(w, 400, "invalid_generation")
				return
			}
		}
		result, err = q.Create(v)
		if created, ok := result.(*pq.CreateResponse); ok && !created.Reused {
			status = 202
		}
	case "GET jobs/{job}":
		var after uint64
		if query.Has("after") {
			after, err = strconv.ParseUint(query.Get("after"), 10, 53)
			if err != nil {
				proxyError(w, 400, "invalid_cursor")
				return
			}
		}
		result, err = q.Job(r.PathValue("job"), after)
	case "POST jobs/{job}/cancel":
		if !qualityDecode(w, r, &struct{}{}) {
			return
		}
		result, err = q.Cancel(r.PathValue("job"))
		if job, ok := result.(*pq.JobView); ok && job.State == pq.JobCanceling {
			status = 202
		}
	case "GET slots/{id}/reports":
		result, err = q.Reports(r.PathValue("id"), query)
	case "GET reports/{report}":
		result, err = q.Report(r.PathValue("report"))
	case "GET settings":
		result, err = q.Settings()
	case "PUT settings":
		var v pq.SettingsRequest
		if !qualityDecode(w, r, &v) {
			return
		}
		if v.ExpectedRevision < 0 || v.ExpectedRevision > maxSafeInteger {
			proxyError(w, 400, "invalid_revision")
			return
		}
		result, err = q.SaveSettings(v)
	case "POST metadata":
		var v pq.MetadataRequest
		if !qualityDecode(w, r, &v) {
			return
		}
		if v.ExpectedRevision < 0 || v.ExpectedRevision > maxSafeInteger {
			proxyError(w, 400, "invalid_revision")
			return
		}
		result, err = q.Metadata(v)
	case "POST alerts/{id}/ack":
		if !qualityDecode(w, r, &struct{}{}) {
			return
		}
		result, err = q.Ack(r.PathValue("id"))
	}
	if err != nil {
		qualityFailure(w, err)
		return
	}
	writeJSON(w, status, result)
}
func reportQueryField(k string) bool {
	switch k {
	case "limit", "generation", "node", "node_id", "mode", "window", "since", "until", "from", "to", "cursor":
		return true
	}
	return false
}
