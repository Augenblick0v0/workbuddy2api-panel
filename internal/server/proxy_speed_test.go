package server

import (
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const speedSmall = `{"model":"glm-5.2","messages":[{"role":"user","content":"hello"}]}`
const speedImage = `{"model":"glm-5.2","messages":[{"role":"system","content":"intro"},{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.invalid/test"}}]}]}`

func TestSpeedChatRouting(t *testing.T) {
	var low, high, direct atomic.Int64
	var busy atomic.Bool
	fixture := func(cnt *atomic.Int64) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cnt.Add(1)
			if cnt == &high && busy.Swap(false) {
				w.WriteHeader(429)
				w.Write([]byte(busyBody))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte(sseOK))
		}))
		t.Cleanup(s.Close)
		return s
	}
	c, m := serverProxyFixture(t, fixture(&low).URL, fixture(&high).URL)
	c.ChatBaseCN = fixture(&direct).URL
	tier := func(v string) {
		t.Helper()
		_, e := m.Update(m.Snapshot().Revision, func(cfg *egress.Config) error {
			s := cfg.Slots["slot-2"]
			s.SpeedTier = v
			cfg.Slots[s.ID] = s
			return nil
		})
		if e != nil {
			t.Fatal(e)
		}
	}
	tier("high")
	p := pool.New("")
	defer p.Close()
	p.SetRouteAvailable(m.Available)
	p.SetExpiryStrategy("strict", true)
	for _, id := range []string{"A", "B"} {
		p.Add(&auth.Auth{UID: id, AccessToken: "fixture", ExpiresAt: time.Now().Add(time.Hour).Unix()})
	}
	p.SetPriority("A", 100)
	router := session.New(session.Config{Available: p.AvailableUIDs, PreferNew: p.PreferNew})
	live := livecfg.New(livecfg.Snapshot{})
	h := NewHandler(Config{Pool: p, Upstream: c, Session: router, Live: live})
	fastBusy(h, 2)
	call := func(prefix, body string, status int, contains string) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", prefix+"/v1/chat/completions", strings.NewReader(body))
		r.ContentLength = -1
		h.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), contains) {
			t.Errorf("want %d %s; got %d %.160s", status, contains, w.Code, w.Body.String())
		}
	}
	counts := func(a, b int64) {
		t.Helper()
		if low.Load() != a || high.Load() != b || direct.Load() != 0 {
			t.Fatalf("low/high/direct %d %d %d want %d %d 0", low.Load(), high.Load(), direct.Load(), a, b)
		}
	}
	call("", speedImage, 200, "你好")
	counts(1, 0)
	live.Store(livecfg.Snapshot{ProxySpeedRouting: true, ProxyLargeBodyBytes: 1024})
	withKey := func(s string) string { return `{"metadata":{"conversationId":"speedtest"},` + s[1:] }
	call("", withKey(speedSmall), 200, "你好")
	counts(2, 0)
	call("", withKey(speedImage), 200, "你好")
	counts(2, 1)
	if id, _ := router.Peek("speedtest"); id != "B" {
		t.Fatal("sticky", id)
	}
	call("/u/A", speedImage, 503, "proxy_speed_mismatch")
	call("/u/B", strings.Replace(speedImage, "glm-5.2", "global:glm-5.2", 1), 503, "proxy_high_speed_unavailable")
	call("/u/B", speedImage, 200, "你好")
	counts(2, 2)
	call("", `{"messages":[{"content":{}}]}`, 400, "invalid_request")
	// Size-boundary and concurrent tests must exercise new selection. Identical
	// first messages otherwise derive a shared sticky key across both calls.
	h = NewHandler(Config{Pool: p, Upstream: c, Live: live})
	fastBusy(h, 2)
	large := speedSmall + strings.Repeat(" ", 1025-len(speedSmall))
	call("", large, 200, "你好")
	call("", large[:1024], 200, "你好")
	counts(3, 3)
	busy.Store(true)
	call("", `{"stream":true,`+speedImage[1:], 200, "[DONE]")
	counts(3, 5)
	tier("low")
	call("", speedImage, 503, "proxy_high_speed_unavailable")
	counts(3, 5)
	tier("high")
	call("", strings.Replace(speedImage, "glm-5.2", "global:glm-5.2", 1), 503, "proxy_high_speed_unavailable")
	p.SetMaxInFlight(1)
	if !p.Acquire("B") {
		t.Fatal("lease")
	}
	call("", speedImage, 503, "proxy_high_speed_unavailable")
	p.Release("B")
	p.SetMaxInFlight(0)
	counts(3, 5)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		for _, body := range []string{speedSmall, speedImage} {
			wg.Add(1)
			go func(b string) { defer wg.Done(); call("", b, 200, "你好") }(body)
		}
	}
	wg.Wait()
	counts(7, 9)
	// D ranks below low-speed A but above high-speed B. Both forms of
	// direct must participate in normal selection as well as pinned calls.
	p.Add(&auth.Auth{UID: "D", AccessToken: "fixture", ExpiresAt: time.Now().Add(time.Hour).Unix()})
	p.SetPriority("D", 50)
	for i, mode := range []string{"unbound", "explicit"} {
		if mode == "explicit" {
			if _, err := m.Update(m.Snapshot().Revision, func(cfg *egress.Config) error {
				cfg.Bindings["D"] = ""
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		call("", speedSmall, 200, "你好")
		call("", speedImage, 200, "你好")
		call("", large, 200, "你好")
		call("/u/D", speedImage, 200, "你好")
		call("/u/D", large, 200, "你好")
		call("/u/A", large, 503, "proxy_speed_mismatch")
		if low.Load() != int64(8+i) || high.Load() != 9 || direct.Load() != int64(4*(i+1)) {
			t.Fatalf("%s low/high/direct %d %d %d", mode, low.Load(), high.Load(), direct.Load())
		}
	}
	for _, a := range p.List() {
		if a.InFlight != 0 {
			t.Fatal("leaked lease")
		}
	}
}
