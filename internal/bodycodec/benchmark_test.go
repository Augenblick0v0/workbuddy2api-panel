package bodycodec

import (
	"bytes"
	"io"
	"testing"
)

func benchmarkPayload() []byte {
	return bytes.Repeat([]byte("{\"type\":\"tick\",\"id\":123,\"value\":789}\n"), 4096)
}

func BenchmarkEncode(b *testing.B) {
	payload := benchmarkPayload()
	for _, tc := range []struct {
		name    string
		src     []byte
		encoded bool
	}{
		{"small", payload[:32], false},
		{"events", payload, true},
		{"noise", syntheticBytes(len(payload)), false},
		{"compressed", pack(b, "gzip", payload), false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.src)))
			for i := 0; i < b.N; i++ {
				if _, ok := Encode(tc.src, 256, 10); ok != tc.encoded {
					b.Fatalf("encoded=%v", ok)
				}
			}
		})
	}
}

func BenchmarkDecode(b *testing.B) {
	payload := benchmarkPayload()
	for _, format := range []string{"identity", "gzip", "deflate", "raw"} {
		wire := pack(b, format, payload)
		b.Run(format, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(payload)))
			for i := 0; i < b.N; i++ {
				r, err := Decode(io.NopCloser(bytes.NewReader(wire)), encodingOf(format), int64(len(payload)))
				if err != nil {
					b.Fatal(err)
				}
				n, err := io.Copy(io.Discard, r)
				closeErr := r.Close()
				if err != nil || closeErr != nil || n != int64(len(payload)) {
					b.Fatalf("decoded %d bytes, read=%v close=%v", n, err, closeErr)
				}
			}
		})
	}
}
