package bodycodec

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"testing"
)

func TestTruncatedAndDamaged(t *testing.T) {
	src := bytes.Repeat([]byte("truncation"), 32)
	for _, format := range []string{"gzip", "deflate", "raw"} {
		t.Run(format, func(t *testing.T) {
			enc := encodingOf(format)
			wire := pack(t, format, src)
			for cut := 0; cut < len(wire); cut++ {
				body := &trackedBody{Reader: bytes.NewReader(wire[:cut])}
				r, err := Decode(body, enc, int64(len(src)))
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(r)
				if !errors.Is(err, ErrCorrupt) || !bytes.HasPrefix(src, got) || body.closes.Load() != 1 {
					t.Fatalf("cut=%d/%d got=%d err=%v closes=%d", cut, len(wire), len(got), err, body.closes.Load())
				}
				r.Close()
			}
			checkDecode(t, []byte{7, 0, 0, 0}, enc, -1, nil, ErrCorrupt)
			checkDecode(t, append(bytes.Clone(wire), 0xff), enc, -1, src, ErrCorrupt)
			if format != "raw" {
				damaged := bytes.Clone(wire)
				damaged[len(damaged)-1] ^= 1
				checkDecode(t, damaged, enc, int64(len(src)), src, ErrCorrupt)
				checksum := gzip.ErrChecksum
				if format == "deflate" {
					checksum = zlib.ErrChecksum
				}
				checkDecode(t, damaged, enc, -1, src, checksum)
			}
			// A failure must not affect a subsequent body.
			checkDecode(t, wire, enc, int64(len(src)), src, nil)
		})
	}
}

func TestMembers(t *testing.T) {
	a := pack(t, "gzip", []byte("first"))
	b := pack(t, "gzip", []byte("second"))
	empty := pack(t, "gzip", nil)
	wire := bytes.Join([][]byte{empty, a, bytes.Repeat(empty, 300), b, empty}, nil)
	checkDecode(t, wire, "gzip", 11, []byte("firstsecond"), nil)
	checkDecode(t, wire, "gzip", 7, []byte("firstse"), ErrLimitExceeded)
	checkDecode(t, wire, "gzip", 5, []byte("first"), ErrLimitExceeded)
	checkDecode(t, append(a, b[:5]...), "gzip", 5, []byte("first"), io.ErrUnexpectedEOF)
	for _, format := range []string{"deflate", "raw"} {
		block := pack(t, format, []byte("first"))
		checkDecode(t, bytes.Repeat(block, 2), "deflate", -1, []byte("first"), ErrCorrupt)
	}
}

type failReader struct{ err error }

func (r failReader) Read([]byte) (int, error) { return 0, r.err }

func TestTransportErrors(t *testing.T) {
	disconnected := errors.New("disconnected")
	closeErr := errors.New("close failed")
	for _, format := range []string{"identity", "gzip", "deflate", "raw"} {
		wire := pack(t, format, syntheticBytes(4096))
		for _, cut := range []int{0, 1, len(wire) / 2, len(wire)} {
			body := &trackedBody{
				Reader:   io.MultiReader(bytes.NewReader(wire[:cut]), failReader{disconnected}),
				closeErr: closeErr,
			}
			r, err := Decode(body, encodingOf(format), -1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(io.Discard, r); !errors.Is(err, disconnected) {
				t.Fatalf("%s cut=%d: lost read error: %v", format, cut, err)
			}
			if !errors.Is(r.Close(), closeErr) || !errors.Is(r.Close(), closeErr) || body.closes.Load() != 1 {
				t.Fatalf("%s cut=%d: inconsistent close", format, cut)
			}
		}
	}
}
