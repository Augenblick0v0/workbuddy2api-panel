// Package proxyquality owns diagnostics, not account routing. Public records here
// must never include raw proxy credentials, request headers or target URLs.
package proxyquality

import (
	"context"
	"time"
)

const (
	Quick         = "quick"
	Standard      = "standard"
	Deep          = "deep"
	MethodVersion = "v1"
)

type Target struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
}

type CreateRequest struct {
	OperationID    string   `json:"operation_id"`
	Mode           string   `json:"mode"`
	ProfileVersion string   `json:"profile_version"`
	Targets        []Target `json:"targets"`
	Download       bool     `json:"download"`
}

// A Node is a public descriptor. Runtime network addresses and credentials belong
// only to the private, immutable engine registry, keyed by ID.
type Node struct {
	ID     string `json:"id"`
	Region string `json:"region"`
}

type Sample struct {
	Index      int     `json:"index"`
	Stage      string  `json:"stage"`
	Code       string  `json:"code,omitempty"`
	HTTPStatus int     `json:"http_status,omitempty"`
	ElapsedMS  float64 `json:"elapsed_ms"`
	IP         string  `json:"ip,omitempty"`
	OK         bool    `json:"ok"`
}

type Exit struct {
	LocationHint string `json:"location_hint,omitempty"`
	IP           string `json:"ip"`
	Count        int    `json:"count"`
	Country      string `json:"country,omitempty"`
	CountryCode  string `json:"country_code,omitempty"`
	City         string `json:"city,omitempty"`
	Timezone     string `json:"timezone,omitempty"`
	ASN          uint32 `json:"asn,omitempty"`
	Organization string `json:"organization,omitempty"`
	ISP          string `json:"isp,omitempty"`
	NetworkType  string `json:"network_type,omitempty"`
	Source       string `json:"source,omitempty"`
	DatabaseDate string `json:"database_date,omitempty"`
}

type Latency struct {
	Median *float64 `json:"median"`
	MAD    *float64 `json:"mad"`
	Mean   *float64 `json:"mean"`
	Min    *float64 `json:"min"`
	Max    *float64 `json:"max"`
}

type DownloadResult struct {
	State     string   `json:"state"`
	Bytes     int64    `json:"bytes"`
	ElapsedMS float64  `json:"elapsed_ms"`
	Mbps      *float64 `json:"mbps"`
	IP        string   `json:"ip,omitempty"`
}

type Score struct {
	Score   *int           `json:"score"`
	Grade   string         `json:"grade"`
	Parts   map[string]int `json:"parts"` // success, latency, stability, speed
	Cap     *int           `json:"cap"`
	Missing []string       `json:"missing"`
}

type Report struct {
	ReportID       string         `json:"report_id"`
	SlotID         string         `json:"slot_id"`
	Generation     uint64         `json:"generation"`
	JobID          string         `json:"job_id"`
	RunSeq         uint64         `json:"run_seq"`
	Mode           string         `json:"mode"`
	NodeID         string         `json:"node_id"`
	ProfileVersion string         `json:"profile_version"`
	MethodVersion  string         `json:"method_version"`
	StartedAt      time.Time      `json:"started_at"`
	FinishedAt     time.Time      `json:"finished_at"`
	State          string         `json:"state"`
	Verdict        string         `json:"verdict"`
	Planned        int            `json:"planned"`
	Attempted      int            `json:"attempted"`
	Success        int            `json:"success"`
	Skipped        int            `json:"skipped"`
	LatencyMS      Latency        `json:"latency_ms"`
	Download       DownloadResult `json:"download"`
	Exits          []Exit         `json:"exits"`
	Samples        []Sample       `json:"samples,omitempty"`
	Quality        Score          `json:"quality"`
	Warnings       []string       `json:"warnings"`
}

// A Measurement covers ONE node. Deep jobs execute primary then two peers.
// The scheduler owns sequence IDs, reservation, admission callbacks and timeouts.
// The engine must call Admit just before each network operation (0=echo,
// positive=download body bytes); release on all exits. An error forbids sending.
type Measurement struct {
	Target      Target
	NodeID      string
	Mode        string
	DownloadMiB int
	Admit       func(ctx context.Context, bytes int64) (release func(), err error)
}
type Measurer interface {
	Measure(context.Context, Measurement) Report
}

// Slots returns IDs and generations of existing slots, including disabled ones.
// Check returns an empty string only when an enabled current slot can be used.
type Inventory interface {
	Slots() map[string]uint64
	Check(Target) string
}

type BusinessEvent struct {
	Target  Target
	At      time.Time
	Outcome string // success, failure, canceled, unknown
}
type BusinessSink interface{ Observe(BusinessEvent) }
