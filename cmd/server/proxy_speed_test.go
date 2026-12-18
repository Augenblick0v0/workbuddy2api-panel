package main

import (
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"os"
	"path/filepath"
	"testing"
)

func TestSpeedConfig(t *testing.T) {
	c, e := ParseConfig([]byte(`{}`))
	if e != nil || c.Pool.ProxySpeedRouting || c.Pool.ProxyLargeBodyKiB != 256 {
		t.Fatal(e)
	}
	for _, v := range []string{"-1", "0", "null", "1.5", "9007199254740992"} {
		if _, e := ParseConfig([]byte(`{"pool":{"proxy_large_body_kib":` + v + `}}`)); e == nil {
			t.Fatal(v)
		}
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if e := os.WriteFile(path, []byte(`{"pool":{"expiry_strategy":"strict"}}`), 0600); e != nil {
		t.Fatal(e)
	}
	p := pool.New("")
	defer p.Close()
	up := upstream.New()
	sch := scheduler.New(scheduler.Config{Pool: p, Upstream: up})
	live := livecfg.New(livecfg.Snapshot{})
	save := func(body string) error { _, err := saveConfig([]byte(body), path, live, p, up, sch); return err }
	if e := save(`{"pool":{"proxy_speed_routing":true,"proxy_large_body_kib":32}}`); e != nil {
		t.Fatal(e)
	}
	if save(`{"pool":{"proxy_large_body_kib":0}}`) == nil {
		t.Fatal("accepted 0")
	}
	if s := live.Load(); !s.ProxySpeedRouting || s.ProxyLargeBodyBytes != 32768 {
		t.Fatal("bad hot apply")
	}
	raw, _ := os.ReadFile(path)
	c, e = ParseConfig(raw)
	if e != nil || c.Pool.ExpiryStrategy != "strict" || !c.Pool.ProxySpeedRouting || c.Pool.ProxyLargeBodyKiB != 32 {
		t.Fatal("bad persistence", e)
	}
}
