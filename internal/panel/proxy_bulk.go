package panel

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
)

type bulkRequest struct {
	Preview     *bool    `json:"preview"`
	Revision    *uint64  `json:"expected_revision"`
	OperationID string   `json:"operation_id"`
	Action      string   `json:"action"`
	IDs         []string `json:"ids"`
	PreviewID   string   `json:"preview_id,omitempty"`
}
type bulkPreview struct {
	fingerprint string
	until       time.Time
}
type bulkBlock struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}
type bulkResult struct {
	PreviewID string      `json:"preview_id,omitempty"`
	Revision  uint64      `json:"revision"`
	Affected  []string    `json:"affected"`
	Bindings  int         `json:"bindings"`
	Blocked   []bulkBlock `json:"blocked"`
}

func (in bulkRequest) valid() bool {
	if in.Preview == nil || in.Revision == nil || *in.Revision >= maxSafeInteger || len(in.IDs) == 0 || len(in.IDs) > 500 || strings.TrimSpace(in.OperationID) == "" || len(in.OperationID) > 128 || *in.Preview != (in.PreviewID == "") {
		return false
	}
	switch in.Action {
	case "enable", "disable", "high", "low", "delete":
	default:
		return false
	}
	sort.Strings(in.IDs)
	for i, id := range in.IDs {
		if id == "" || i > 0 && id == in.IDs[i-1] {
			return false
		}
	}
	return true
}
func (in bulkRequest) assess(c *egress.Config, inUse func(string) bool) bulkResult {
	out := bulkResult{Revision: c.Revision, Affected: []string{}, Blocked: []bulkBlock{}}
	bindings := map[string]int{}
	for _, slot := range c.Bindings {
		bindings[slot]++
	}
	for _, id := range in.IDs {
		_, ok := c.Slots[id]
		code := ""
		switch {
		case !ok:
			code = "not_found"
		case in.Action == "delete" && bindings[id] > 0:
			code = "has_bindings"
		case in.Action == "delete" && inUse != nil && inUse(id):
			code = "in_use"
		}
		out.Bindings += bindings[id]
		if code != "" {
			out.Blocked = append(out.Blocked, bulkBlock{id, code})
		} else {
			out.Affected = append(out.Affected, id)
		}
	}
	return out
}
func (p *Panel) proxyBulk(w http.ResponseWriter, r *http.Request) {
	var in bulkRequest
	if !qualityDecode(w, r, &in) {
		return
	}
	if !in.valid() {
		proxyError(w, 400, "invalid_bulk_request")
		return
	}
	// Only the operation intent is durable. The one-time preview is process-local.
	intent := in
	intent.Preview = nil
	intent.PreviewID = ""
	fp := opFingerprint("bulk", intent)
	p.bulkMu.Lock()
	defer p.bulkMu.Unlock()
	if !*in.Preview && p.replayProxyOp(w, in.OperationID, fp) {
		return
	}
	m := p.cfg.Egress
	c := m.Snapshot()
	if *in.Revision != c.Revision {
		proxyError(w, 409, "revision_conflict")
		return
	}
	now := time.Now()
	for id, pv := range p.bulkPreviews {
		if !now.Before(pv.until) {
			delete(p.bulkPreviews, id)
		}
	}
	if *in.Preview {
		out := in.assess(&c, m.InUse)
		if len(out.Blocked) == 0 {
			if len(p.bulkPreviews) >= 256 {
				proxyError(w, 429, "preview_limit")
				return
			}
			var nonce [24]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				proxyError(w, 503, "preview_unavailable")
				return
			}
			out.PreviewID = hex.EncodeToString(nonce[:])
			if p.bulkPreviews == nil {
				p.bulkPreviews = make(map[string]bulkPreview)
			}
			p.bulkPreviews[out.PreviewID] = bulkPreview{fp, now.Add(5 * time.Minute)}
		}
		writeJSON(w, 200, out)
		return
	}
	pv, ok := p.bulkPreviews[in.PreviewID]
	if !ok || pv.fingerprint != fp {
		proxyError(w, 409, "preview_invalid")
		return
	}
	var out bulkResult
	_, err := m.Update(*in.Revision, func(c *egress.Config) error {
		// A revision pins all slot generations and bindings. Manager.Update itself
		// verifies in-use deletes while holding its lock; do not re-enter InUse here.
		out = in.assess(c, nil)
		if len(out.Blocked) > 0 {
			return &egress.EgressError{Code: "revision_conflict", Stage: "bulk"}
		}
		for _, id := range in.IDs {
			slot := c.Slots[id]
			switch in.Action {
			case "enable", "disable":
				slot.Enabled = in.Action == "enable"
			case "high", "low":
				slot.SpeedTier = in.Action
			case "delete":
				delete(c.Slots, id)
				delete(c.ProbeResults, id)
				continue
			}
			c.Slots[id] = slot
		}
		out.Revision++
		return saveProxyOp(c, in.OperationID, fp, 200, out)
	})
	if err != nil {
		proxyFailure(w, err)
		return
	}
	delete(p.bulkPreviews, in.PreviewID)
	writeJSON(w, 200, out)
}
