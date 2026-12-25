package proxyquality

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// SlotSummary is one entry of overview.slot_summaries. Latest/LatestAttempt/
// Quick are compact Reports (no samples).
type SlotSummary struct {
	Generation  uint64          `json:"generation"`
	Latest      *Report         `json:"latest"`
	LastAttempt *Report         `json:"last_attempt"`
	Quick       *Report         `json:"quick"`
	Business    BusinessSummary `json:"business"`
	Metadata    SlotMetadata    `json:"metadata"`
}

type summaryRecord struct {
	Generation  uint64  `json:"generation"`
	Latest      *Report `json:"latest,omitempty"`
	LastAttempt *Report `json:"last_attempt,omitempty"`
	Quick       *Report `json:"quick,omitempty"`
}

// storedReport is the private report shape: the public Report plus same-round
// peer results. Reports are only ever served from this bucket.
type storedReport struct {
	Report
	PeerReports []Report  `json:"peer_reports,omitempty"`
	IndexKey    string    `json:"index_key,omitempty"`
	StoredAt    time.Time `json:"stored_at"`
}

// ReportDetail is the single-report response: the frozen Report fields plus
// peer_reports for a deep round when present.
type ReportDetail struct {
	Report
	PeerReports []Report `json:"peer_reports,omitempty"`
}

// ReportList is the GET /proxy-quality/slots/{id}/reports response.
type ReportList struct {
	Reports    []Report `json:"reports"`
	NextCursor string   `json:"next_cursor"`
}

const reportHistoryLimit = 100
const shareExitWindow = 15 * time.Minute

func (s *Service) primaryNodeID(tx *bolt.Tx) string {
	rec, _, _ := s.loadSettings(tx)
	if rec.PrimaryNode != "" {
		return rec.PrimaryNode
	}
	if len(s.opts.Nodes) > 0 {
		return s.opts.Nodes[0].ID
	}
	return ""
}

func (s *Service) currentSlots() map[string]uint64 {
	if s.opts.Inventory == nil {
		return nil
	}
	slots := s.opts.Inventory.Slots()
	out := make(map[string]uint64, len(slots))
	for k, v := range slots {
		out[k] = v
	}
	return out
}

func reportValidForSummary(rep *Report, gen uint64, profile, primary string) bool {
	if rep == nil {
		return false
	}
	if rep.Generation != gen || rep.ProfileVersion != profile || rep.NodeID != primary || rep.MethodVersion != MethodVersion {
		return false
	}
	return true
}

// slotSummariesForOverview merges stored summaries with the current inventory
// generation. A stale generation never leaks its old report into the view.
func (s *Service) slotSummariesForOverview(tx *bolt.Tx, now time.Time) (map[string]SlotSummary, error) {
	profile := s.currentProfileVersion(tx)
	primary := s.primaryNodeID(tx)
	slots := s.currentSlots()
	out := make(map[string]SlotSummary)
	if slots == nil {
		// No inventory injected (unit tests only): expose whatever summaries exist.
		var ids []string
		c := tx.Bucket([]byte(bucketSummaries)).Cursor()
		for k, _ := c.First(); k != nil; k, _ = c.Next() {
			ids = append(ids, string(k))
		}
		sort.Strings(ids)
		for _, id := range ids {
			var rec summaryRecord
			if ok, _ := getJSON(tx, bucketSummaries, id, &rec); !ok {
				continue
			}
			ss := SlotSummary{Generation: rec.Generation, Latest: rec.Latest, LastAttempt: rec.LastAttempt, Quick: rec.Quick}
			ss.Business = s.businessSummaryForSlot(tx, id, rec.Generation, now)
			ss.Metadata = s.loadSlotMetadata(tx, id)
			out[id] = ss
		}
		return out, nil
	}
	for id, gen := range slots {
		ss := SlotSummary{Generation: gen}
		var rec summaryRecord
		ok, err := getJSON(tx, bucketSummaries, id, &rec)
		if err != nil {
			return nil, err
		}
		if ok && rec.Generation == gen {
			ss.Latest = rec.Latest
			ss.LastAttempt = rec.LastAttempt
			ss.Quick = rec.Quick
		}
		if ss.Latest != nil && !reportValidForSummary(ss.Latest, gen, profile, primary) {
			ss.Latest = nil
		}
		if ss.LastAttempt != nil && !reportValidForSummary(ss.LastAttempt, gen, profile, primary) {
			ss.LastAttempt = nil
		}
		if ss.Quick != nil && !reportValidForSummary(ss.Quick, gen, profile, primary) {
			ss.Quick = nil
		}
		ss.Business = s.businessSummaryForSlot(tx, id, gen, now)
		ss.Metadata = s.loadSlotMetadata(tx, id)
		out[id] = ss
	}
	return out, nil
}

