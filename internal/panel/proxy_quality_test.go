package panel

import (
	"context"
	"encoding/json"
	"fmt"
	pq "github.com/linguo2625469/workbuddy2api-panel/internal/proxyquality"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type panelMeasure struct{ calls atomic.Int32 }

func (m *panelMeasure) Measure(ctx context.Context, x pq.Measurement) pq.Report {
	m.calls.Add(1)
	release, err := x.Admit(ctx, 0)
	if err != nil {
		return pq.Report{State: "error"}
	}
	release()
	return pq.Report{State: "completed", Verdict: "all_passed", Success: 1, Attempted: 1, Planned: 1, NodeID: x.NodeID, Mode: x.Mode}
}
func TestQualityAdminAndLifecycle(t *testing.T) {
	p := newBulkPanel(t)
	const base = "/panel/api/proxy-quality/"
	call := func(method, path, body string, status int) string {
		t.Helper()
		w := proxyCall(t, p, method, base+path, body, "")
		data := w.Body.String()
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(data, "hidden-pass") || strings.Contains(data, "proxy.example") {
			t.Fatalf("%s got %d want %d: %.300s", path, w.Code, status, data)
		}
		return data
	}
	if !strings.Contains(call("GET", "overview", "", 200), `"enabled":false`) {
		t.Fatal("disabled overview")
	}
	call("POST", "jobs", "{}", 503)
	p.cfg.APIKey = ""
	call("GET", "overview", "", 503)
	p.cfg.APIKey = "changed"
	call("GET", "overview", "", 401)
	p.cfg.APIKey = "key"
	m := &panelMeasure{}
	s, err := pq.Open(pq.Options{Path: filepath.Join(t.TempDir(), "quality.db"), Inventory: pq.ManagerInventory{Manager: p.cfg.Egress}, Measurer: m, Nodes: []pq.Node{{ID: "n", Region: "east"}}, ProfileVersion: "p1", DailyEchoes: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p.cfg.Quality = s
	const body = `{"operation_id":"once","mode":"quick","profile_version":"p1","targets":[{"id":"slot-1","generation":1}]}`
	if w := proxyCall(t, p, "POST", base+"jobs", body, "https://cross.test"); w.Code != 403 {
		t.Fatal(w.Code)
	}
	for _, b := range []string{`null`, `{}`, body + `{}`, `{"url":"https://example.invalid"}`, strings.Replace(body, `"generation":1`, `"generation":9007199254740992`, 1)} {
		call("POST", "jobs", b, 400)
	}
	call("POST", "jobs", strings.Repeat(" ", 65537), 413)
	call("POST", "jobs", strings.Replace(body, `"generation":1`, `"generation":3`, 1), 409)
	if m.calls.Load() != 0 {
		t.Fatal("rejected input dispatched")
	}
	var cr pq.CreateResponse
	json.Unmarshal([]byte(call("POST", "jobs", body, 202)), &cr)
	if cr.JobID == "" {
		t.Fatal("missing id")
	}
	call("POST", "jobs", body, 200)
	path := "jobs/" + cr.JobID
	call("GET", path+"?after=abc", "", 400)
	var j pq.JobView
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		json.Unmarshal([]byte(call("GET", path+"?after=0", "", 200)), &j)
		if j.State == pq.JobCompleted {
			break
		}
		time.Sleep(time.Millisecond * 5)
	}
	if j.Completed != 1 || len(j.Items) != 1 || m.calls.Load() != 1 {
		t.Fatalf("job %+v", j)
	}
	call("POST", path+"/cancel", "{}", 200)
	call("POST", "jobs", strings.Replace(body, "once", "twice", 1), 429)
	call("GET", "reports/"+j.Items[0].ReportID, "", 200)
	call("GET", "slots/slot-1/reports?window=24h&generation=1", "", 200)
	call("GET", "slots/slot-1/reports?window=oops", "", 400)
	call("GET", "reports/missing", "", 404)
	call("POST", "alerts/missing/ack", "{}", 404)
	call("GET", "settings", "", 200)
	call("PUT", "settings", `{"operation_id":"save","expected_revision":1,"interval_minutes":30,"primary_node":"n"}`, 200)
	ov := pq.OverviewResponse{}
	json.Unmarshal([]byte(call("GET", "overview", "", 200)), &ov)
	var pv pq.MetadataResponse
	meta := fmt.Sprintf(`{"preview":true,"expected_revision":%d,"operation_id":"meta1","rows":[{"id":"slot-1","group":"east"}]}`, ov.MetadataRevision)
	json.Unmarshal([]byte(call("POST", "metadata", meta, 200)), &pv)
	if pv.PreviewID == "" {
		t.Fatal("no preview")
	}
	call("POST", "metadata", strings.Replace(strings.Replace(meta, "meta1", "meta2", 1), "true", `false,"preview_id":"`+pv.PreviewID+`"`, 1), 200)
	if p.cfg.Egress.Snapshot().Revision != 1 {
		t.Fatal("quality wrote proxy state")
	}
}
