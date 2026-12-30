package workgroup

import (
	"context"
	"testing"
	"time"
)

func TestAbandonedWorkDoesNotRemoveReplacement(t *testing.T) {
	var g Group[int, int]
	start, exit, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, e := g.Do(ctx, 1, func(c context.Context) (int, error) { close(start); <-c.Done(); close(stopped); <-exit; return 1, nil })
		done <- e
	}()
	<-start
	cancel()
	if e := <-done; e != context.Canceled {
		t.Fatal(e)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("abandoned job still running")
	}
	v, e := g.Do(context.Background(), 1, func(context.Context) (int, error) { close(exit); return 2, nil })
	if e != nil || v != 2 {
		t.Fatal(v, e)
	}
}
