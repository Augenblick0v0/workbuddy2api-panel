package egress

import (
	"context"
	"testing"
)

func TestQualityDomesticRequests(t *testing.T) {
	for _, tt := range []struct {
		op                QualityOp
		mib               int
		method, url, span string
	}{
		{QualityEcho, 0, "HEAD", "https://www.baidu.com/favicon.ico", ""},
		{QualityExit, 0, "GET", "https://myip.ipip.net/", ""},
		{QualityDownload, 2, "GET", "https://cosbrowser-1253960454.cos.ap-shanghai.myqcloud.com/software/coscli/coscli-linux-amd64", "bytes=0-2097151"},
	} {
		c := QualityCall{SlotID: "private-slot", Node: QualityTarget{Domestic: true}, Op: tt.op, DownloadMiB: tt.mib}
		r, err := qualityRequest(context.Background(), c)
		if err != nil || r.URL.String() != tt.url || r.Method != tt.method || r.Header.Get("Range") != tt.span || r.Body != nil {
			t.Fatalf("unexpected %s request", tt.op)
		}
		for h := range r.Header {
			if h != "Accept-Encoding" && h != "User-Agent" && h != "Range" {
				t.Fatal("unexpected header", h)
			}
		}
		for _, mutate := range []func(*QualityCall){
			func(c *QualityCall) { c.Node.Origin = "https://example.invalid" },
			func(c *QualityCall) { c.RequestID = "id" },
			func(c *QualityCall) { c.Token = "not-a-token" },
			func(c *QualityCall) { c.DownloadMiB = 3 },
			func(c *QualityCall) { c.Op = "unknown" },
		} {
			bad := c
			mutate(&bad)
			if req, e := qualityRequest(context.Background(), bad); e == nil || req != nil {
				t.Fatal("invalid request accepted")
			}
		}
	}
}
