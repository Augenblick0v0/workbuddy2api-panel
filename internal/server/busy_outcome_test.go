package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

const (
	outcomeBusyBody  = `{"error":{"code":14003,"message":"Model busy"}}`
	outcomeBusyFrame = "data: " + outcomeBusyBody + "\n\n"
	outcomePath      = "/v1/chat/completions"
	outcomeKey       = "synthetic-session"
)

func outcomeRequest(ctx context.Context, path string, stream bool) *http.Request {
	body := fmt.Sprintf(`{"model":"cn:glm-5.2","stream":%t,"conversation_id":%q,"messages":[{"role":"user","content":"SYNTHETIC_USER"}]}`, stream, outcomeKey)
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx)
	r.Header.Set("X-Conversation-Request-ID", "SYNTHETIC_HEADER")
	return r
}

func outcomeHandler(up *upstream.Client) *Handler {
	p := busyPool()
	router := session.New(session.Config{Available: func() []string {
		return []string{p.List()[0].UID}
	}})
	h := NewHandler(Config{Pool: p, Session: router, Upstream: up, RequestLog: reqlog.New(reqlog.Config{})})
	fastBusy(h, 3)
	return h
}

func outcomeResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func checkOutcome(t *testing.T, h *Handler, status int, outcome string, attempts int) reqlog.Event {
	t.Helper()
	s := h.cfg.RequestLog.Snapshot()
	if s.InFlight != 0 || s.Completed == 0 || len(s.Recent) != int(s.Completed) {
		t.Fatalf("invalid request accounting: completed=%d in-flight=%d", s.Completed, s.InFlight)
	}
	e := s.Recent[0]
	if e.Status != status || e.Outcome != outcome || e.Attempts != attempts || e.OK != (outcome == reqlog.OutcomeSuccess) {
		t.Fatalf("status=%d outcome=%s attempts=%d ok=%v", e.Status, e.Outcome, e.Attempts, e.OK)
	}
	h.busy.mu.Lock()
	defer h.busy.mu.Unlock()
	if h.busy.waiting != 0 {
		t.Fatal("waiter leaked")
	}
	for _, k := range h.busy.keys {
		if k.running || len(k.queue) != 0 {
			t.Fatal("permit or queue leaked")
		}
	}
	return e
}

func TestBusyOutcome14003RetryAfter(t *testing.T) {
	for _, status := range []int{429, 200} {
		for _, stream := range []bool{false, true} {
			for _, retries := range []int{0, 3} {
				t.Run(fmt.Sprintf("http=%d/stream=%t/retries=%d", status, stream, retries), func(t *testing.T) {
					calls := 0
					up := &upstream.Client{ChatBaseCN: "https://fake.example", HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
						calls++
						body := `{"code":"14003","displayMsg":{"en":"Model busy"},"retry_policy":{"retry_after":3}}`
						if status == 200 {
							body = ": ping\r\n\r\ndata: " + body + "\r\n\r\n"
						}
						resp := outcomeResponse(status, body)
						resp.Header.Set("Retry-After", "17")
						return resp, nil
					})}}
					h := outcomeHandler(up)
					fastBusy(h, retries)
					h.busyPolicyOverride.Budget = 25 * time.Millisecond
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, outcomeRequest(context.Background(), outcomePath, stream))
					e := checkOutcome(t, h, 429, reqlog.OutcomeHTTPError, 1)
					reason := busyUpstream
					if retries != 0 {
						reason = busyBudgetExhausted
					}
					if calls != 1 || rec.Code != 429 || rec.Header().Get("Retry-After") != "17" ||
						!strings.Contains(rec.Body.String(), `"retry_after":17`) || !strings.Contains(rec.Body.String(), `"code":"model_busy"`) ||
						strings.Contains(rec.Body.String(), "displayMsg") {
						t.Fatal("wrong retry hint, raw busy payload or early retry")
					}
					if e.UpstreamStatus != status || e.UpstreamCode != "14003" || e.GatewayReason != reason {
						t.Fatalf("upstream=%d code=%s reason=%s", e.UpstreamStatus, e.UpstreamCode, e.GatewayReason)
					}
					// A second request only sees the shared gate. It has no upstream response.
					busyRequest(h, stream)
					e = checkOutcome(t, h, 429, reqlog.OutcomeHTTPError, 0)
					if calls != 1 || e.UpstreamStatus != 0 || e.UpstreamCode != "" || e.GatewayReason != busyBudgetExhausted {
						t.Fatal("gate invented an upstream response or ignored Retry-After")
					}
					if h.cfg.Session.Count() != 0 {
						t.Fatal("busy request established a binding")
					}
					assertBusyNoPenalty(t, h.cfg.Pool)
				})
			}
		}
	}
}

