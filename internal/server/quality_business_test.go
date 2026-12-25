package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	pq "github.com/linguo2625469/workbuddy2api-panel/internal/proxyquality"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

type qualityRecorder []pq.BusinessEvent

func (r *qualityRecorder) Observe(v pq.BusinessEvent) { *r = append(*r, v) }

func TestQualityBusinessFinalStatus(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := chatOutcome(ctx, &chatStat{outcome: reqlog.OutcomeSuccess, status: 200}, false); got != "success" {
		t.Fatalf("late disconnect: %s", got)
	}
	for status, want := range map[int]string{0: "unknown", 200: "unknown", 403: "failure", 502: "failure", 503: "failure"} {
		if got := chatOutcome(context.Background(), &chatStat{status: status}, false); got != want {
			t.Fatalf("status %d: got %s, want %s", status, got, want)
		}
	}
}

func TestQualityBusinessFinalRetry(t *testing.T) {
	for _, direct := range []bool{false, true} {
		var events qualityRecorder
		var first, last atomic.Int32
		a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			first.Add(1)
			w.WriteHeader(402)
			fmt.Fprint(w, `{"code":1,"msg":"余额不足"}`)
		}))
		defer a.Close()
		b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			last.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, sseOK)
		}))
		defer b.Close()
		c, m := serverProxyFixture(t, a.URL, b.URL)
		if direct {
			c.ChatBaseCN = b.URL
			if _, err := m.Update(m.Snapshot().Revision, func(cfg *egress.Config) error { cfg.Bindings["B"] = ""; return nil }); err != nil {
				t.Fatal(err)
			}
		}
		p := testPoolWith(&auth.Auth{UID: "A", AccessToken: "fixture-a", ExpiresAt: 9999999999}, &auth.Auth{UID: "B", AccessToken: "fixture-b", ExpiresAt: 9999999999})
		defer p.Close()
		p.SetRouteAvailable(m.Available)
		p.SetCredits("A", 2000, 0)
		p.SetCredits("B", 1000, 0)
		p.SetPriority("A", 100)
		w := proxyChat(NewHandler(Config{Pool: p, Upstream: c, Quality: &events, SoftCooldown: time.Minute}))
		if w.Code != 200 || first.Load() != 1 || last.Load() != 1 {
			t.Fatalf("direct=%v status=%d calls=%d/%d", direct, w.Code, first.Load(), last.Load())
		}
		if direct && len(events) != 0 || !direct && (len(events) != 1 || events[0].Target.ID != "slot-2" || events[0].Outcome != "success") {
			t.Fatalf("direct=%v events=%+v", direct, events)
		}
	}
}
func TestQualityBusinessRequests(t *testing.T) {
	for _, test := range []string{"success", "rebind", "stream-cut", "cancel", "limited", "direct", "not-dispatched"} {
		t.Run(test, func(t *testing.T) {
			arrived, release := make(chan struct{}), make(chan struct{})
			var events qualityRecorder
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test == "rebind" || test == "cancel" {
					close(arrived)
					<-release
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch test {
				case "stream-cut":
					w.Header().Set("Content-Length", "5000")
					fmt.Fprint(w, "data: {\"id\":\"test\",\"choices\":[{\"delta\":{\"content\":\"start\"}}]}\n\n")
				case "limited":
					w.WriteHeader(429)
					fmt.Fprint(w, `{"error":{"message":"rate limit"}}`)
				default:
					fmt.Fprint(w, sseOK)
				}
			}))
			defer srv.Close()
			c, m := serverProxyFixture(t, srv.URL)
			c.ChatBaseCN = srv.URL
			direct := func() {
				_, err := m.Update(m.Snapshot().Revision, func(cfg *egress.Config) error { cfg.Bindings["A"] = ""; return nil })
				if err != nil {
					t.Fatal(err)
				}
			}
			if test == "direct" {
				direct()
			}
			p := pool.New("")
			defer p.Close()
			p.SetRouteAvailable(m.Available)
			p.Add(&auth.Auth{UID: "A", AccessToken: "synthetic", ExpiresAt: time.Now().Add(time.Hour).Unix()})
			h := NewHandler(Config{Pool: p, Upstream: c, Quality: &events})
			fastBusy(h, 0)
			path := "/v1/chat/completions"
			if test == "not-dispatched" {
				path = "/u/missing" + path
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			call := func(path, body string) {
				w := httptest.NewRecorder()
				req := httptest.NewRequest("POST", path, strings.NewReader(body)).WithContext(ctx)
				h.ServeHTTP(w, req)
			}
			stream := `{"stream":true,` + speedSmall[1:]
			if test == "cancel" || test == "rebind" {
				done := make(chan struct{})
				go func() { defer close(done); call("/u/A"+path, stream) }()
				select {
				case <-arrived:
				case <-time.After(3 * time.Second):
					close(release)
					t.Fatal("not dispatched")
				}
				if test == "cancel" {
					cancel()
				} else {
					direct()
				}
				close(release)
				<-done
			} else if test == "success" {
				for _, prefix := range []string{"", "/u/A"} {
					for _, body := range []string{speedSmall, stream} {
						call(prefix+path, body)
					}
				}
			} else if test == "stream-cut" {
				call(path, stream)
			} else {
				call(path, speedSmall)
			}
			want, n := "success", 1
			switch test {
			case "success":
				n = 4
			case "direct", "not-dispatched":
				n = 0
			case "cancel":
				want = "canceled"
			case "limited", "stream-cut":
				want = "failure"
			}
			if len(events) != n {
				t.Fatalf("events=%+v; want %d", events, n)
			}
			for _, ev := range events {
				if ev.Outcome != want || ev.Target.ID != "slot-1" || ev.Target.Generation != 1 {
					t.Fatalf("got %+v want %s", ev, want)
				}
			}
		})
	}
}