func isCompletePrimaryReport(rep *Report) bool {
	if rep == nil || rep.State != "completed" {
		return false
	}
	if rep.Verdict == "source_error" {
		return false
	}
	if rep.Planned <= 0 || rep.Attempted != rep.Planned || rep.Skipped != 0 {
		return false
	}
	return true
}

// applyReportToSummaryTx updates the per-slot summary indexes. Quick results
// live in their own slot and never displace composite/deep history.
func (s *Service) applyReportToSummaryTx(tx *bolt.Tx, rep *Report) error {
	if rep == nil || rep.SlotID == "" {
		return nil
	}
	if slots := s.currentSlots(); slots != nil {
		if gen, ok := slots[rep.SlotID]; !ok || gen != rep.Generation {
			return nil
		}
	}
	if rep.ProfileVersion != s.currentProfileVersion(tx) {
		return nil
	}
	if rep.MethodVersion != MethodVersion {
		return nil
	}
	var rec summaryRecord
	ok, err := getJSON(tx, bucketSummaries, rep.SlotID, &rec)
	if err != nil {
		return err
	}
	if !ok {
		rec = summaryRecord{Generation: rep.Generation}
	}
	if rec.Generation != rep.Generation {
		rec = summaryRecord{Generation: rep.Generation}
	}
	if rep.Mode == Quick {
		if rec.Quick == nil || rep.RunSeq > rec.Quick.RunSeq {
			rec.Quick = trimReport(rep)
		}
	} else {
		primary := s.primaryNodeID(tx)
		if rep.NodeID != primary {
			return nil
		}
		if rec.LastAttempt == nil || rep.RunSeq > rec.LastAttempt.RunSeq {
			rec.LastAttempt = trimReport(rep)
		}
		if isCompletePrimaryReport(rep) && (rec.Latest == nil || rep.RunSeq > rec.Latest.RunSeq) {
			rec.Latest = trimReport(rep)
		}
	}
	return putJSON(tx, bucketSummaries, rep.SlotID, rec)
}

func reportIndexKey(rep *Report, storedAt time.Time) string {
	class := "standard"
	if rep.Mode == Quick {
		class = "quick"
	}
	ts := rep.FinishedAt
	if ts.IsZero() {
		ts = storedAt
	}
	return fmt.Sprintf("%s\x00%s\x00%020d\x00%s", rep.SlotID, class, ts.UTC().UnixNano(), rep.ReportID)
}

func reportIDFromIndexKey(key string) string {
	i := strings.LastIndexByte(key, 0)
	if i < 0 || i+1 >= len(key) {
		return ""
	}
	return key[i+1:]
}

// storeReportTx persists a report, maintains the per-slot history index and
// updates summary indexes in the same transaction.
func (s *Service) storeReportTx(tx *bolt.Tx, rep *Report, peers []Report, now time.Time) error {
	if rep == nil {
		return fmt.Errorf("proxyquality: nil report")
	}
	if rep.ReportID == "" {
		rep.ReportID = randomToken("r-")
	}
	for i := 0; i < 4; i++ {
		if tx.Bucket([]byte(bucketReports)).Get([]byte(rep.ReportID)) == nil {
			break
		}
		rep.ReportID = randomToken("r-")
	}
	sr := storedReport{Report: *rep, PeerReports: peers, StoredAt: now, IndexKey: reportIndexKey(rep, now)}
	if err := putJSON(tx, bucketReports, rep.ReportID, sr); err != nil {
		return err
	}
	if err := tx.Bucket([]byte(bucketReportIndex)).Put([]byte(sr.IndexKey), []byte(rep.ReportID)); err != nil {
		return err
	}
	if err := s.pruneSlotReportsTx(tx, rep.SlotID); err != nil {
		return err
	}
	return s.applyReportToSummaryTx(tx, rep)
}

