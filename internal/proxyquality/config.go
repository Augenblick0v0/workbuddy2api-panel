package proxyquality

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
)

// Deployment is never accepted from, or serialized to, the management API.
type Deployment struct {
	EngineConfig
	AdminIsolated bool `json:"admin_isolated"`
	// Explicit domestic-only opt-in when the gateway key is held exclusively
	// by trusted administrators. This is not network isolation.
	TrustGatewayKey bool   `json:"trust_gateway_key,omitempty"`
	ProfileVersion  string `json:"profile_version"`
	Download        bool   `json:"download"`
	DailyMiB        *int   `json:"daily_mib"`
	DailyEchoes     int    `json:"daily_echoes"`
}

var publicLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func LoadDeployment(path string) (Deployment, error) {
	var cfg Deployment
	invalid := errors.New("invalid quality registry")
	f, err := os.Open(path)
	if err != nil {
		return Deployment{}, invalid
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil || len(raw) > 64<<10 {
		return Deployment{}, invalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&cfg) != nil || dec.Decode(new(any)) != io.EOF || !publicLabel.MatchString(cfg.ProfileVersion) || len(cfg.Nodes) > 3 {
		return Deployment{}, invalid
	}
	if cfg.AdminIsolated == cfg.TrustGatewayKey || cfg.TrustGatewayKey && !cfg.Domestic {
		return Deployment{}, invalid
	}
	if cfg.Domestic {
		if len(cfg.Nodes) != 0 || cfg.DailyEchoes > 1200 || cfg.DailyMiB != nil && *cfg.DailyMiB > 60 {
			return Deployment{}, invalid
		}
		if cfg.DailyEchoes == 0 {
			cfg.DailyEchoes = 600
		}
		if cfg.DailyMiB == nil {
			mib := 30
			cfg.DailyMiB = &mib
		}
		// A private node and the public profile must never share live summaries.
		cfg.ProfileVersion = "cn:" + cfg.ProfileVersion
	} else if len(cfg.Nodes) == 0 {
		return Deployment{}, invalid
	}
	regions, hosts, ids := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, n := range cfg.Nodes {
		if n.ID == domesticID {
			return Deployment{}, invalid
		}
		origin, err := normalizeNodeOrigin(n.Origin)
		if err != nil {
			return Deployment{}, invalid
		}
		u, err := url.Parse(origin)
		if err != nil || u.Port() != "" && u.Port() != "443" || strings.ContainsAny(n.Origin, "?#") || strings.HasSuffix(u.Host, ":") {
			return Deployment{}, invalid
		}
		region := strings.ToLower(strings.TrimSpace(n.Region))
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		if region == "" || len(region) > 128 || strings.ContainsAny(n.Region, "\r\n\t") || host == "" || regions[region] || hosts[host] || ids[n.ID] || !publicLabel.MatchString(n.ID) || n.TokenFile == "" {
			return Deployment{}, invalid
		}
		regions[region], hosts[host], ids[n.ID] = true, true, true
	}
	if cfg.DailyEchoes < 0 || cfg.DailyEchoes > 1000000 || cfg.MaxMbps < 0 || cfg.MaxMbps > 100000 || cfg.DailyMiB != nil && (*cfg.DailyMiB < 0 || *cfg.DailyMiB > 1000000) {
		return Deployment{}, invalid
	}
	if cfg.MaxMbps == 0 {
		cfg.MaxMbps = 100
	}
	if cfg.DailyMiB != nil && *cfg.DailyMiB == 0 {
		cfg.Download = false
	}
	return cfg, nil
}

type ManagerInventory struct{ Manager *egress.Manager }

func (i ManagerInventory) Slots() map[string]uint64 {
	slots := i.Manager.Snapshot().Slots
	out := make(map[string]uint64, len(slots))
	for id, slot := range slots {
		out[id] = slot.TransportGeneration
	}
	return out
}
func (i ManagerInventory) Check(t Target) string { return i.Manager.QualityCheck(t.ID, t.Generation) }

func (cfg Deployment) Start(m *egress.Manager, path string) (*Service, func(), error) {
	engine, err := NewEngine(m, cfg.EngineConfig)
	if err != nil {
		return nil, nil, err
	}
	opts := Options{Path: path, ProfileVersion: cfg.ProfileVersion, Inventory: ManagerInventory{m}, Measurer: engine, Download: cfg.Download, DailyEchoes: cfg.DailyEchoes}
	if cfg.DailyMiB != nil {
		opts.DailyMiB = *cfg.DailyMiB
	}
	opts.Domestic = cfg.Domestic
	for _, n := range cfg.registeredNodes() {
		opts.Nodes = append(opts.Nodes, Node{ID: n.ID, Region: n.Region})
	}
	s, err := Open(opts)
	if err != nil {
		engine.Close()
		return nil, nil, err
	}
	return s, func() { _ = s.Close(); engine.Close() }, nil
}
