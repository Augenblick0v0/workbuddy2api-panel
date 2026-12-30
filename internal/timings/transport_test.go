package timings

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func pipeTransport(t *testing.T) (*http.Transport, net.Conn) {
	t.Helper()
	client, server := net.Pipe()
	var dialed atomic.Bool
	tr := &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			if !dialed.CompareAndSwap(false, true) {
				return nil, errors.New("unexpected second dial")
			}
			return client, nil
		},
	}
	t.Cleanup(func() {
		tr.CloseIdleConnections()
		client.Close()
		server.Close()
	})
	return tr, server
}

func servePosts(conn net.Conn, body []byte, count int) error {
	reader := bufio.NewReader(conn)
	for i := 0; i < count; i++ {
		req, err := http.ReadRequest(reader)
		if err != nil {
			return err
		}
		got, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil || !bytes.Equal(got, body) {
			return fmt.Errorf("request %d: body mismatch, err=%v", i, err)
		}
		if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nok\n"); err != nil {
			return err
		}
	}
	return nil
}

func TestTransportReuse(t *testing.T) {
	const count = 16
	raw := bytes.Repeat([]byte("synthetic body\n"), 1024)
	var wire bytes.Buffer
	w := gzip.NewWriter(&wire)
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	tr, server := pipeTransport(t)
	done := make(chan error, 1)
	go func() { done <- servePosts(server, wire.Bytes(), count) }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i := 0; i < count; i++ {
		a := New(time.Now())
		a.Sent(len(raw), wire.Len(), 0)
		req, err := http.NewRequestWithContext(a.Context(ctx), "POST", "http://synthetic.invalid/", bytes.NewReader(wire.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(data) != "ok\n" {
			t.Fatalf("response %d: %q, err=%v", i, data, err)
		}
		a.FirstEvent()
		r := a.Snapshot()
		if r.Reused == nil || *r.Reused != (i > 0) || r.ConnectMS == nil || r.UploadMS == nil ||
			r.FirstByteMS == nil || r.FirstEventMS == nil || *r.FirstByteMS > *r.FirstEventMS ||
			r.WriteOK == nil || !*r.WriteOK || r.SavedBytes == nil || *r.SavedBytes != len(raw)-wire.Len() {
			t.Fatalf("request %d: %s", i, encoded(t, r))
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTransportShortBody(t *testing.T) {
	tr, server := pipeTransport(t)
	go io.Copy(io.Discard, server)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a := New(time.Now())
	a.Sent(4096, 512, 0)
	req, err := http.NewRequestWithContext(a.Context(ctx), "POST", "http://synthetic.invalid/", bytes.NewReader([]byte("short")))
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 512
	if resp, err := tr.RoundTrip(req); err == nil {
		resp.Body.Close()
		t.Fatal("short body accepted")
	}
	r := a.Snapshot()
	if r.WriteOK == nil || *r.WriteOK || r.SavedBytes == nil || *r.SavedBytes != 0 || r.FirstByteMS != nil {
		t.Fatalf("short body: %s", encoded(t, r))
	}
}
