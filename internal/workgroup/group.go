// Package workgroup shares in-flight results without caching them.
package workgroup

import (
	"context"
	"errors"
	"sync"
)

type Group[K comparable, V any] struct {
	mu     sync.Mutex
	active map[K]*call[V]
}
type call[V any] struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	value   V
	err     error
}

// Do gives each waiter its own deadline. The worker retains request values,
// but is cancelled only when every waiter has left or the work is finished.
func (g *Group[K, V]) Do(ctx context.Context, key K, fn func(context.Context) (V, error)) (V, error) {
	var zero V
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	g.mu.Lock()
	if g.active == nil {
		g.active = make(map[K]*call[V])
	}
	f := g.active[key]
	if f == nil {
		shared, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &call[V]{done: make(chan struct{}), cancel: cancel}
		g.active[key] = f
		go func() {
			defer cancel()
			defer func() {
				if recover() != nil {
					f.err = errors.New("shared operation panicked")
				}
				g.mu.Lock()
				defer g.mu.Unlock()
				if g.active[key] == f {
					delete(g.active, key)
				}
				close(f.done)
			}()
			f.value, f.err = fn(shared)
		}()
	}
	f.waiters++
	g.mu.Unlock()
	select {
	case <-f.done:
		return f.value, f.err
	case <-ctx.Done():
		g.mu.Lock()
		f.waiters--
		if f.waiters == 0 && g.active[key] == f {
			delete(g.active, key)
			f.cancel()
		}
		g.mu.Unlock()
		return zero, ctx.Err()
	}
}
