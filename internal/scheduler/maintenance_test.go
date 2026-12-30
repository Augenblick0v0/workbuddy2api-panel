package scheduler

import (
	"context"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWindowBoundaries(t *testing.T) {
	for _, spec := range []string{"14:00-14:00", "24:00-12:00", "6:00-07:00", "bad"} {
		if _, err := ParseWindow(spec); err == nil {
			t.Fatal(spec)
		}
	}
	w, e := ParseWindow("22:00-06:00")
	if e != nil {
		t.Fatal(e)
	}
	day := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 1440; i++ {
		at := day.Add(time.Duration(i) * time.Minute)
		if w.Contains(at) != (i < 360 || i >= 1320) {
			t.Fatal(at)
		}
	}
	if got := w.NextFire(day.Add(18*time.Hour), []int{9}); !got.Equal(day.Add(22 * time.Hour)) {
		t.Fatal(got)
	}
	w, _ = ParseWindow("06:00-10:00")
	if got := w.NextFire(day.Add(time.Hour), []int{22}); !got.Equal(day.Add(6 * time.Hour)) {
		t.Fatal(got)
	}
	d := pool.Daily{Day: day.Format(time.DateOnly), State: "pending"}
	scheduleReview(&d, day.Add(1439*time.Minute))
	if d.Next != 0 {
		t.Fatal(d)
	}
}
func TestDailySingleWriteAndRestart(t *testing.T) {
	var writes atomic.Int32
	var checked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/daily-checkin") {
			writes.Add(1)
			fmt.Fprint(w, `{"code":`)
			return
		}
		fmt.Fprintf(w, `{"code":0,"data":{"active":true,"today_checked_in":%t}}`, checked.Load())
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "state.json")
	a := &auth.Auth{UID: "sample"}
	up := &upstream.Client{HTTP: srv.Client(), BillingBaseCN: srv.URL}
	restart := func() (*pool.Pool, *Scheduler) {
		p := pool.New(path)
		p.Add(a)
		return p, New(Config{Pool: p, Upstream: up})
	}
	p, s := restart()
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.Checkin(ctx, a, false) }()
	}
	wg.Wait()
	p.Close()
	p, s = restart()
	defer p.Close()
	if d := s.Checkin(ctx, a, false); d.State != "retryable" || writes.Load() != 1 {
		t.Fatal(d, writes.Load())
	}
	for i := 1; i <= 2; i++ {
		d := p.Maintenance(a.UID).Daily
		d.Next = 0
		p.SetDaily(a, d)
		checked.Store(i == 2)
		d = s.Checkin(ctx, a, true)
		if d.Done() != (i == 2) || d.Credit != nil || d.Checks != i || writes.Load() != 1 {
			t.Fatal(d)
		}
	}
	if d := s.Checkin(ctx, a, false); d.State != "already" || writes.Load() != 1 {
		t.Fatal(d)
	}
}
func TestGlobalGateAndReceipt(t *testing.T) {
	var writes, probes atomic.Int32
	var active atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/daily-checkin") {
			writes.Add(1)
			fmt.Fprint(w, `{"code":0,"data":{"credit":0}}`)
			return
		}
		probes.Add(1)
		if active.Load() {
			fmt.Fprint(w, `{"active":true,"today_checked_in":false}`)
		} else {
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()
	a := &auth.Auth{UID: "sample", Domain: "env.workbuddy.ai", RefreshToken: "test"}
	p := pool.New("")
	p.Add(a)
	s := New(Config{Pool: p, Upstream: &upstream.Client{HTTP: srv.Client(), BillingBaseGlobal: srv.URL, GlobalEnabled: true}})
	if !a.IsGlobal() {
		t.Fatal("expected global")
	}
	s.RunCheckinNow()
	if probes.Load() != 0 || writes.Load() != 0 {
		t.Fatal("global default")
	}
	if d := s.Checkin(context.Background(), a, false); d.State != "unsupported" || writes.Load() != 0 {
		t.Fatal(d)
	}
	active.Store(true)
	d := s.Checkin(context.Background(), a, false)
	if d.Credit == nil || *d.Credit != 0 || writes.Load() != 1 {
		t.Fatal(d)
	}
	s.Checkin(context.Background(), a, false)
	if writes.Load() != 1 {
		t.Fatal("duplicate")
	}
}
func TestAutomaticKeepaliveSkipsFresh(t *testing.T) {
	f := &fakeUpstream{}
	srv := f.server()
	defer srv.Close()
	p := pool.New("")
	a := &auth.Auth{UID: "sample", RefreshToken: "test", ExpiresAt: time.Now().Add(48 * time.Hour).Unix()}
	p.Add(a)
	s := New(Config{Pool: p, Upstream: &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL}})
	s.SetMaintenance("", 24, false)
	s.keepalive(context.Background(), true)
	if f.refreshCalls.Load() != 0 {
		t.Fatal("fresh account refreshed")
	}
	s.RunKeepaliveNow()
	if f.refreshCalls.Load() != 1 {
		t.Fatal("manual refresh skipped")
	}
}

func TestCheckinProbeStopsUnsafeWrites(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{200, `{"data":{"today_checked_in":true,"active":true}}`, "already"},
		{200, `{"active":false,"today_checked_in":false}`, "ended"},
		{200, `{"today_checked_in":true}`, "failed"},
		{429, `{}`, "failed"}, {401, `{}`, "failed"}, {503, `{}`, "failed"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/daily-checkin") {
				t.Error("unexpected write")
			}
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		}))
		a := &auth.Auth{UID: "sample"}
		p := pool.New("")
		p.Add(a)
		s := New(Config{Pool: p, Upstream: &upstream.Client{HTTP: srv.Client(), BillingBaseCN: srv.URL}})
		d := s.Checkin(context.Background(), a, false)
		srv.Close()
		if d.State != tc.want || d.Writes != 0 {
			t.Fatal(tc, d)
		}
	}
}
