package server

import (
	"strings"
	"testing"
)

func TestClassifyChat(t *testing.T) {
	const text = `{"messages":[{"content":"中文 image_url"},{"content":null}],"tools":[{"description":"abc"}]}`
	for _, limit := range []int{256, 256 << 10} {
		for _, delta := range []int{-1, 0, 1} {
			b := []byte(text + strings.Repeat(" ", limit+delta-len(text)))
			c, e := classifyChat(b, int64(limit))
			if e != nil || c.Bytes != int64(len(b)) || c.HasImage || c.RequireHigh != (delta > 0) {
				t.Fatalf("delta %d: %+v %v", delta, c, e)
			}
		}
	}
	for _, v := range []string{`"https://example.invalid/i"`, `{"url":"data:image/png;base64,QQ=="}`} {
		b := []byte(`{"messages":[{"role":"system","content":"intro"},{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":` + v + `}]},{"role":"user","content":"now"}]}`)
		c, e := classifyChat(b, 262144)
		if e != nil || !c.HasImage || !c.RequireHigh {
			t.Fatal(c, e)
		}
	}
	for _, bad := range []string{`{`, `{"messages":[{"content":{}}]}`, `{"messages":[{"content":[{}]}]}`} {
		if _, e := classifyChat([]byte(bad), 262144); e == nil {
			t.Fatal(bad)
		}
	}
}
