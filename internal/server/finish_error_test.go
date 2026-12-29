package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

const (
	finishHandlerFirst = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}` + "\n\n"
	finishHandlerDone  = "data: [DONE]\n\n"
)

// 使用正常轮转和重试配置。失败时即使客户端看到 HTTP 200，也必须只有一次失败记录。
func runFinishRequest(t *testing.T, input string, stream bool, wantStatus int, wantOutcome string) (*httptest.ResponseRecorder, reqlog.Event) {
	t.Helper()
	p := busyPool()
	records := reqlog.New(reqlog.Config{})
	defer records.Close()
	calls := 0
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		calls++
		return http.StatusOK, input, true
	})
	h := NewHandler(Config{Pool: p, Upstream: up, RequestLog: records})
	fastBusy(h, 5)
	rec := busyRequest(h, stream)
	if calls != 1 || rec.Code != wantStatus {
		t.Fatalf("upstream calls=%d status=%d want 1/%d", calls, rec.Code, wantStatus)
	}
	snap := records.Snapshot()
	if snap.Completed != 1 || snap.InFlight != 0 || len(snap.Recent) != 1 {
		t.Fatalf("completed=%d in flight=%d recent=%d", snap.Completed, snap.InFlight, len(snap.Recent))
	}
	event := snap.Recent[0]
	ok := wantOutcome == reqlog.OutcomeSuccess
	if event.Status != rec.Code || event.Outcome != wantOutcome || event.OK != ok || event.Attempts != 1 {
		t.Fatalf("status=%d outcome=%q ok=%v attempts=%d", event.Status, event.Outcome, event.OK, event.Attempts)
	}
	var successes, wantSuccesses int64
	for _, a := range p.List() {
		successes += a.SuccessCount
		if a.InFlight != 0 {
			t.Error("account lease not released")
		}
	}
	if ok {
		wantSuccesses = 1
	}
	if successes != wantSuccesses || snap.Succeeded != wantSuccesses || snap.Failed != 1-wantSuccesses {
		t.Fatalf("account successes=%d request successes=%d failures=%d", successes, snap.Succeeded, snap.Failed)
	}
	return rec, event
}

func TestFinishErrorHandler(t *testing.T) {
	const reasoning = `data: {"choices":[{"index":0,"delta":{"reasoning_content":"synthetic-thought"}}]}` + "\n\n"
	const partial = `data: {"choices":[{"index":0,"delta":{"content":"synthetic-prefix"}}]}` + "\n\n" +
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"},{"index":1,"delta":{"content":"synthetic-last","tool_calls":[{"index":0,"id":"synthetic-call","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"error"}]}` + "\n\n" +
		`data: {"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}}` + "\n\n"
	for name, input := range map[string]string{
		"first":     finishHandlerFirst + finishHandlerDone,
		"reasoning": reasoning + finishHandlerFirst + finishHandlerDone,
		"partial":   partial + finishHandlerDone,
	} {
		t.Run(name+"/stream", func(t *testing.T) {
			rec, event := runFinishRequest(t, input, true, http.StatusOK, reqlog.OutcomeStreamError)
			body := rec.Body.String()
			if rec.Header().Get("Content-Type") != "text/event-stream" ||
				!strings.Contains(body, `"finish_reason":"error"`) || strings.Count(body, `"code":"finish_reason_error"`) != 1 ||
				strings.Count(body, "[DONE]") != 1 || !strings.HasSuffix(body, finishHandlerDone) {
				t.Fatalf("unexpected failure stream: %s", body)
			}
			if name == "partial" {
				for _, part := range []string{"synthetic-prefix", "synthetic-last", "synthetic-call", "lookup"} {
					if strings.Count(body, part) != 1 {
						t.Fatalf("want %q once: %s", part, body)
					}
				}
				if event.TotalTokens != 9 {
					t.Fatalf("lost trailing usage: %d", event.TotalTokens)
				}
			}
			if data, err := json.Marshal(event); err != nil || strings.Contains(string(data), "synthetic-") {
				t.Fatal("request record invalid or contains upstream data")
			}
		})
		t.Run(name+"/aggregate", func(t *testing.T) {
			rec, _ := runFinishRequest(t, input, false, http.StatusBadGateway, reqlog.OutcomeHTTPError)
			var result struct {
				Error struct{ Code, Message string }
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Error.Code != "upstream_parse" ||
				result.Error.Message != "upstream returned finish_reason=error" || strings.Contains(rec.Body.String(), "synthetic-") {
				t.Fatalf("unexpected aggregate failure: %s", rec.Body)
			}
		})
	}
}

func TestFinishErrorHandlerSuccess(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			rec, _ := runFinishRequest(t, sseOK, stream, http.StatusOK, reqlog.OutcomeSuccess)
			if !strings.Contains(rec.Body.String(), "你好") || strings.Contains(rec.Body.String(), "finish_reason_error") {
				t.Fatalf("unexpected normal response: %s", rec.Body)
			}
		})
	}
}
