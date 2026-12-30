package bodycodec

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
)

var (
	ErrUnsupportedEncoding = errors.New("bodycodec: unsupported content encoding")
	ErrLimitExceeded       = errors.New("bodycodec: decoded body exceeds limit")
	ErrCorrupt             = errors.New("bodycodec: corrupt compressed body")
)

// Decode takes ownership of body. It reads headers lazily and counts decoded
// bytes across the entire body. A negative limit permits any length.
func Decode(body io.ReadCloser, encoding string, limit int64) (io.ReadCloser, error) {
	if body == nil {
		return nil, errors.New("bodycodec: nil body")
	}
	d := &decodedBody{body: body, remaining: limit}
	switch enc := strings.ToLower(strings.TrimSpace(encoding)); enc {
	case "", "identity":
	case "gzip", "deflate":
		d.compressed = &compressedStream{src: bufio.NewReader(body), encoding: enc}
	default:
		body.Close()
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedEncoding, encoding)
	}
	return d, nil
}

type decodedBody struct {
	body io.ReadCloser

	readMu     sync.Mutex
	compressed *compressedStream
	remaining  int64
	terminal   error

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

func (d *decodedBody) Read(p []byte) (int, error) {
	d.readMu.Lock()
	defer d.readMu.Unlock()

	if d.terminal != nil {
		return 0, d.terminal
	}
	if d.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if len(p) == 0 {
		return 0, nil
	}

	n, err := d.readLimited(p)
	if d.closed.Load() {
		err = io.ErrClosedPipe
	}
	if err != nil {
		d.terminal = err
		d.releaseBody()
		d.closeCodec()
	}
	return n, err
}

func (d *decodedBody) readLimited(p []byte) (int, error) {
	if d.remaining == 0 {
		// Probe separately so the first excess byte never reaches the caller.
		var extra [1]byte
		n, err := d.read(extra[:])
		if n != 0 {
			return 0, ErrLimitExceeded
		}
		return 0, err
	}
	if d.remaining > 0 && int64(len(p)) > d.remaining {
		p = p[:d.remaining]
	}
	n, err := d.read(p)
	if d.remaining > 0 {
		d.remaining -= int64(n)
	}
	return n, err
}

func (d *decodedBody) read(p []byte) (int, error) {
	if d.compressed == nil {
		return d.body.Read(p)
	}
	return d.compressed.read(p)
}

func (d *decodedBody) releaseBody() error {
	d.closeOnce.Do(func() { d.closeErr = d.body.Close() })
	return d.closeErr
}

func (d *decodedBody) closeCodec() {
	if d.compressed != nil && d.compressed.codec != nil {
		d.compressed.codec.Close()
		d.compressed.codec = nil
	}
}

func (d *decodedBody) Close() error {
	// Closing the transport first unblocks a Read holding readMu.
	d.closed.Store(true)
	err := d.releaseBody()
	d.readMu.Lock()
	d.closeCodec()
	d.readMu.Unlock()
	return err
}
