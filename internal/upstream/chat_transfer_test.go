package upstream

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/bodymemo"
	"github.com/linguo2625469/workbuddy2api-panel/internal/timings"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTransferRoundTrip(t *testing.T) {
	c := New()
	a := &auth.Auth{UID: "sample"}
	meta := ChatMeta{APIRequest: true, ConversationID: "test"}
	src := []byte(fmt.Sprintf(`{"model":"test","messages":[{"role":"user","content":"%s"}],"tools":[{"type":"function","function":{"name":"weather"}}],"response_format":{"type":"json_object"}}`, strings.Repeat("ABC", 2000)))
	want := c.prepareBody(src, a.Realm(), a.UID, meta.ConversationID)
	var memo bodymemo.Memo
	for _, enabled := range []bool{false, true, false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var rd io.Reader = r.Body
			if (r.Header.Get("Content-Encoding") == "gzip") != enabled {
				t.Error("wrong encoding")
			}
			if enabled {
				z, e := gzip.NewReader(r.Body)
				if e != nil {
					t.Error(e)
					return
				}
				defer z.Close()
				rd = z
			}
			got, e := io.ReadAll(rd)
			if e != nil || !bytes.Equal(got, want) {
				t.Errorf("changed body: %v", e)
			}
			fmt.Fprintln(w, "data: [DONE]")
		}))
		c.ChatBaseCN = srv.URL
		c.SetChatCompression(enabled, 1024, 10)
		clock := timings.New(time.Now())
		ctx := WithTransfer(context.Background(), &memo, clock)
		rc, status, _, err := c.ChatStreamContext(ctx, a, src, "", meta)
		if err != nil || status != 200 {
			t.Fatalf("%v %v", status, err)
		}
		io.Copy(io.Discard, rc)
		rc.Close()
		srv.Close()
	}
}
func BenchmarkPayloadRetry(b *testing.B) {
	for _, size := range []int{1, 5} {
		for _, cached := range []bool{false, true} {
			b.Run(fmt.Sprintf("%dMiB/reuse=%t", size, cached), func(b *testing.B) {
				c := New()
				a := &auth.Auth{UID: "sample"}
				src := []byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"%s"}]}`, strings.Repeat("a", size<<20)))
				meta := ChatMeta{APIRequest: true}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					var memo bodymemo.Memo
					ctx := WithTransfer(context.Background(), &memo, timings.New(time.Now()))
					for j := 0; j < 3; j++ {
						if cached {
							c.outboundBody(ctx, a, src, meta)
						} else {
							c.prepareBody(src, a.Realm(), a.UID, meta.ConversationID)
						}
					}
					memo.Reset()
				}
			})
		}
	}
}
