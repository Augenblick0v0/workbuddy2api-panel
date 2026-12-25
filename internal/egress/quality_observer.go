package egress

import (
	"context"
	"sync"
)

// DispatchTrace is scoped to one chat request; no callbacks or route handles
// are retained. A dispatched direct attempt replaces the previous slot too.
type DispatchTrace struct {
	mu         sync.Mutex
	slot       string
	generation uint64
}
type dispatchTraceKey struct{}

func (t *DispatchTrace) Context(ctx context.Context) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, dispatchTraceKey{}, t)
}
func noteDispatch(ctx context.Context, id string, generation uint64) {
	if t, _ := ctx.Value(dispatchTraceKey{}).(*DispatchTrace); t != nil {
		t.mu.Lock()
		t.slot, t.generation = id, generation
		t.mu.Unlock()
	}
}
func (t *DispatchTrace) Last() (string, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.slot, t.generation
}
