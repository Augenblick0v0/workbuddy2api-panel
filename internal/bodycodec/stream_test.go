package bodycodec

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

func TestSlowAndFinalReads(t *testing.T) {
	src := syntheticBytes(32769)
	for _, format := range []string{"identity", "gzip", "deflate", "raw"} {
		packet := pack(t, format, src)
		for _, wrap := range []func(io.Reader) io.Reader{iotest.OneByteReader, iotest.DataErrReader} {
			body := &trackedBody{Reader: wrap(bytes.NewReader(packet))}
			r, err := Decode(body, encodingOf(format), int64(len(src)))
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			buf := make([]byte, 7)
			for {
				n, err := r.Read(buf)
				out.Write(buf[:n])
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("%s: %v", format, err)
				}
				if n == 0 {
					t.Fatalf("%s made no progress", format)
				}
			}
			if !bytes.Equal(out.Bytes(), src) || body.closes.Load() != 1 {
				t.Fatalf("%s delivered %d bytes, closes=%d", format, out.Len(), body.closes.Load())
			}
			r.Close()
		}
	}
}

func TestEarlyCloseDoesNotDrain(t *testing.T) {
	src := syntheticBytes(256 << 10)
	for _, format := range []string{"identity", "gzip", "deflate", "raw"} {
		wire := pack(t, format, src)
		input := bytes.NewReader(wire)
		body := &trackedBody{Reader: input}
		r, err := Decode(body, encodingOf(format), -1)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 16)
		if _, err := io.ReadFull(r, buf); err != nil || !bytes.Equal(buf, src[:len(buf)]) {
			t.Fatalf("%s first chunk: %v", format, err)
		}
		unread := input.Len()
		if err := r.Close(); err != nil || unread < len(wire)/2 || input.Len() != unread {
			t.Fatalf("%s drained input: %d/%d left, err=%v", format, input.Len(), len(wire), err)
		}
		if _, err := r.Read(buf); !errors.Is(err, io.ErrClosedPipe) || body.closes.Load() != 1 {
			t.Fatalf("%s after Close: %v", format, err)
		}
	}
}

func TestFlushedSegments(t *testing.T) {
	for _, enc := range []string{"gzip", "deflate"} {
		t.Run(enc, func(t *testing.T) {
			var buf bytes.Buffer
			var w interface {
				io.WriteCloser
				Flush() error
			}
			if enc == "gzip" {
				w = gzip.NewWriter(&buf)
			} else {
				w = zlib.NewWriter(&buf)
			}
			r, err := Decode(io.NopCloser(&buf), enc, -1)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			for _, chunk := range []string{"short", "next", "final fragment"} {
				if _, err := io.WriteString(w, chunk); err != nil {
					t.Fatal(err)
				}
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				p := make([]byte, 512)
				if n, err := r.Read(p); err != nil || string(p[:n]) != chunk {
					t.Fatalf("before trailer: got %q, %v", p[:n], err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if tail, err := io.ReadAll(r); len(tail) != 0 || err != nil {
				t.Fatalf("unexpected tail %q, %v", tail, err)
			}
		})
	}
}
