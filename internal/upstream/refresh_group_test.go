package upstream

import (
	"context"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedRefreshAndCancellation(t *testing.T) {
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		fmt.Fprint(w, `{"code":0,"data":{"accessToken":"updated","expiresIn":600}}`)
	}))
	defer srv.Close()
	c := New()
	c.ChatBaseCN = srv.URL
	a := &auth.Auth{UID: "one", RefreshToken: "example"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 20)
	go func() { done <- c.RefreshTokenContext(ctx, a) }()
	<-entered
	for i := 1; i < 20; i++ {
		go func() { done <- c.RefreshToken(a) }()
	}
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case e := <-done:
		if e != context.Canceled {
			t.Error(e)
		}
	case <-time.After(2 * time.Second):
		t.Error("blocked cancellation")
	}
	close(release)
	for i := 1; i < 20; i++ {
		if e := <-done; e != nil {
			t.Error(e)
		}
	}
	if calls.Load() != 1 || a.AccessTokenValue() != "updated" {
		t.Fatalf("refresh calls %d", calls.Load())
	}
}
