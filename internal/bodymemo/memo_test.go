package bodymemo

import (
	"bytes"
	"sync"
	"sync/atomic"
	"testing"
)

func TestLifecycle(t *testing.T) {
	var m Memo
	var calls atomic.Int32
	src := []byte("abc")
	fn := func(b []byte) []byte { calls.Add(1); return bytes.Clone(b) }
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if string(m.Prepare(src, "one", fn)) != "abc" {
				t.Error("corruption")
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	src[0] = 'b'
	m.Prepare(src, "one", fn)
	m.Prepare(src, "two", fn)
	m.Reset()
	m.Prepare(src, "two", fn)
	if calls.Load() != 4 {
		t.Fatal(calls.Load())
	}
}
