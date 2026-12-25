package egress

import (
	"context"
	"testing"
)

func TestQualityObserver(t *testing.T) {
	trace := new(DispatchTrace)
	ctx := trace.Context(context.Background())
	noteDispatch(ctx, "slot-1", 2)
	noteDispatch(ctx, "slot-2", 7)
	if id, g := trace.Last(); id != "slot-2" || g != 7 {
		t.Fatal("last attempt not observed")
	}
	noteDispatch(ctx, "", 0)
	noteDispatch(context.Background(), "slot-1", 2)
	if id, _ := trace.Last(); id != "" {
		t.Fatal("direct attempt retained a slot")
	}
}
