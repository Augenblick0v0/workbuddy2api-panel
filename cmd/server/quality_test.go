package main

import (
	"encoding/json"
	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
	pq "github.com/linguo2625469/workbuddy2api-panel/internal/proxyquality"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQualityStartup(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	db := filepath.Join(dir, "proxy_quality.db")
	m, err := egress.Open(filepath.Join(dir, "proxies.json"), egress.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "registry.json")
	token := filepath.Join(dir, "secret")
	if err := os.WriteFile(token, []byte("synthetic-node-only"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := pq.Deployment{EngineConfig: pq.EngineConfig{Nodes: []pq.NodeConfig{{ID: "n", Region: "north", Origin: "https://node.invalid", TokenFile: token}}}, ProfileVersion: "fixture", AdminIsolated: true, Download: true}
	write := func(v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(f, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	disabled := func(path string, key bool) {
		t.Helper()
		r := startQuality(path, state, m, key)
		defer r.close()
		if r.service != nil || r.sink != nil {
			t.Fatal("not disabled")
		}
		if _, err := os.Stat(db); !os.IsNotExist(err) {
			t.Fatal("unconfigured created store")
		}
	}
	disabled("", true)
	disabled(f, true)
	write(cfg)
	disabled(f, false)
	bad := cfg
	bad.AdminIsolated = false
	write(bad)
	disabled(f, true)
	bad.TrustGatewayKey = true
	write(bad)
	disabled(f, true) // trusted gateway mode must not enable private nodes
	write(pq.Deployment{EngineConfig: pq.EngineConfig{Domestic: true}, ProfileVersion: "domestic-v1", TrustGatewayKey: true})
	disabled(f, false)
	trusted := startQuality(f, filepath.Join(t.TempDir(), "state.json"), m, true)
	defer trusted.close()
	if trusted.service == nil || trusted.sink == nil {
		t.Fatal("explicit trusted domestic registry disabled")
	}
	bad = cfg
	bad.CityDB = filepath.Join(dir, "absent")
	write(bad)
	disabled(f, true)
	bad = cfg
	bad.Nodes = append(bad.Nodes, pq.NodeConfig{ID: "n2", Region: "north", Origin: "https://b.invalid", TokenFile: token})
	write(bad)
	disabled(f, true)
	for _, v := range []string{"http://node.invalid", "https://node.invalid:10443", "https://node.invalid/foo", "https://node.invalid?x"} {
		cfg.Nodes[0].Origin = v
		write(cfg)
		disabled(f, true)
	}
	cfg.Nodes[0].Origin = "https://node.invalid:443"
	write(cfg)
	r := startQuality(f, state, m, true)
	defer r.close()
	if r.service == nil || r.sink == nil {
		t.Fatal("disabled valid config")
	}
	if second := startQuality(f, state, m, true); second.service != nil {
		second.close()
		t.Fatal("second writer")
	}
	v, err := r.service.Overview()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(v)
	for _, s := range []string{"node.invalid", "synthetic-node-only", "secret", `"geo":true`, `"deep":true`} {
		if strings.Contains(string(b), s) {
			t.Fatalf("unexpected %q", s)
		}
	}
	r.close()
	cfg.ProfileVersion = "new"
	cfg.Download = false
	write(cfg)
	r = startQuality(f, state, m, true)
	defer r.close()
	if r.service == nil {
		t.Fatal("reopen")
	}
	v, err = r.service.Overview()
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(v)
	if strings.Contains(string(b), `"download":true`) || !strings.Contains(string(b), `"profile_version":"new`) {
		t.Fatal(string(b))
	}
}
