package auth

import (
	"context"
	"testing"
	"time"
)

func TestMaintenanceCancellation(t *testing.T) {
	a, b := new(Auth), new(Auth)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done, err := a.BeginMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := b.BeginMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other()
	blocked, stop := context.WithCancel(ctx)
	stop()
	if _, err := a.BeginMaintenance(blocked); err != context.Canceled {
		t.Error(err)
	}
	done()
	again, err := a.BeginMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	again()
}
