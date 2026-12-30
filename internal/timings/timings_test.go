package timings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptrace"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type sample struct {
	Name   string
	Events []struct {
		Kind           string
		AtUS           int64 `json:"at_us"`
		Raw, Wire      int
		CompressionUS  int64 `json:"compression_us"`
		Reused, Failed bool
	}
	Want Report
}

func encoded(t *testing.T, r Report) string {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReplay(t *testing.T) {
	files := []string{"testdata/attempts.json"}
	if extra := os.Getenv("TIMINGS_TEST_CASES"); extra != "" {
		files = append(files, extra)
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var cases []sample
		if err := json.Unmarshal(data, &cases); err != nil {
			t.Fatal(err)
		}
		for _, tc := range cases {
			t.Run(tc.Name, func(t *testing.T) {
				start := time.Unix(123, 0)
				now := start
				a := New(start)
				a.now = func() time.Time { return now }
				trace := httptrace.ContextClientTrace(a.Context(context.Background()))
				for _, e := range tc.Events {
					now = start.Add(time.Duration(e.AtUS) * time.Microsecond)
					switch e.Kind {
					case "plan":
						a.Sent(e.Raw, e.Wire, time.Duration(e.CompressionUS)*time.Microsecond)
					case "get":
						trace.GetConn("synthetic.invalid:80")
					case "got":
						trace.GotConn(httptrace.GotConnInfo{Reused: e.Reused})
					case "write":
						var err error
						if e.Failed {
							err = errors.New("synthetic write failure")
						}
						trace.WroteRequest(httptrace.WroteRequestInfo{Err: err})
					case "byte":
						trace.GotFirstResponseByte()
					case "event":
						a.FirstEvent()
					default:
						t.Fatalf("unknown event %q", e.Kind)
					}
				}
				got := a.Snapshot()
				if !reflect.DeepEqual(got, tc.Want) {
					t.Fatalf("got %s, want %s", encoded(t, got), encoded(t, tc.Want))
				}
				now = now.Add(time.Hour)
				if encoded(t, got) != encoded(t, a.Snapshot()) {
					t.Fatal("snapshot changed without another event")
				}
			})
		}
	}
}

func TestJSONAndContext(t *testing.T) {
	type key struct{}
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "synthetic-value"))
	defer cancel()
	var called int
	previous := &httptrace.ClientTrace{
		GotFirstResponseByte: func() { called++ },
	}
	parent = httptrace.WithClientTrace(parent, previous)
	a := New(time.Time{})
	const empty = `{"connect_ms":null,"reused":null,"upload_ms":null,"write_ok":null,"first_byte_ms":null,"first_event_ms":null,"raw_bytes":null,"wire_bytes":null,"compression_ms":null,"saved_bytes":null}`
	if got := encoded(t, a.Snapshot()); got != empty {
		t.Fatalf("empty report = %s", got)
	}
	ctx := a.Context(parent)
	cancel()
	if ctx.Value(key{}) != "synthetic-value" || ctx.Err() != context.Canceled {
		t.Fatal("lost parent context")
	}
	trace := httptrace.ContextClientTrace(ctx)
	trace.GetConn("synthetic.invalid:443")
	trace.WroteRequest(httptrace.WroteRequestInfo{Err: errors.New("synthetic-error")})
	trace.GotFirstResponseByte()
	r := a.Snapshot()
	if called != 1 || r.FirstByteMS == nil || httptrace.ContextClientTrace(parent) != previous {
		t.Fatal("trace composition failed")
	}
	if s := encoded(t, r); strings.Contains(s, "synthetic") {
		t.Fatalf("report retained trace input: %s", s)
	}
}

func TestSnapshotOwnership(t *testing.T) {
	a := New(time.Now())
	trace := httptrace.ContextClientTrace(a.Context(context.Background()))
	a.Sent(100, 20, time.Millisecond)
	planned := a.Snapshot()
	trace.GotConn(httptrace.GotConnInfo{Reused: true})
	trace.WroteRequest(httptrace.WroteRequestInfo{})
	a.FirstEvent()
	written := a.Snapshot()
	original := encoded(t, written)
	*written.RawBytes, *written.Reused, *written.SavedBytes, *written.FirstEventMS = 1, false, 0, -1
	if got := encoded(t, a.Snapshot()); got != original {
		t.Fatalf("caller changed attempt: %s", got)
	}
	a.Sent(9, 8, 0)
	if *planned.RawBytes != 100 || planned.SavedBytes != nil || planned.WriteOK != nil {
		t.Fatalf("old snapshot changed: %s", encoded(t, planned))
	}
}

func TestConcurrentTraceAndSnapshot(t *testing.T) {
	a := New(time.Now())
	a.Sent(4, 1, time.Millisecond)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for worker := 0; worker < 12; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			trace := httptrace.ContextClientTrace(a.Context(context.Background()))
			for i := 1; i <= 500; i++ {
				switch id % 4 {
				case 0:
					a.Sent(4*i, i, time.Duration(i)*time.Millisecond)
				case 1:
					trace.GetConn("synthetic.invalid:80")
					trace.GotConn(httptrace.GotConnInfo{Reused: i%2 == 0})
					var err error
					if i%3 == 0 {
						err = errors.New("write failed")
					}
					trace.WroteRequest(httptrace.WroteRequestInfo{Err: err})
				case 2:
					trace.GotFirstResponseByte()
					a.FirstEvent()
				case 3:
					r := a.Snapshot()
					if *r.RawBytes != 4*(*r.WireBytes) || int64(*r.WireBytes) != *r.CompressionMS {
						t.Errorf("mixed body plans: %+v", r)
						return
					}
					if (r.SavedBytes == nil) != (r.WriteOK == nil) {
						t.Error("inconsistent write status")
						return
					}
					if r.WriteOK != nil {
						want := 0
						if *r.WriteOK {
							want = 3 * (*r.WireBytes)
						}
						if *r.SavedBytes != want {
							t.Errorf("saved %d, want %d", *r.SavedBytes, want)
							return
						}
					}
					*r.WireBytes = -1
					if _, err := json.Marshal(r); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}(worker)
	}
	close(start)
	wg.Wait()
	r := a.Snapshot()
	if r.FirstByteMS == nil || r.FirstEventMS == nil || *r.WireBytes != 500 {
		t.Fatalf("lost concurrent updates: %s", encoded(t, r))
	}
}