func TestBusyOutcomeRecoversOnSameAccount(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(strconv.FormatBool(stream), func(t *testing.T) {
			var h *Handler
			calls := 0
			var uid string
			up := newFakeUpstream(t, func(string) (int, string, bool) {
				calls++
				if h.cfg.Session.Count() != 0 {
					t.Fatal("premature binding")
				}
				active := ""
				for _, a := range h.cfg.Pool.List() {
					if a.InFlight != 0 {
						active = a.UID
					}
				}
				if active == "" || (uid != "" && active != uid) {
					t.Fatal("busy retry changed accounts or lost its lease")
				}
				uid = active
				switch calls {
				case 1:
					return 429, outcomeBusyBody, false
				case 2:
					return 200, outcomeBusyFrame, true
				default:
					return 200, sseOK, true
				}
			})
			h = outcomeHandler(up)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, outcomeRequest(context.Background(), outcomePath, stream))
			e := checkOutcome(t, h, 200, reqlog.OutcomeSuccess, 3)
			if calls != 3 || rec.Code != 200 || !strings.Contains(rec.Body.String(), "你好") ||
				e.UpstreamStatus != 200 || e.UpstreamCode != "" || e.GatewayReason != "" {
				t.Fatal("recovered request retained a stale busy result")
			}
			if got, ok := h.cfg.Session.Peek(outcomeKey); !ok || got != uid {
				t.Fatal("success did not commit the actual account")
			}
			assertBusyNoPenalty(t, h.cfg.Pool)
		})
	}
}

