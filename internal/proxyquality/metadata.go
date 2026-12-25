package proxyquality

import (
	"encoding/json"
	"net/netip"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// SlotMetadata is the admin-confirmed, non-secret metadata kept per slot.
type SlotMetadata struct {
	Group     string   `json:"group"`
	Tags      []string `json:"tags"`
	ExpiresAt string   `json:"expires_at"`
	FixedIPs  []string `json:"fixed_ips"`
}

// MetadataRow is one normalized preview/commit row.
type MetadataRow struct {
	ID        string   `json:"id"`
	Group     string   `json:"group"`
	Tags      []string `json:"tags"`
	ExpiresAt string   `json:"expires_at"`
	FixedIPs  []string `json:"fixed_ips"`
}

// MetadataRequest is the POST /proxy-quality/metadata body (preview or commit).
type MetadataRequest struct {
	Preview          bool          `json:"preview"`
	ExpectedRevision int64         `json:"expected_revision"`
	OperationID      string        `json:"operation_id"`
	PreviewID        string        `json:"preview_id"`
	Rows             []MetadataRow `json:"rows"`
}

// MetadataRowView adds the preview difference marker to a normalized row.
type MetadataRowView struct {
	ID        string        `json:"id"`
	Group     string        `json:"group"`
	Tags      []string      `json:"tags"`
	ExpiresAt string        `json:"expires_at"`
	FixedIPs  []string      `json:"fixed_ips"`
	Action    string        `json:"action,omitempty"`
	Before    *SlotMetadata `json:"before,omitempty"`
}

// MetadataResponse is {preview_id,revision,rows}.
type MetadataResponse struct {
	PreviewID string            `json:"preview_id"`
	Revision  int64             `json:"revision"`
	Rows      []MetadataRowView `json:"rows"`
}

type metadataPreview struct {
	ID       string        `json:"id"`
	Revision int64         `json:"revision"`
	Rows     []MetadataRow `json:"rows"`
	At       time.Time     `json:"at"`
}

func emptySlotMetadata() SlotMetadata {
	return SlotMetadata{Tags: []string{}, FixedIPs: []string{}}
}

func (s *Service) loadSlotMetadata(tx *bolt.Tx, id string) SlotMetadata {
	var m SlotMetadata
	ok, err := getJSON(tx, bucketSlotMeta, id, &m)
	if err != nil || !ok {
		return emptySlotMetadata()
	}
	if m.Tags == nil {
		m.Tags = []string{}
	}
	if m.FixedIPs == nil {
		m.FixedIPs = []string{}
	}
	return m
}

func metadataEqual(a, b SlotMetadata) bool {
	if a.Group != b.Group || a.ExpiresAt != b.ExpiresAt {
		return false
	}
	if len(a.Tags) != len(b.Tags) || len(a.FixedIPs) != len(b.FixedIPs) {
		return false
	}
	for i := range a.Tags {
		if a.Tags[i] != b.Tags[i] {
			return false
		}
	}
	for i := range a.FixedIPs {
		if a.FixedIPs[i] != b.FixedIPs[i] {
			return false
		}
	}
	return true
}

func slotMetadataFromRow(r MetadataRow) SlotMetadata {
	return SlotMetadata{Group: r.Group, Tags: append([]string(nil), r.Tags...), ExpiresAt: r.ExpiresAt, FixedIPs: append([]string(nil), r.FixedIPs...)}
}

func isZeroSlotMetadata(m SlotMetadata) bool {
	return m.Group == "" && len(m.Tags) == 0 && m.ExpiresAt == "" && len(m.FixedIPs) == 0
}

// normalizeMetadataRows returns canonical rows without touching the store.
func normalizeMetadataRows(rows []MetadataRow) ([]MetadataRow, error) {
	if len(rows) == 0 {
		return nil, apiError(400, "rows_required")
	}
	if len(rows) > 500 {
		return nil, apiError(413, "metadata_too_large")
	}
	seen := make(map[string]bool, len(rows))
	out := make([]MetadataRow, 0, len(rows))
	for _, r := range rows {
		id := strings.TrimSpace(r.ID)
		if id == "" {
			return nil, apiError(400, "invalid_row")
		}
		if seen[id] {
			return nil, apiError(400, "duplicate_row")
		}
		seen[id] = true
		n := MetadataRow{ID: id, Group: strings.TrimSpace(r.Group)}
		tagSeen := make(map[string]bool)
		for _, t := range r.Tags {
			t = strings.TrimSpace(t)
			if t == "" || tagSeen[t] {
				continue
			}
			tagSeen[t] = true
			n.Tags = append(n.Tags, t)
		}
		if n.Tags == nil {
			n.Tags = []string{}
		}
		if strings.TrimSpace(r.ExpiresAt) != "" {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(r.ExpiresAt))
			if err != nil {
				return nil, apiError(400, "invalid_expires_at")
			}
			n.ExpiresAt = t.UTC().Format(time.RFC3339)
		}
		ipSeen := make(map[string]bool)
		for _, ip := range r.FixedIPs {
			ip = strings.TrimSpace(ip)
			if ip == "" {
				continue
			}
			addr, err := netip.ParseAddr(ip)
			if err != nil {
				return nil, apiError(400, "invalid_fixed_ip")
			}
			norm := addr.Unmap().String()
			if ipSeen[norm] {
				continue
			}
			ipSeen[norm] = true
			n.FixedIPs = append(n.FixedIPs, norm)
		}
		if n.FixedIPs == nil {
			n.FixedIPs = []string{}
		}
		sort.Strings(n.FixedIPs)
		out = append(out, n)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if len(raw) > 64*1024 {
		return nil, apiError(413, "metadata_too_large")
	}
	return out, nil
}

func (s *Service) requireKnownMetadataSlots(rows []MetadataRow) error {
	if s.opts.Inventory == nil {
		return nil
	}
	slots := s.opts.Inventory.Slots()
	for _, r := range rows {
		if _, ok := slots[r.ID]; !ok {
			return apiError(400, "unknown_slot")
		}
	}
	return nil
}

// A spreadsheet must not silently establish a new fixed-exit baseline.
// Only an explicit single-slot confirmation of the current observed set can.
func (s *Service) validateBaseline(tx *bolt.Tx, rows []MetadataRow, now time.Time) error {
	for _, row := range rows {
		cur := s.loadSlotMetadata(tx, row.ID)
		if strings.Join(cur.FixedIPs, "|") == strings.Join(row.FixedIPs, "|") {
			continue
		}
		if len(rows) != 1 {
			return apiError(400, "single_baseline_required")
		}
		if len(row.FixedIPs) == 0 {
			continue
		}
		if s.opts.Domestic {
			return apiError(400, "fixed_exit_requires_private_node")
		}
		var rec summaryRecord
		ok, err := getJSON(tx, bucketSummaries, row.ID, &rec)
		if err != nil {
			return err
		}
		rep := rec.Latest
		if !ok || !isCompletePrimaryReport(rep) || rep.Mode == Quick ||
			!reportValidForSummary(rep, s.currentSlots()[row.ID], s.currentProfileVersion(tx), s.primaryNodeID(tx)) ||
			now.Sub(rep.FinishedAt) > shareExitWindow || rep.FinishedAt.After(now) {
			return apiError(409, "fresh_report_required")
		}
		observed := make(map[string]bool)
		for _, x := range rep.Exits {
			if x.Count > 0 {
				observed[x.IP] = true
			}
		}
		if len(observed) != len(row.FixedIPs) {
			return apiError(409, "exit_set_changed")
		}
		for _, ip := range row.FixedIPs {
			if !observed[ip] {
				return apiError(409, "exit_set_changed")
			}
		}
	}
	return nil
}

func (s *Service) metadataRowViews(tx *bolt.Tx, rows []MetadataRow) []MetadataRowView {
	out := make([]MetadataRowView, 0, len(rows))
	for _, r := range rows {
		cur := s.loadSlotMetadata(tx, r.ID)
		nv := slotMetadataFromRow(r)
		v := MetadataRowView{
			ID: r.ID, Group: r.Group, Tags: append([]string{}, r.Tags...),
			ExpiresAt: r.ExpiresAt, FixedIPs: append([]string{}, r.FixedIPs...),
		}
		switch {
		case metadataEqual(cur, nv):
			v.Action = "unchanged"
		case isZeroSlotMetadata(nv):
			v.Action = "clear"
		default:
			v.Action = "set"
		}
		if !metadataEqual(cur, nv) {
			bc := cur
			v.Before = &bc
		}
		out = append(out, v)
	}
	return out
}

func metadataRowsEqual(a, b []MetadataRow) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Group != b[i].Group || a[i].ExpiresAt != b[i].ExpiresAt {
			return false
		}
		if len(a[i].Tags) != len(b[i].Tags) || len(a[i].FixedIPs) != len(b[i].FixedIPs) {
			return false
		}
		for j := range a[i].Tags {
			if a[i].Tags[j] != b[i].Tags[j] {
				return false
			}
		}
		for j := range a[i].FixedIPs {
			if a[i].FixedIPs[j] != b[i].FixedIPs[j] {
				return false
			}
		}
	}
	return true
}

