package upstream

import (
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestDailyReceipt(t *testing.T) {
	for _, tt := range []struct {
		body   string
		status int
		state  string
		credit int64
	}{
		{`{"code":0,"data":{"credit":0}}`, 200, "checked", 0},
		{`{"credit":24}`, 200, "checked", 24},
		{`{"code":0,"data":{"balance":500}}`, 200, "checked", -1},
		{`{"code":0,"data":{"code":9,"credit":22}}`, 200, "failed", -1},
		{`{"code":0,"data":{"credit":-1}}`, 200, "checked", -1},
		{`{"code":9,"msg":"已签到但发放失败"}`, 200, "failed", -1},
		{`{"code":9,"msg":"已签到","credit":77}`, 400, "already", -1},
		{`{"code":0,"data":{"message":"Already checked in"}}`, 200, "already", -1},
		{`{"code":9,"msg":"already expired"}`, 200, "failed", -1},
		{`{"code":0,"msg":"发放中","credit":9}`, 200, "pending", -1},
		{`{"code":9,"msg":"不支持"}`, 400, "unsupported", -1},
		{`{"code":9,"msg":"活动已结束"}`, 200, "ended", -1},
		{`{"code":0}`, 503, "retryable", -1}, {`{}`, 200, "retryable", -1},
		{`{"code":0,"credit":999999999999999999999}`, 200, "retryable", -1},
		{`{"code":`, 200, "retryable", -1},
	} {
		r := classifyDaily([]byte(tt.body), tt.status)
		if r.State != tt.state || (r.Credit == nil) != (tt.credit < 0) || r.Credit != nil && *r.Credit != tt.credit {
			t.Errorf("%s: %+v", tt.body, r)
		}
	}
}
func TestBalanceReadCoalescingAndInvalidation(t *testing.T) {
	var calls atomic.Int32
	begin := make(chan struct{}, 24)
	release := make(chan struct{}, 24)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		begin <- struct{}{}
		select {
		case <-release:
		case <-time.After(3 * time.Second):
			t.Error("timeout")
		}
		fmt.Fprint(w, `{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CapacitySize":10,"CapacityRemain":7}]}}}}`)
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), BillingBaseCN: srv.URL}
	a := &auth.Auth{UID: "sample"}
	done := make(chan error, 20)
	read := func() {
		b, e := c.BalanceSnapshot(a, 0)
		if e == nil && b.Remain != 7 {
			e = fmt.Errorf("balance=%d", b.Remain)
		}
		done <- e
	}
	for i := 0; i < 20; i++ {
		go read()
	}
	<-begin
	time.Sleep(100 * time.Millisecond)
	for i := 0; i < 20; i++ {
		release <- struct{}{}
	}
	for i := 0; i < 20; i++ {
		if e := <-done; e != nil {
			t.Fatal(e)
		}
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	for len(release) > 0 {
		<-release
	}
	go read()
	<-begin
	a.InvalidateBalance()
	release <- struct{}{}
	if e := <-done; e == nil {
		t.Fatal("accepted stale balance")
	}
}