func TestBusyOutcomeCancellationAndBudget(t *testing.T) {
	for _, phase := range []string{"before", "wait", "retry", "budget", "capacity"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			recovered := false
			up := &upstream.Client{ChatBaseCN: "https://fake.example", HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if recovered {
					return outcomeResponse(200, sseOK), nil
				}
				if calls == 1 {
					return outcomeResponse(429, outcomeBusyBody), nil
				}
				if phase == "retry" {
					cancel()
				}
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-time.After(2 * time.Second):
					t.Fatal("retry did not inherit cancellation or budget")
					return nil, context.DeadlineExceeded
				}
			})}}
			h := outcomeHandler(up)
			// Only the queue clock is virtual. The stalled retry uses the real budget timer.
			now := time.Now()
			h.busy.now = func() time.Time { return now }
			h.busy.wait = func(ctx context.Context, d time.Duration, _ <-chan struct{}) error {
				assertBusyNoPenalty(t, h.cfg.Pool)
				if d <= 0 {
					t.Fatal("unexpected indefinite wait")
				}
				if phase == "wait" {
					cancel()
					return ctx.Err()
				}
				now = now.Add(d)
				return nil
			}
			status, outcome, reason, attempts := 499, reqlog.OutcomeInterrupted, "", 2
			switch phase {
			case "before":
				cancel()
				attempts = 0
			case "wait":
				attempts = 1
			case "budget":
				h.busyPolicyOverride.Budget = 100 * time.Millisecond
				status, outcome, reason = 429, reqlog.OutcomeHTTPError, busyBudgetExhausted
			case "capacity":
				h.busyPolicyOverride.MaxWaitersPerKey = 0
				status, outcome, reason, attempts = 429, reqlog.OutcomeHTTPError, busyQueueFull, 1
			}
			rec := httptest.NewRecorder()
			wire := &responseObserver{ResponseWriter: rec}
			h.ServeHTTP(wire, outcomeRequest(ctx, outcomePath, false))
			e := checkOutcome(t, h, status, outcome, attempts)
			if e.GatewayReason != reason || calls != attempts || h.cfg.Session.Count() != 0 {
				t.Fatalf("reason=%s calls=%d bindings=%d", e.GatewayReason, calls, h.cfg.Session.Count())
			}
			if attempts != 0 && (e.UpstreamStatus != 429 || e.UpstreamCode != "14003") {
				t.Fatal("lost last actual upstream response")
			}
			if status == 499 {
				if wire.status != 0 || rec.Body.Len() != 0 || rec.Header().Get("Retry-After") != "" {
					t.Fatal("cancellation wrote a response")
				}
			} else if wire.status != 429 || rec.Header().Get("Retry-After") == "" {
				t.Fatal("missing gateway busy response")
			}
			assertBusyNoPenalty(t, h.cfg.Pool)
			recovered = true
			now = now.Add(time.Hour)
			h.ServeHTTP(httptest.NewRecorder(), outcomeRequest(context.Background(), outcomePath, false))
			checkOutcome(t, h, 200, reqlog.OutcomeSuccess, 1)
			s := h.cfg.RequestLog.Snapshot()
			if calls != attempts+1 || s.Completed != 2 || s.Succeeded != 1 || s.Failed != 1 || h.cfg.Session.Count() != 1 {
				t.Fatal("failed request leaked into subsequent success")
			}
			assertBusyNoPenalty(t, h.cfg.Pool)
		})
	}
}

func TestBusyOutcomeTimerBoundary(t *testing.T) {
	g := newBusyCoordinator()
	p := defaultBusyPolicy(1, 1)
	now := time.Now()
	g.now = func() time.Time { return now }
	if err := g.note("key", time.Nanosecond, p); err != nil {
		t.Fatal(err)
	}
	g.now = func() time.Time {
		previous := now
		now = now.Add(time.Nanosecond)
		return previous
	}
	g.wait = func(_ context.Context, delay time.Duration, _ <-chan struct{}) error {
		if delay <= 0 {
			t.Fatal("deadline crossed between readiness and timer, no wakeup possible")
		}
		return nil
	}
	permit, err := g.acquire(context.Background(), "key", p)
	if err != nil || permit == nil {
		t.Fatal("missing permit")
	}
	permit.release(true)
	if g.active("key") {
		t.Fatal("key retained after drain")
	}
}

type busyOutcomeWriter struct {
	http.ResponseWriter
	cancel context.CancelFunc
	writes int
}

func (w *busyOutcomeWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.cancel == nil {
		return 0, io.ErrClosedPipe
	}
	n, err := w.ResponseWriter.Write(p)
	w.cancel()
	return n, err
}

func TestBusyOutcomeCommittedInterruption(t *testing.T) {
	for _, phase := range []string{"stream-cancel", "stream-write", "sync-write"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := &busyOutcomeWriter{ResponseWriter: httptest.NewRecorder()}
			if phase == "stream-cancel" {
				w.cancel = cancel
			}
			calls := 0
			h := outcomeHandler(newFakeUpstream(t, func(string) (int, string, bool) {
				calls++
				if calls == 1 {
					return 200, outcomeBusyFrame, true
				}
				return 200, sseOK, true
			}))
			h.ServeHTTP(w, outcomeRequest(ctx, outcomePath, phase != "sync-write"))
			e := checkOutcome(t, h, 200, reqlog.OutcomeInterrupted, 2)
			if w.writes != 1 || e.UpstreamStatus != 200 || e.UpstreamCode != "" || w.Header().Get("Retry-After") != "" {
				t.Fatal("interrupted output was retried or relabeled")
			}
			if h.cfg.Session.Count() != 0 || h.cfg.RequestLog.Snapshot().Succeeded != 0 {
				t.Fatal("interruption counted as success")
			}
			assertBusyNoPenalty(t, h.cfg.Pool)
		})
	}
}