// Metadata implements POST /proxy-quality/metadata. preview=true returns a
// short-lived preview id and a per-row difference; a commit re-checks the
// metadata revision, preview content and row set before applying atomically.
func (s *Service) Metadata(req MetadataRequest) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, apiError(503, "unavailable")
	}
	if strings.TrimSpace(req.OperationID) == "" {
		return nil, apiError(400, "operation_id_required")
	}
	if len(req.OperationID) > 128 {
		return nil, apiError(400, "operation_id_too_long")
	}
	now := s.now().UTC()
	hash := shortHash(req)
	var out MetadataResponse
	err := s.db.Update(func(tx *bolt.Tx) error {
		if rec, ok := s.lookupOperation(tx, req.OperationID, "metadata", hash, now); ok {
			return json.Unmarshal(rec.Response, &out)
		}
		if err := s.operationConflict(tx, req.OperationID, "metadata", hash, now); err != nil {
			return err
		}
		rev := metaInt(tx, "metadata_revision")
		if req.ExpectedRevision != rev {
			return apiError(409, "metadata_revision_conflict")
		}
		if req.Preview {
			rows, err := normalizeMetadataRows(req.Rows)
			if err != nil {
				return err
			}
			if err := s.requireKnownMetadataSlots(rows); err != nil {
				return err
			}
			if err := s.validateBaseline(tx, rows, now); err != nil {
				return err
			}
			previewID := randomToken("mp-")
			p := metadataPreview{ID: previewID, Revision: rev, Rows: rows, At: now}
			if err := putJSON(tx, bucketMetadataPreviews, previewID, p); err != nil {
				return err
			}
			out = MetadataResponse{PreviewID: previewID, Revision: rev, Rows: s.metadataRowViews(tx, rows)}
			raw, err := json.Marshal(out)
			if err != nil {
				return err
			}
			return s.storeOperation(tx, req.OperationID, "metadata", hash, raw, now)
		}

		if strings.TrimSpace(req.PreviewID) == "" {
			return apiError(400, "preview_id_required")
		}
		var p metadataPreview
		ok, err := getJSON(tx, bucketMetadataPreviews, req.PreviewID, &p)
		if err != nil {
			return err
		}
		if !ok {
			return apiError(409, "preview_invalid")
		}
		if now.Sub(p.At.UTC()) > metadataPreviewLifetime {
			_ = tx.Bucket([]byte(bucketMetadataPreviews)).Delete([]byte(req.PreviewID))
			return apiError(409, "preview_expired")
		}
		if p.Revision != rev {
			return apiError(409, "preview_stale")
		}
		rows := p.Rows
		if len(req.Rows) > 0 {
			norm, err := normalizeMetadataRows(req.Rows)
			if err != nil {
				return err
			}
			if !metadataRowsEqual(norm, p.Rows) {
				return apiError(409, "preview_mismatch")
			}
			rows = norm
		}
		if err := s.requireKnownMetadataSlots(rows); err != nil {
			return err
		}
		if err := s.validateBaseline(tx, rows, now); err != nil {
			return err
		}
		for _, r := range rows {
			m := slotMetadataFromRow(r)
			if isZeroSlotMetadata(m) {
				if err := tx.Bucket([]byte(bucketSlotMeta)).Delete([]byte(r.ID)); err != nil {
					return err
				}
				continue
			}
			if err := putJSON(tx, bucketSlotMeta, r.ID, m); err != nil {
				return err
			}
		}
		newRev := rev + 1
		if err := metaPutInt(tx, "metadata_revision", newRev); err != nil {
			return err
		}
		_ = tx.Bucket([]byte(bucketMetadataPreviews)).Delete([]byte(req.PreviewID))
		out = MetadataResponse{PreviewID: req.PreviewID, Revision: newRev, Rows: s.metadataRowViews(tx, rows)}
		raw, err := json.Marshal(out)
		if err != nil {
			return err
		}
		return s.storeOperation(tx, req.OperationID, "metadata", hash, raw, now)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