// pruneSlotReportsTx enforces 100 composite/deep and 100 quick reports per slot.
func (s *Service) pruneSlotReportsTx(tx *bolt.Tx, slot string) error {
	for _, class := range []string{"standard", "quick"} {
		prefix := []byte(slot + "\x00" + class + "\x00")
		c := tx.Bucket([]byte(bucketReportIndex)).Cursor()
		var keys [][]byte
		for k, _ := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, _ = c.Next() {
			keys = append(keys, append([]byte(nil), k...))
		}
		if len(keys) <= reportHistoryLimit {
			continue
		}
		excess := len(keys) - reportHistoryLimit
		for _, k := range keys[:excess] {
			rid := reportIDFromIndexKey(string(k))
			_ = tx.Bucket([]byte(bucketReportIndex)).Delete(k)
			if rid != "" {
				_ = tx.Bucket([]byte(bucketReports)).Delete([]byte(rid))
			}
		}
	}
	return nil
}

// Report implements GET /proxy-quality/reports/{report}: full Report plus
// same-round peer_reports when the report came from a deep job.
func (s *Service) Report(reportID string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, apiError(503, "unavailable")
	}
	if strings.TrimSpace(reportID) == "" {
		return nil, apiError(404, "report_not_found")
	}
	var out *ReportDetail
	err := s.db.View(func(tx *bolt.Tx) error {
		var sr storedReport
		ok, err := getJSON(tx, bucketReports, reportID, &sr)
		if err != nil {
			return err
		}
		if !ok {
			return apiError(404, "report_not_found")
		}
		if slots := s.currentSlots(); slots != nil {
			if _, ok := slots[sr.SlotID]; !ok {
				return apiError(404, "report_not_found")
			}
		}
		out = &ReportDetail{Report: sr.Report, PeerReports: sr.PeerReports}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type reportCursor struct {
	Time string `json:"t"`
	ID   string `json:"id"`
}

func encodeReportCursor(rep *Report) string {
	raw, _ := json.Marshal(reportCursor{Time: rep.FinishedAt.UTC().Format(time.RFC3339Nano), ID: rep.ReportID})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeReportCursor(s string) (*reportCursor, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, false
	}
	var c reportCursor
	if json.Unmarshal(raw, &c) != nil {
		return nil, false
	}
	t, err := time.Parse(time.RFC3339Nano, c.Time)
	if err != nil {
		return nil, false
	}
	_ = t
	return &c, true
}

func parseQueryTime(v string) (time.Time, bool) {
	if v == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC(), true
		}
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.Unix(n, 0).UTC(), true
	}
	return time.Time{}, false
}

