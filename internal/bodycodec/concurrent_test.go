package bodycodec

import (
	"bytes"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The pipe remains open until the decoder cancels a waiting transport read.
type waitingBody struct {
	prefix  *bytes.Reader
	pipe    *io.PipeReader
	waiting chan struct{}
	once    sync.Once
	closes  atomic.Int32
}

func (b *waitingBody) Read(p []byte) (int, error) {
	if b.prefix.Len() > 0 {
		return b.prefix.Read(p)
	}
	b.once.Do(func() { close(b.waiting) })
	return b.pipe.Read(p)
}

func (b *waitingBody) Close() error {
	b.closes.Add(1)
	return b.pipe.Close()
}

func newWaitingBody(t *testing.T, prefix []byte) *waitingBody {
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	return &waitingBody{prefix: bytes.NewReader(prefix), pipe: pr, waiting: make(chan struct{})}
}

func TestCloseInterruptsRead(t *testing.T) {
	for _, format := range []string{"identity", "gzip", "deflate", "raw"} {
		wire := pack(t, format, syntheticBytes(1024))
		for _, cut := range []int{0, 1, len(wire) / 2, len(wire)} {
			body := newWaitingBody(t, wire[:cut])
			r, err := Decode(body, encodingOf(format), -1)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := io.Copy(io.Discard, r)
				done <- err
			}()
			deadline := time.After(5 * time.Second)
			select {
			case <-body.waiting:
			case err := <-done:
				t.Fatalf("%s cut=%d: prematurely finished: %v", format, cut, err)
			case <-deadline:
				t.Fatalf("%s cut=%d: read never reached transport", format, cut)
			}
			const closers = 8
			closed := make(chan error, closers)
			for i := 0; i < closers; i++ {
				go func() { closed <- r.Close() }()
			}
			for i := 0; i < closers; i++ {
				select {
				case err := <-closed:
					if err != nil {
						t.Fatal(err)
					}
				case <-deadline:
					t.Fatalf("%s cut=%d: Close blocked", format, cut)
				}
			}
			select {
			case err := <-done:
				if !errors.Is(err, io.ErrClosedPipe) || body.closes.Load() != 1 {
					t.Fatalf("%s cut=%d: err=%v closes=%d", format, cut, err, body.closes.Load())
				}
			case <-deadline:
				t.Fatalf("%s cut=%d: Read still blocked", format, cut)
			}
		}
	}
}

func TestMemberDeliveredBeforeNextHeader(t *testing.T) {
	body := newWaitingBody(t, pack(t, "gzip", []byte("first")))
	r, err := Decode(body, "gzip", -1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	done := make(chan error, 1)
	buf := make([]byte, 5)
	go func() {
		_, err := io.ReadFull(r, buf)
		done <- err
	}()
	select {
	case <-body.waiting:
		t.Fatal("reader requested another header before returning the first member")
	case err := <-done:
		if err != nil || string(buf) != "first" {
			t.Fatalf("got %q, %v", buf, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first member stalled")
	}
}

func TestParallelRoundTrips(t *testing.T) {
	for i := 0; i < 12; i++ {
		t.Run("stream", func(t *testing.T) {
			t.Parallel()
			src := bytes.Repeat([]byte{byte(i), 0, 1, 2}, 4096+i)
			wire, ok := Encode(src, 0, 50)
			if !ok {
				t.Fatal("compressible stream skipped")
			}
			checkDecode(t, wire, "gzip", int64(len(src)), src, nil)
			checkDecode(t, wire, "gzip", 1, src[:1], ErrLimitExceeded)
		})
	}
}
