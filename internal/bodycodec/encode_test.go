package bodycodec

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"math/rand"
	"testing"
)

func pack(t testing.TB, format string, src []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.WriteCloser
	switch format {
	case "identity":
		return bytes.Clone(src)
	case "gzip":
		w = gzip.NewWriter(&buf)
	case "deflate":
		w = zlib.NewWriter(&buf)
	case "raw":
		var err error
		w, err = flate.NewWriter(&buf, flate.DefaultCompression)
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown fixture format %q", format)
	}
	if _, err := w.Write(src); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func syntheticBytes(n int) []byte {
	p := make([]byte, n)
	rand.New(rand.NewSource(317)).Read(p)
	return p
}

func TestEncodePassThrough(t *testing.T) {
	// Stored blocks keep already encoded input compressible a second time.
	var gz, zl bytes.Buffer
	src := bytes.Repeat([]byte("a"), 8192)
	g, err := gzip.NewWriterLevel(&gz, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zlib.NewWriterLevel(&zl, zlib.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []io.WriteCloser{g, z} {
		if _, err := w.Write(src); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name string
		in   []byte
		min  int
		pct  int
	}{
		{"nil", nil, 0, 0},
		{"empty", []byte{}, 0, 0},
		{"too small", src, len(src) + 1, 0},
		{"expands", []byte("a"), -1, -1},
		{"incompressible", syntheticBytes(8192), 0, 0},
		{"impossible", src, 0, 100},
		{"above 100", src, 0, 101},
		{"gzip", gz.Bytes(), 0, 0},
		{"zlib", zl.Bytes(), 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := bytes.Clone(tc.in)
			got, ok := Encode(tc.in, tc.min, tc.pct)
			if ok || !bytes.Equal(got, before) || (got == nil) != (tc.in == nil) {
				t.Fatalf("encoded=%v, got %d bytes, want unchanged %d", ok, len(got), len(tc.in))
			}
			if len(got) > 0 && &got[0] != &tc.in[0] {
				t.Fatal("pass-through copied the source")
			}
		})
	}
}

func TestEncodeTextPrefix(t *testing.T) {
	src := bytes.Repeat([]byte("x "), 4096)
	if _, ok := Encode(src, 256, 50); !ok {
		t.Fatal("plain text misidentified as a zlib stream")
	}
}

func TestEncodeThresholds(t *testing.T) {
	for _, size := range []int{100, 101, 4096, 65537} {
		src := bytes.Repeat([]byte("a"), size)
		ref := pack(t, "gzip", src)
		saved := (size - len(ref)) * 100 / size
		for _, pct := range []int{-1, 0, saved, saved + 1} {
			got, ok := Encode(src, size, pct)
			if ok != (pct <= saved) {
				t.Fatalf("size=%d pct=%d saved=%d ok=%v", size, pct, saved, ok)
			}
			if !ok {
				if &got[0] != &src[0] {
					t.Fatal("expected original input")
				}
				continue
			}
			r, err := gzip.NewReader(bytes.NewReader(got))
			if err != nil {
				t.Fatal(err)
			}
			out, err := io.ReadAll(r)
			if err != nil || !bytes.Equal(out, src) {
				t.Fatalf("gzip round trip failed: %v", err)
			}
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			if _, again := Encode(got, 0, 0); again {
				t.Fatal("gzip output encoded twice")
			}
		}
	}
}

func TestDesktopThresholdAndLargeBodies(t *testing.T) {
	for _, n := range []int{1023, 1024, 1025, 1 << 20, 5 << 20} {
		raw := bytes.Repeat([]byte("a"), n)
		wire, ok := Encode(raw, 1024, 10)
		if ok != (n >= 1024) {
			t.Fatal(n, ok)
		}
		if ok {
			if len(wire)*10 > 9*n {
				t.Fatal(n, len(wire))
			}
			r, e := gzip.NewReader(bytes.NewReader(wire))
			if e != nil {
				t.Fatal(e)
			}
			out, e := io.ReadAll(r)
			r.Close()
			if e != nil || !bytes.Equal(out, raw) {
				t.Fatal(n, e)
			}
		}
		t.Logf("raw=%d wire=%d", n, len(wire))
	}
}
