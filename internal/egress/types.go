// Package egress owns durable account routes and fail-closed outbound transports.
// Its snapshots contain secrets and must never be serialized to management APIs.
package egress

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const (
	SpeedHigh = "high"
	SpeedLow  = "low"
)

// SpeedTier is an operator label, not a transport parameter. Empty legacy slots are low.
type Slot struct {
	SpeedTier           string `json:"speed_tier,omitempty"`
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Enabled             bool   `json:"enabled"`
	Scheme              string `json:"scheme"`
	Host                string `json:"host"`
	Port                int    `json:"port"`
	Username            string `json:"username,omitempty"`
	Password            string `json:"password,omitempty"`
	TransportGeneration uint64 `json:"transport_generation"`
}
type ProbeResult struct {
	SlotID       string    `json:"slot_id"`
	Generation   uint64    `json:"generation"`
	IP           string    `json:"ip,omitempty"`
	LatencyMS    int64     `json:"latency_ms"`
	CheckedAt    time.Time `json:"probed_at"`
	SuccessfulAt time.Time `json:"last_success_at,omitempty"`
	Status       string    `json:"status"`
	ErrorCode    string    `json:"error_code,omitempty"`
	IPStatus     string    `json:"ip_status,omitempty"`
	IPCheckedAt  time.Time `json:"ip_checked_at,omitempty"`
	HTTPSStatus  string    `json:"https_status,omitempty"`
	ErrorStage   string    `json:"error_stage,omitempty"`
	ErrorReason  string    `json:"error_reason,omitempty"`
	ProxyStatus  int       `json:"proxy_status,omitempty"`
	VerifiedIP   string    `json:"verified_ip,omitempty"`
	// WBTargets records the WorkBuddy reachability legs of a workbuddy-mode
	// probe. Absent on legacy probes and on results saved by older builds.
	WBTargets []WBTargetResult `json:"wb_targets,omitempty"`
}

// WBTargetResult is one WorkBuddy reachability leg. Any HTTP answer from the
// realm's site (including 401/403/404, e.g. a WAF page) counts as reachable;
// only transport failures (DNS, connect, TLS, timeout) do not.
type WBTargetResult struct {
	Realm      string `json:"realm"`
	URL        string `json:"url,omitempty"`
	Status     string `json:"status"`
	HTTPStatus int    `json:"http_status,omitempty"`
	ErrorCode  string `json:"error_code,omitempty"`
	LatencyMS  int64  `json:"latency_ms,omitempty"`
}
type Config struct {
	SchemaVersion int               `json:"schema_version"`
	Revision      uint64            `json:"revision"`
	NextSlotSeq   uint64            `json:"next_slot_seq"`
	Slots         map[string]Slot   `json:"slots"`
	Bindings      map[string]string `json:"bindings"`
	// PendingAccounts durably holds an OAuth credential/binding transition.
	// Management binding edits never clear it; OAuth finalization does so.
	PendingAccounts map[string]bool            `json:"pending_accounts,omitempty"`
	ProbeResults    map[string]ProbeResult     `json:"probe_results"`
	Operations      map[string]json.RawMessage `json:"operations,omitempty"`
}
type Resolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

// StoreHooks injects filesystem failures in local tests only; never expose through management APIs.
type StoreHooks struct {
	Rename func(string, string) error
	Sync   func(*os.File) error
}
type Options struct {
	StoreHooks    *StoreHooks
	BaseTransport *http.Transport
	// IsolateAccountConnections separates account RPC/SSE connection pools.
	// OAuth and probes still use their pre-identity slot-generation pool.
	// False preserves the original slot-level connection reuse policy.
	IsolateAccountConnections bool
	AllowedCIDRs              []string
	ProbeURL                  string
	ProbeHTTPSURL             string // Test-only dual-phase override; never accepted by the management API.
	// ProbeMode picks the probe gate: "" / "workbuddy" gate on WorkBuddy
	// reachability (realm-aware; the exit-IP lookup stays informational),
	// "legacy" keeps the exit-IP gate of earlier versions.
	ProbeMode string
	// WBCNTarget / WBGlobalTarget override the two WorkBuddy reachability legs.
	WBCNTarget     string
	WBGlobalTarget string
	Resolver       Resolver
	// FailureCooldown bounds a transport-fault pause. Zero uses 15 seconds.
	// It is a process policy, not persisted or writable via management APIs.
	FailureCooldown time.Duration
}
type EgressError struct {
	Code        string `json:"code"`
	SlotID      string `json:"slot_id,omitempty"`
	Generation  uint64 `json:"generation,omitempty"`
	Stage       string `json:"stage,omitempty"`
	RetryAfter  int    `json:"retry_after,omitempty"`
	Sent        bool   `json:"sent"`
	ProxyStatus int    `json:"proxy_status,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func (e *EgressError) Error() string { return "egress: " + e.Code }
func HTTPStatus(err error) int {
	var e *EgressError
	if !errors.As(err, &e) {
		return 502
	}
	switch e.Code {
	case "revision_conflict", "oauth_proxy_changed", "proxy_in_use", "operation_limit":
		return 409
	case "proxy_store_failed":
		return 500
	case "proxy_speed_mismatch", "proxy_high_speed_unavailable", "proxy_unavailable", "proxy_waf_blocked", "proxy_route_required", "proxy_account_transition":
		return 503
	case "proxy_timeout", "upstream_timeout":
		return 504
	case "proxy_invalid_config":
		return 400
	default:
		return 502
	}
}

type RouteStatus struct {
	State      string `json:"state"`
	SlotID     string `json:"slot_id,omitempty"`
	RouteKey   string `json:"route_key"`
	Generation uint64 `json:"generation"`
	RetryAfter int    `json:"retry_after,omitempty"`
}
type generation struct {
	transport      *http.Transport
	refs           int
	callers        atomic.Int64
	retired        bool
	slotID         string
	slotGeneration uint64
	accountUID     string
	accountBound   bool
	lastUsed       uint64
}
type RouteHandle struct {
	SlotID       string
	Generation   uint64
	RouteKey     string
	manager      *Manager
	transportKey string
	accountUID   string // empty for pre-identity OAuth ResolveSlot handles
	release      sync.Once
	released     atomic.Bool
}

func (h *RouteHandle) Release() {
	if h == nil || h.manager == nil {
		return
	}
	h.release.Do(func() { h.released.Store(true); h.manager.releaseRef(h.transportKey, true) })
}

type speedContextKey struct{}

// RequireHighSpeed scopes the admission rule to this chat attempt only.
func RequireHighSpeed(ctx context.Context) context.Context {
	return context.WithValue(ctx, speedContextKey{}, true)
}
func RequiresHighSpeed(ctx context.Context) bool {
	return ctx.Value(speedContextKey{}) == true
}

type routeContextKey struct{}

func WithRoute(ctx context.Context, h *RouteHandle) context.Context {
	return context.WithValue(ctx, routeContextKey{}, h)
}

type runtimeState struct {
	unavailable map[string]time.Time
	waf         map[string]time.Time
}
type Manager struct {
	observations atomic.Pointer[runtimeState]
	mu           sync.Mutex
	path         string
	opts         Options
	snapshot     atomic.Pointer[Config]
	allowed      []*net.IPNet
	transports   map[string]*generation
	qualityInUse map[string]int
	accountPools map[string]string
	poolSequence uint64
	poolClock    uint64
	unavailable  map[string]time.Time
	waf          map[string]time.Time
}