// Reports implements GET /proxy-quality/slots/{id}/reports. Query keys:
// generation, node, mode, since/from, until/to, limit, cursor.
func (s *Service) Reports(id string, query url.Values) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, apiError(503, "unavailable")
	}
	if slots := s.currentSlots(); slots != nil {
		if _, ok := slots[id]; !ok {
			return nil, apiError(404, "slot_not_found")
		}
	}
	limit := 20
	if v := query.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, apiError(400, "invalid_query")
		}
		if n > 100 {
			n = 100
		}
		limit = n
	}
	var genFilter uint64
	hasGen := false
	if v := query.Get("generation"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return nil, apiError(400, "invalid_query")
		}
		genFilter, hasGen = n, true
	}
	nodeFilter := query.Get("node")
	if nodeFilter == "" {
		nodeFilter = query.Get("node_id")
	}
	modeFilter := query.Get("mode")
	sinceStr := query.Get("since")
	if sinceStr == "" {
		sinceStr = query.Get("from")
	}
	untilStr := query.Get("until")
	if untilStr == "" {
		untilStr = query.Get("to")
	}
	var since, until time.Time
	if win := query.Get("window"); win != "" {
		hours := map[string]int{"24h": 24, "7d": 168, "30d": 720}[win]
		if hours == 0 || sinceStr != "" || untilStr != "" {
			return nil, apiError(400, "invalid_query")
		}
		since = s.now().UTC().Add(-time.Duration(hours) * time.Hour)
	}
	if sinceStr != "" {
		t, ok := parseQueryTime(sinceStr)
		if !ok {
			return nil, apiError(400, "invalid_query")
		}
		since = t
	}
	if untilStr != "" {
		t, ok := parseQueryTime(untilStr)
		if !ok {
			return nil, apiError(400, "invalid_query")
		}
		until = t
	}
	curStr := query.Get("cursor")
	var cur *reportCursor
	if curStr != "" {
		c, ok := decodeReportCursor(curStr)
		if !ok {
			return nil, apiError(400, "invalid_query")
		}
		cur = c
	}

	out := &ReportList{Reports: []Report{}, NextCursor: ""}
	err := s.db.View(func(tx *bolt.Tx) error {
		prefix := []byte(id + "\x00")
		c := tx.Bucket([]byte(bucketReportIndex)).Cursor()
		var matches []Report
		for k, _ := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, _ = c.Next() {
			rid := reportIDFromIndexKey(string(k))
			if rid == "" {
				continue
			}
			var sr storedReport
			ok, err := getJSON(tx, bucketReports, rid, &sr)
			if err != nil || !ok {
				continue
			}
			r := sr.Report
			if hasGen && r.Generation != genFilter {
				continue
			}
			if nodeFilter != "" && r.NodeID != nodeFilter {
				continue
			}
			if modeFilter != "" && r.Mode != modeFilter {
				continue
			}
			if !since.IsZero() && r.FinishedAt.Before(since) {
				continue
			}
			if !until.IsZero() && r.FinishedAt.After(until) {
				continue
			}
			matches = append(matches, r)
		}
		sort.Slice(matches, func(i, j int) bool {
			if !matches[i].FinishedAt.Equal(matches[j].FinishedAt) {
				return matches[i].FinishedAt.After(matches[j].FinishedAt)
			}
			return matches[i].ReportID > matches[j].ReportID
		})
		if cur != nil {
			ct, _ := time.Parse(time.RFC3339Nano, cur.Time)
			filtered := matches[:0]
			for _, r := range matches {
				if r.FinishedAt.Before(ct) || (r.FinishedAt.Equal(ct) && r.ReportID < cur.ID) {
					filtered = append(filtered, r)
				}
			}
			matches = filtered
		}
		if len(matches) > limit {
			out.Reports = append(out.Reports, matches[:limit]...)
			out.NextCursor = encodeReportCursor(&matches[limit-1])
		} else {
			out.Reports = append(out.Reports, matches...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// groupsForOverview computes shared-exit groups from current-generation,
// current-primary, fresh standard/deep latest reports only.
func (s *Service) groupsForOverview(tx *bolt.Tx, now time.Time) []ExitGroup {
	slots := s.currentSlots()
	if len(slots) == 0 {
		return []ExitGroup{}
	}
	profile := s.currentProfileVersion(tx)
	primary := s.primaryNodeID(tx)
	byIP := make(map[string]map[string]bool)
	for id, gen := range slots {
		var rec summaryRecord
		ok, err := getJSON(tx, bucketSummaries, id, &rec)
		if err != nil || !ok || rec.Generation != gen || rec.Latest == nil {
			continue
		}
		r := rec.Latest
		if !reportValidForSummary(r, gen, profile, primary) {
			continue
		}
		if r.Mode == Quick || r.State != "completed" || r.Verdict == "source_error" {
			continue
		}
		if r.FinishedAt.IsZero() || now.Sub(r.FinishedAt) > shareExitWindow {
			continue
		}
		for _, ex := range r.Exits {
			if ex.Count <= 0 || strings.TrimSpace(ex.IP) == "" {
				continue
			}
			addr, err := netip.ParseAddr(ex.IP)
			if err != nil {
				continue
			}
			ip := addr.Unmap().String()
			m := byIP[ip]
			if m == nil {
				m = make(map[string]bool)
				byIP[ip] = m
			}
			m[id] = true
		}
	}
	groups := make([]ExitGroup, 0)
	for ip, set := range byIP {
		if len(set) < 2 {
			continue
		}
		ids := make([]string, 0, len(set))
		for id := range set {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		groups = append(groups, ExitGroup{IP: ip, IDs: ids})
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].IP < groups[j].IP })
	return groups
}
