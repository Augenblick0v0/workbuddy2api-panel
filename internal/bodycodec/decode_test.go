package bodycodec

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
)

type trackedBody struct {
	io.Reader
	reads    atomic.Int32
	closes   atomic.Int32
	closeErr error
}

func (b *trackedBody) Read(p []byte) (int, error) {
	b.reads.Add(1)
	return b.Reader.Read(p)
}

func (b *trackedBody) Close() error {
	b.closes.Add(1)
	return b.closeErr
}

func encodingOf(format string) string {
	if format == "raw" {
		return "deflate"
	}
	return format
}

func checkDecode(t *testing.T, wire []byte, enc string, limit int64, want []byte, wantErr error) {
	t.Helper()
	body := &trackedBody{Reader: bytes.NewReader(wire)}
	r, err := Decode(body, enc, limit)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := r.Read(nil); n != 0 || err != nil || body.reads.Load() != 0 {
		t.Fatal("Decode or a zero-length Read consumed input")
	}
	data, err := io.ReadAll(r)
	if !errors.Is(err, wantErr) {
		t.Fatalf("%q limit=%d: error %v, want %v", enc, limit, err, wantErr)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("%q limit=%d: got %d bytes, want %d", enc, limit, len(data), len(want))
	}
	if body.closes.Load() != 1 {
		t.Fatal("transport not released on terminal read")
	}
	if wantErr == nil {
		wantErr = io.EOF
	}
	if n, err := r.Read(make([]byte, 1)); n != 0 || !errors.Is(err, wantErr) {
		t.Fatalf("terminal result changed: %d, %v", n, err)
	}
	if err := r.Close(); err != nil || body.closes.Load() != 1 {
		t.Fatalf("Close: %v (calls=%d)", err, body.closes.Load())
	}
}

func TestDecodeLimits(t *testing.T) {
	payload := bytes.Repeat([]byte("some payload\x00"), 9000)
	for _, format := range []string{"identity", "gzip", "deflate", "raw"} {
		t.Run(format, func(t *testing.T) {
			wire := pack(t, format, payload)
			enc := "  " + strings.ToUpper(encodingOf(format)) + "\t"
			size := int64(len(payload))
			for _, limit := range []int64{-1, 0, 1, 4096, size - 1, size, size + 1, 1<<63 - 1} {
				if limit >= 0 && limit < size {
					checkDecode(t, wire, enc, limit, payload[:limit], ErrLimitExceeded)
				} else {
					checkDecode(t, wire, enc, limit, payload, nil)
				}
			}
			checkDecode(t, pack(t, format, nil), enc, 0, nil, nil)
		})
	}
	checkDecode(t, payload, "", int64(len(payload)), payload, nil)
}

func TestUnsupportedEncoding(t *testing.T) {
	for _, enc := range []string{"br", "gzip, deflate", "gzip;", "gz ip"} {
		body := &trackedBody{Reader: strings.NewReader("synthetic")}
		r, err := Decode(body, enc, 100)
		if !errors.Is(err, ErrUnsupportedEncoding) || r != nil || body.closes.Load() != 1 || body.reads.Load() != 0 {
			t.Fatalf("%q: r=%v err=%v reads=%d closes=%d", enc, r, err, body.reads.Load(), body.closes.Load())
		}
	}
	if _, err := Decode(nil, "gzip", 100); err == nil {
		t.Fatal("nil body accepted")
	}
}

func TestLimitDoesNotLeak(t *testing.T) {
	src := strings.NewReader("abcdefgh")
	r, err := Decode(io.NopCloser(src), "identity", 3)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	p := []byte("......")
	if n, err := r.Read(p); n != 3 || err != nil || string(p) != "abc..." || src.Len() != 5 {
		t.Fatalf("first read: %d, %v, %q", n, err, p)
	}
	if n, err := r.Read(p); n != 0 || !errors.Is(err, ErrLimitExceeded) || string(p) != "abc..." || src.Len() != 4 {
		t.Fatalf("limit probe: %d, %v, %q", n, err, p)
	}
}
