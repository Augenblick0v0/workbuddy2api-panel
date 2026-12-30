package bodycodec

import (
	"bytes"
	"compress/gzip"
)

// Encode returns src itself whenever compression is skipped.
func Encode(src []byte, minBytes, minSavingsPct int) ([]byte, bool) {
	n := len(src)
	if n == 0 || n < minBytes || minSavingsPct >= 100 {
		return src, false
	}
	// Only recognize standalone zlib streams. The dictionary flag also
	// matches ordinary text starting with "x ".
	if hasGzipHeader(src) || (hasZlibHeader(src) && src[1]&0x20 == 0) {
		return src, false
	}

	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, err := w.Write(src)
	if closeErr := w.Close(); err != nil || closeErr != nil {
		return src, false
	}

	// Round the required saving up without multiplying a potentially large n by 100.
	pct := max(0, minSavingsPct)
	required := n/100*pct + (n%100*pct+99)/100
	if n-buf.Len() < max(1, required) {
		return src, false
	}
	return buf.Bytes(), true
}

func hasGzipHeader(p []byte) bool {
	return len(p) >= 2 && p[0] == 0x1f && p[1] == 0x8b
}

func hasZlibHeader(p []byte) bool {
	return len(p) >= 2 && p[0]&0x0f == 8 && p[0]>>4 <= 7 &&
		(int(p[0])<<8|int(p[1]))%31 == 0
}
