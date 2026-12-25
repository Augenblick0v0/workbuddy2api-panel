package proxyquality

import (
	"encoding/json"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Alert is the panel-internal notification record.
type Alert struct {
	ID           string    `json:"id"`
	SlotID       string    `json:"slot_id"`
	Code         string    `json:"code"`
	At           time.Time `json:"at"`
	Acknowledged bool      `json:"acknowledged"`
}

type monitorSlotState struct {
	Generation  uint64 `json:"generation"`
	FaultStreak int    `json:"fault_streak"`
	Faulted     bool   `json:"faulted"`
	LastRunSeq  uint64 `json:"last_run_seq"`
	ExitSig     string `json:"exit_sig,omitempty"`
	ExitAlerted bool   `json:"exit_alerted,omitempty"`
}

type nodeHealthState struct {
	Signature string
	Count     int
	Slots     map[string]bool
	Paused    bool
	ProbeJob  string
	FailedJob string
	LastOK    time.Time
}

func (s *Service) listAlerts(tx *bolt.Tx) ([]Alert, error) {
	c := tx.Bucket([]byte(bucketAlerts)).Cursor()
	out := make([]Alert, 0)
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var a Alert
		if err := json.Unmarshal(v, &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Service) newAlertTx(tx *bolt.Tx, slotID, code string, now time.Time) (*Alert, error) {
	a := Alert{ID: randomToken("al-"), SlotID: slotID, Code: code, At: now.UTC()}
	if err := putJSON(tx, bucketAlerts, a.ID, a); err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Service) hasAlertTx(tx *bolt.Tx, slotID, code string) bool {
	c := tx.Bucket([]byte(bucketAlerts)).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var a Alert
		if json.Unmarshal(v, &a) == nil && a.SlotID == slotID && a.Code == code {
			return true
		}
	}
	return false
}

// Ack implements POST /proxy-quality/alerts/{id}/ack; repeating is a no-op.
func (s *Service) Ack(id string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, apiError(503, "unavailable")
	}
	if strings.TrimSpace(id) == "" {
		return nil, apiError(404, "alert_not_found")
	}
	var out Alert
	err := s.db.Update(func(tx *bolt.Tx) error {
		ok, err := getJSON(tx, bucketAlerts, id, &out)
		if err != nil {
			return err
		}
		if !ok {
			return apiError(404, "alert_not_found")
		}
		out.Acknowledged = true
		return putJSON(tx, bucketAlerts, id, out)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// checkExpiryAlertsTx emits the 7d/1d/expired metadata reminders once each.
func (s *Service) checkExpiryAlertsTx(tx *bolt.Tx, now time.Time) error {
	c := tx.Bucket([]byte(bucketSlotMeta)).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var m SlotMetadata
		if json.Unmarshal(v, &m) != nil || strings.TrimSpace(m.ExpiresAt) == "" {
			continue
		}
		exp, err := time.Parse(time.RFC3339, m.ExpiresAt)
		if err != nil {
			continue
		}
		slotID := string(k)
		code := ""
		switch {
		case !exp.After(now):
			code = "expired"
		case exp.Sub(now) <= 24*time.Hour:
			code = "expiry_1d"
		case exp.Sub(now) <= 7*24*time.Hour:
			code = "expiry_7d"
		}
		if code == "" || s.hasAlertTx(tx, slotID, code) {
			continue
		}
		if _, err := s.newAlertTx(tx, slotID, code, now); err != nil {
			return err
		}
	}
	return nil
}

func sourceErrorSignature(rep *Report) string {
	for _, sample := range rep.Samples {
		if !sample.OK {
			stage := sample.Stage
			if stage == "" {
				stage = "unknown"
			}
			return stage + "|" + sample.Code
		}
	}
	for _, w := range rep.Warnings {
		if w != "" {
			return "warn|" + w
		}
	}
	return "source_error"
}

func (s *Service) nodeIsPaused(nodeID string) bool {
	h := s.nodeHealth[nodeID]
	return h != nil && h.Paused
}

// nodeDispatchAllowed must be called with s.mu held. A paused node allows one
// probe item per new job; success clears the pause.
func (s *Service) nodeDispatchAllowed(nodeID, jobID string) bool {
	if nodeID == "" {
		return true
	}
	h := s.nodeHealth[nodeID]
	if h == nil || !h.Paused {
		return true
	}
	if h.FailedJob == jobID || h.ProbeJob == jobID {
		return false
	}
	h.ProbeJob = jobID
	return true
}

// noteNodeOutcomeTx is called with s.mu held. Three source-error reports from
// different slots on the same node/stage pause that node for the batch.
func (s *Service) noteNodeOutcomeTx(tx *bolt.Tx, rep *Report, now time.Time) error {
	if rep == nil || rep.NodeID == "" {
		return nil
	}
	h := s.nodeHealth[rep.NodeID]
	if h == nil {
		h = &nodeHealthState{Slots: map[string]bool{}}
		s.nodeHealth[rep.NodeID] = h
	}
	if reportVerdictSourceError(rep) {
		sig := sourceErrorSignature(rep)
		if h.Signature != sig {
			h.Signature = sig
			h.Count = 0
			h.Slots = map[string]bool{}
		}
		if rep.SlotID != "" {
			h.Slots[rep.SlotID] = true
		}
		h.Count = len(h.Slots)
		if (hasHardFailure(rep) || h.Count >= 3) && !h.Paused {
			h.Paused = true
			h.FailedJob = rep.JobID
			h.ProbeJob = ""
			if _, err := s.newAlertTx(tx, "", "node_anomaly", now); err != nil {
				return err
			}
			if err := s.markCommonAnomalyTx(tx, rep.NodeID); err != nil {
				return err
			}
		}
		return nil
	}
	if rep.Success == 0 {
		return nil
	}
	h.LastOK = now
	if h.Paused && h.ProbeJob == rep.JobID {
		h.Paused = false
		h.FailedJob = ""
		h.ProbeJob = ""
		h.Count = 0
		h.Slots = map[string]bool{}
		if _, err := s.newAlertTx(tx, "", "node_recovered", now); err != nil {
			return err
		}
		return nil
	}
	h.Count = 0
	h.Signature = ""
	h.Slots = map[string]bool{}
	return nil
}

// markCommonAnomalyTx adds a review warning to the already-stored source
// error samples for the paused node (the reports remain visible evidence).
func (s *Service) markCommonAnomalyTx(tx *bolt.Tx, nodeID string) error {
	c := tx.Bucket([]byte(bucketReports)).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var sr storedReport
		if json.Unmarshal(v, &sr) != nil {
			continue
		}
		if sr.NodeID != nodeID || !reportVerdictSourceError(&sr.Report) {
			continue
		}
		has := false
		for _, w := range sr.Warnings {
			if w == "common_anomaly_review" {
				has = true
				break
			}
		}
		if has {
			continue
		}
		sr.Warnings = append(sr.Warnings, "common_anomaly_review")
		if err := putJSON(tx, bucketReports, string(k), sr); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) noteReportObservedTx(tx *bolt.Tx, rep *Report, auto bool, now time.Time) error {
	if rep == nil || rep.SlotID == "" {
		return nil
	}
	if err := s.noteNodeOutcomeTx(tx, rep, now); err != nil {
		return err
	}
	primary := s.primaryNodeID(tx)
	if rep.NodeID != primary {
		return nil
	}
	var st monitorSlotState
	ok, err := getJSON(tx, bucketMonitorState, rep.SlotID, &st)
	if err != nil {
		return err
	}
	if !ok || st.Generation != rep.Generation {
		st = monitorSlotState{Generation: rep.Generation}
	}
	if st.LastRunSeq >= rep.RunSeq {
		// Same report surfaced twice (e.g. retry of a finish path).
		return nil
	}
	wasNewer := rep.RunSeq >= st.LastRunSeq
	st.LastRunSeq = rep.RunSeq
	if wasNewer {
		qualifies := rep.State == "completed" && rep.Verdict == "none_passed" && rep.Success == 0 &&
			rep.Attempted == rep.Planned && rep.Planned > 0
		if qualifies {
			st.FaultStreak++
			if st.FaultStreak >= 3 && !st.Faulted {
				st.Faulted = true
				if _, err := s.newAlertTx(tx, rep.SlotID, "fault", now); err != nil {
					return err
				}
			}
		} else if rep.State == "completed" && (rep.Verdict == "all_passed" || rep.Verdict == "partial") {
			if st.Faulted {
				st.Faulted = false
				if _, err := s.newAlertTx(tx, rep.SlotID, "recovered", now); err != nil {
					return err
				}
			}
			st.FaultStreak = 0
		}
		// source_error / canceled / missing attempts neither count nor reset.
		if rep.Mode != Quick {
			if err := s.noteExitChangeTx(tx, rep, &st, now); err != nil {
				return err
			}
		}
	}
	return putJSON(tx, bucketMonitorState, rep.SlotID, st)
}

func (s *Service) noteExitChangeTx(tx *bolt.Tx, rep *Report, st *monitorSlotState, now time.Time) error {
	m := s.loadSlotMetadata(tx, rep.SlotID)
	if len(m.FixedIPs) == 0 || len(rep.Exits) == 0 {
		return nil
	}
	expected4 := map[string]bool{}
	expected6 := map[string]bool{}
	for _, ip := range m.FixedIPs {
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			continue
		}
		if addr.Is4() || addr.Is4In6() {
			expected4[addr.Unmap().String()] = true
		} else {
			expected6[addr.Unmap().String()] = true
		}
	}
	obs4 := map[string]bool{}
	obs6 := map[string]bool{}
	var hits4, hits6 int
	for _, ex := range rep.Exits {
		if ex.Count <= 0 || ex.IP == "" {
			continue
		}
		addr, err := netip.ParseAddr(ex.IP)
		if err != nil {
			continue
		}
		a := addr.Unmap()
		if a.Is4() {
			obs4[a.String()] = true
			hits4 += ex.Count
		} else {
			obs6[a.String()] = true
			hits6 += ex.Count
		}
	}
	changed := false
	has4, has6 := len(expected4) > 0 && hits4 >= 2, len(expected6) > 0 && hits6 >= 2
	if !has4 && !has6 || rep.State != ReportStateCompleted || reportVerdictSourceError(rep) {
		return nil
	}
	if has4 && !sameStringSet(expected4, obs4) {
		changed = true
	}
	if has6 && !sameStringSet(expected6, obs6) {
		changed = true
	}
	if changed && !st.ExitAlerted {
		st.ExitAlerted = true
		if _, err := s.newAlertTx(tx, rep.SlotID, "exit_changed", now); err != nil {
			return err
		}
	} else if !changed && st.ExitAlerted && (len(expected4) == 0 || has4) && (len(expected6) == 0 || has6) {
		st.ExitAlerted = false
		if _, err := s.newAlertTx(tx, rep.SlotID, "exit_recovered", now); err != nil {
			return err
		}
	}
	return nil
}

func sameStringSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func (s *Service) monitorMetaGet(key string) string {
	var out string
	_ = s.db.View(func(tx *bolt.Tx) error {
		out = metaString(tx, key)
		return nil
	})
	return out
}

func (s *Service) monitorMetaSet(key, value string) {
	_ = s.db.Update(func(tx *bolt.Tx) error {
		return metaPutString(tx, key, value)
	})
}

func (s *Service) monitorTargets(rec settingsRecord) []Target {
	slots := s.currentSlots()
	out := make([]Target, 0, len(rec.Targets))
	for _, id := range rec.Targets {
		var gen uint64
		if slots != nil {
			g, ok := slots[id]
			if !ok {
				continue
			}
			gen = g
		}
		if chk := s.checkSlot(Target{ID: id, Generation: gen}); chk != "" {
			continue
		}
		out = append(out, Target{ID: id, Generation: gen})
	}
	return out
}

// monitorTick is called from the background loop. It de-duplicates by UTC
// minute bucket and never backfills missed periods.
func (s *Service) monitorTick(now time.Time) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()

	// Expiry reminders are independent of the monitoring switch.
	s.mu.Lock()
	_ = s.db.Update(func(tx *bolt.Tx) error { return s.checkExpiryAlertsTx(tx, now) })
	s.mu.Unlock()

	var rec settingsRecord
	s.mu.Lock()
	_ = s.db.View(func(tx *bolt.Tx) error {
		var err error
		rec, _, err = s.loadSettings(tx)
		return err
	})
	s.mu.Unlock()
	if !rec.Enabled || rec.IntervalMinutes <= 0 {
		return
	}
	if len(rec.Targets) == 0 {
		return
	}
	now = now.UTC()
	minute := now.Unix() / 60
	daily := rec.DailyStandard && now.Hour() == rec.DailyHourUTC && now.Minute() == 0
	quick := minute%int64(rec.IntervalMinutes) == 0
	if !daily && !quick {
		return
	}
	targets := s.monitorTargets(rec)
	if len(targets) == 0 {
		return
	}

	quickKey := "q:" + strconv.FormatInt(minute, 10)
	if !daily && quick && s.monitorMetaGet("monitor_last_quick") != quickKey {
		s.monitorMetaSet("monitor_last_quick", quickKey)
		req := CreateRequest{
			OperationID: "monitor-" + quickKey, Mode: Quick,
			ProfileVersion: s.currentProfileVersionTx(), Targets: targets, Download: false,
		}
		if _, err := s.createJob(req, true); err != nil {
			s.monitorMetaSet("monitor_last_quick_error", errCodeOf(err))
		}
	}

	if daily {
		date := now.UTC().Format("2006-01-02")
		if s.monitorMetaGet("monitor_last_daily") != date {
			s.monitorMetaSet("monitor_last_daily", date)
			download := rec.Download && s.opts.Download && rec.DailyMiB > 0
			req := CreateRequest{
				OperationID: "monitor-daily-" + date, Mode: Standard,
				ProfileVersion: s.currentProfileVersionTx(), Targets: targets, Download: download,
			}
			if _, err := s.createJob(req, true); err != nil {
				s.monitorMetaSet("monitor_last_daily_error", errCodeOf(err))
			}
		}
	}
}

func errCodeOf(err error) string {
	if err == nil {
		return ""
	}
	if ae, ok := asAPIError(err); ok {
		return ae.Code
	}
	return "error"
}
