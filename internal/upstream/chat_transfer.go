package upstream

import (
	"context"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/bodycodec"
	"github.com/linguo2625469/workbuddy2api-panel/internal/bodymemo"
	"github.com/linguo2625469/workbuddy2api-panel/internal/timings"
	"net/http"
	"time"
)

type chatCompression struct{ minBytes, savings int }

func (c *Client) SetChatCompression(enabled bool, minBytes, savings int) {
	if !enabled {
		c.compression.Store(nil)
		return
	}
	c.compression.Store(&chatCompression{minBytes, savings})
}

type transferKey struct{}
type transfer struct {
	memo  *bodymemo.Memo
	clock *timings.Attempt
}

func WithTransfer(ctx context.Context, memo *bodymemo.Memo, clock *timings.Attempt) context.Context {
	return context.WithValue(clock.Context(ctx), transferKey{}, transfer{memo, clock})
}
func (c *Client) outboundBody(ctx context.Context, a *auth.Auth, body []byte, meta ChatMeta) ([]byte, bool) {
	tr, _ := ctx.Value(transferKey{}).(transfer)
	cli := c.chatIdentityProfileFor(a).BodyGzip
	realm, uid, global := a.Realm(), a.UID, c.globalOn(a)
	build := func(src []byte) []byte {
		data := c.prepareBody(src, realm, uid, meta.ConversationID)
		if global {
			data = ensureConsoleSystem(data)
		}
		if cli {
			data = cliJSON(data)
		}
		return data
	}
	var prepared []byte
	if tr.memo != nil {
		scope := fmt.Sprintf("%q %q %q %t %t %t %d", realm, uid, meta.ConversationID, global, cli, c.SanitizeFingerprints.Load(), c.effortRevision.Load())
		prepared = tr.memo.Prepare(body, scope, build)
	} else {
		prepared = build(body)
	}
	raw := len(prepared)
	start := time.Now()
	compressed := false
	if cli {
		prepared = gzipCLI(prepared)
		compressed = true
	} else if cfg := c.compression.Load(); cfg != nil && meta.APIRequest {
		prepared, compressed = bodycodec.Encode(prepared, cfg.minBytes, cfg.savings)
	}
	if tr.clock != nil {
		tr.clock.Sent(raw, len(prepared), time.Since(start))
	}
	return prepared, compressed
}
func decodeChatResponse(resp *http.Response) error {
	if resp.Uncompressed {
		limited, err := bodycodec.Decode(resp.Body, "identity", 256<<20)
		if err != nil {
			return err
		}
		resp.Body = limited
		return nil
	}
	if resp.Header.Get("Content-Encoding") == "" {
		return nil
	}
	decoded, err := bodycodec.Decode(resp.Body, resp.Header.Get("Content-Encoding"), 256<<20)
	if err != nil {
		return fmt.Errorf("decode chat response: %w", err)
	}
	resp.Body = decoded
	resp.ContentLength = -1
	resp.Uncompressed = true
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	return nil
}
