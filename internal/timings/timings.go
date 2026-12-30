package timings

import (
	"context"
	"net/http/httptrace"
	"sync"
	"time"
)

type Report struct {
	ConnectMS     *int64 `json:"connect_ms"`
	Reused        *bool  `json:"reused"`
	UploadMS      *int64 `json:"upload_ms"`
	WriteOK       *bool  `json:"write_ok"`
	FirstByteMS   *int64 `json:"first_byte_ms"`
	FirstEventMS  *int64 `json:"first_event_ms"`
	RawBytes      *int   `json:"raw_bytes"`
	WireBytes     *int   `json:"wire_bytes"`
	CompressionMS *int64 `json:"compression_ms"`
	SavedBytes    *int   `json:"saved_bytes"`
}

type bodyPlan struct {
	raw, wire   int
	compression time.Duration
}

type Attempt struct {
	mu    sync.Mutex
	start time.Time
	now   func() time.Time
	plan  *bodyPlan

	getConn, gotConn, wrote time.Time
	reused, writeOK         bool
	firstByte, firstEvent   time.Time
}

func New(start time.Time) *Attempt {
	if start.IsZero() {
		start = time.Now()
	}
	return &Attempt{start: start, now: time.Now}
}

func (a *Attempt) Context(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) {
			a.mu.Lock()
			defer a.mu.Unlock()
			// A transport retry starts a new connection and write cycle.
			a.getConn = a.now()
			a.gotConn, a.wrote = time.Time{}, time.Time{}
		},
		GotConn: func(info httptrace.GotConnInfo) {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.gotConn = a.now()
			a.reused = info.Reused
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.wrote = a.now()
			a.writeOK = info.Err == nil
		},
		GotFirstResponseByte: func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.firstByte.IsZero() {
				a.firstByte = a.now()
			}
		},
	})
}

func (a *Attempt) Sent(raw, wire int, compression time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plan = &bodyPlan{raw, wire, compression}
}

func (a *Attempt) FirstEvent() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.firstEvent.IsZero() {
		a.firstEvent = a.now()
	}
}

func value[T any](v T) *T { return &v }

func elapsedMS(from, to time.Time) *int64 {
	if from.IsZero() || to.IsZero() {
		return nil
	}
	return value(max(to.Sub(from).Milliseconds(), 0))
}

// WaitMS is only known after a complete upload and the first response byte.
func (a *Attempt) WaitMS() *int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.writeOK || a.firstByte.Before(a.wrote) {
		return nil
	}
	return elapsedMS(a.wrote, a.firstByte)
}
func (a *Attempt) Snapshot() Report {
	a.mu.Lock()
	defer a.mu.Unlock()

	r := Report{
		ConnectMS:    elapsedMS(a.getConn, a.gotConn),
		UploadMS:     elapsedMS(a.gotConn, a.wrote),
		FirstByteMS:  elapsedMS(a.start, a.firstByte),
		FirstEventMS: elapsedMS(a.start, a.firstEvent),
	}
	if !a.gotConn.IsZero() {
		r.Reused = value(a.reused)
	}
	if !a.wrote.IsZero() {
		r.WriteOK = value(a.writeOK)
	}
	if p := a.plan; p != nil {
		if p.raw >= 0 {
			r.RawBytes = value(p.raw)
		}
		if p.wire >= 0 {
			r.WireBytes = value(p.wire)
		}
		if p.compression >= 0 {
			r.CompressionMS = value(p.compression.Milliseconds())
		}
		// Planned sizes alone cannot establish any realized savings.
		if p.raw >= 0 && p.wire >= 0 && r.WriteOK != nil {
			saved := 0
			if a.writeOK {
				saved = max(p.raw-p.wire, 0)
			}
			r.SavedBytes = value(saved)
		}
	}
	return r
}