func TestBusyOutcomeErrorFramePrivacy(t *testing.T) {
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(old) })
	withChatLog(t)
	const tool = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"SYNTHETIC_TOOL"}}]}}]}` + "\n\n"
	const frame = `data: {"error":{"code":"SYNTHETIC_CODE","message":"SYNTHETIC_FRAME"},"private":"SYNTHETIC_RAW"}` + "\n\n"
	for _, payload := range []string{frame, outcomeBusyFrame} {
		calls := 0
		h := outcomeHandler(newFakeUpstream(t, func(string) (int, string, bool) {
			calls++
			return 200, tool + payload + "data: [DONE]\n\n", true
		}))
		rec := httptest.NewRecorder()
		table := captureStdout(t, func() {
			h.ServeHTTP(rec, outcomeRequest(context.Background(), outcomePath, true))
		})
		e := checkOutcome(t, h, 200, reqlog.OutcomeStreamError, 1)
		if calls != 1 || rec.Code != 200 || !strings.Contains(rec.Body.String(), `"error"`) ||
			e.UpstreamStatus != 200 || e.UpstreamCode == "" || h.cfg.Session.Count() != 0 {
			t.Fatal("error frame replayed, hidden or recorded as success")
		}
		if payload == outcomeBusyFrame {
			if e.UpstreamCode != "14003" {
				t.Fatal("late busy code lost")
			}
			assertBusyNoPenalty(t, h.cfg.Pool)
		}
		for _, a := range h.cfg.Pool.List() {
			if a.SuccessCount != 0 || a.InFlight != 0 {
				t.Fatal("failed stream recorded success or leaked lease")
			}
		}
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(logs.String()+table+string(raw), "SYNTHETIC_") {
			t.Fatal("raw error, tool, header or user data entered logs")
		}
	}
}

func TestBusyOutcomePreservesExistingAndPinned(t *testing.T) {
	var h *Handler
	var selected string
	busy := true
	h = outcomeHandler(newFakeUpstream(t, func(string) (int, string, bool) {
		for _, a := range h.cfg.Pool.List() {
			if a.InFlight != 0 {
				selected = a.UID
			}
		}
		if busy {
			return 429, outcomeBusyBody, false
		}
		return 200, sseOK, true
	}))
	accounts := h.cfg.Pool.List()
	old, candidate := accounts[0].UID, accounts[1].UID
	h.cfg.Session = session.New(session.Config{AvailableForModel: func(model string) []string {
		if model != "cn:glm-5.2" || !busy {
			t.Fatal("wrong model or pinned request consulted sticky router")
		}
		return []string{candidate}
	}})
	h.cfg.Session.Bind(outcomeKey, old)
	fastBusy(h, 0)
	h.ServeHTTP(httptest.NewRecorder(), outcomeRequest(context.Background(), outcomePath, false))
	checkOutcome(t, h, 429, reqlog.OutcomeHTTPError, 1)
	if uid, ok := h.cfg.Session.Peek(outcomeKey); !ok || uid != old || selected != candidate {
		t.Fatal("failed replacement destroyed previous binding")
	}
	busy = false
	selected = ""
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, outcomeRequest(context.Background(), "/u/"+candidate+outcomePath, false))
	if uid, ok := h.cfg.Session.Peek(outcomeKey); !ok || uid != old || selected != candidate || rec.Code != 200 {
		t.Fatal("explicit route ignored or replaced a session binding")
	}
	assertBusyNoPenalty(t, h.cfg.Pool)
}
