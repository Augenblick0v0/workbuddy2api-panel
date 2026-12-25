package proxyquality

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// settingsRecord is the persisted monitor/budget policy. Revision is the
// optimistic concurrency token exposed by GET /proxy-quality/settings.
type settingsRecord struct {
	Revision        int64     `json:"revision"`
	Enabled         bool      `json:"enabled"`
	IntervalMinutes int       `json:"interval_minutes"`
	Targets         []string  `json:"targets"`
	DailyStandard   bool      `json:"daily_standard"`
	DailyHourUTC    int       `json:"daily_hour_utc"`
	DailyMiB        int       `json:"daily_mib"`
	PrimaryNode     string    `json:"primary_node"`
	Download        bool      `json:"download"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// SettingsView is the response of GET /proxy-quality/settings. The flat
// fields match the frozen API; the estimate fields are read-only helpers for
// the settings confirmation dialog.
type SettingsView struct {
	Revision              int64    `json:"revision"`
	Enabled               bool     `json:"enabled"`
	IntervalMinutes       int      `json:"interval_minutes"`
	Targets               []string `json:"targets"`
	DailyStandard         bool     `json:"daily_standard"`
	DailyHourUTC          int      `json:"daily_hour_utc"`
	DailyMiB              int      `json:"daily_mib"`
	PrimaryNode           string   `json:"primary_node"`
	Download              bool     `json:"download"`
	EstimateDailyEchoes   int      `json:"estimate_daily_echoes,omitempty"`
	EstimateDailyMiB      int      `json:"estimate_daily_mib,omitempty"`
	DeploymentDailyMiB    int      `json:"deployment_daily_mib,omitempty"`
	DeploymentDailyEchoes int      `json:"deployment_daily_echoes,omitempty"`
}

// SettingsRequest is the PUT body. Revision is intentionally absent: the
// caller supplies expected_revision next to operation_id.
type SettingsRequest struct {
	ExpectedRevision int64    `json:"expected_revision"`
	OperationID      string   `json:"operation_id"`
	Enabled          bool     `json:"enabled"`
	IntervalMinutes  int      `json:"interval_minutes"`
	Targets          []string `json:"targets"`
	DailyStandard    bool     `json:"daily_standard"`
	DailyHourUTC     int      `json:"daily_hour_utc"`
	DailyMiB         int      `json:"daily_mib"`
	PrimaryNode      string   `json:"primary_node"`
	Download         bool     `json:"download"`
}

func (s *Service) loadSettings(tx *bolt.Tx) (settingsRecord, bool, error) {
	var rec settingsRecord
	ok, err := getJSON(tx, bucketMeta, "settings", &rec)
	if err != nil || !ok {
		return rec, ok, err
	}
	if rec.Targets == nil {
		rec.Targets = []string{}
	}
	return rec, true, nil
}

func (s *Service) settingsView(rec settingsRecord) SettingsView {
	targets := rec.Targets
	if targets == nil {
		targets = []string{}
	}
	v := SettingsView{
		Revision:        rec.Revision,
		Enabled:         rec.Enabled,
		IntervalMinutes: rec.IntervalMinutes,
		Targets:         append([]string(nil), targets...),
		DailyStandard:   rec.DailyStandard,
		DailyHourUTC:    rec.DailyHourUTC,
		DailyMiB:        rec.DailyMiB,
		PrimaryNode:     rec.PrimaryNode,
		Download:        rec.Download,
	}
	v.EstimateDailyEchoes, v.EstimateDailyMiB = s.estimateSettings(rec)
	v.DeploymentDailyMiB = s.opts.DailyMiB
	v.DeploymentDailyEchoes = s.opts.DailyEchoes
	return v
}

func (s *Service) estimateSettings(rec settingsRecord) (echoes, mib int) {
	if !rec.Enabled || rec.IntervalMinutes <= 0 {
		return 0, 0
	}
	perDay := (1440 + rec.IntervalMinutes - 1) / rec.IntervalMinutes
	quick, _ := s.planCost(Quick, false)
	standard, _ := s.planCost(Standard, false)
	e := perDay * len(rec.Targets) * quick
	if rec.DailyStandard {
		e += len(rec.Targets) * standard
	}
	if rec.DailyStandard && rec.Download {
		mib = len(rec.Targets) * downloadMiBStandard
	}
	return e, mib
}

// Settings implements GET /proxy-quality/settings.
func (s *Service) Settings() (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, apiError(503, "unavailable")
	}
	var out SettingsView
	err := s.db.View(func(tx *bolt.Tx) error {
		rec, _, err := s.loadSettings(tx)
		if err != nil {
			return err
		}
		out = s.settingsView(rec)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// SaveSettings implements PUT /proxy-quality/settings with optimistic
// concurrency and operation-id idempotency. A primary-node switch bumps the
// service-owned profile version, invalidating old reports for summary use.
func (s *Service) SaveSettings(req SettingsRequest) (any, error) {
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
	var out SettingsView
	err := s.db.Update(func(tx *bolt.Tx) error {
		if rec, ok := s.lookupOperation(tx, req.OperationID, "settings", hash, now); ok {
			if err := json.Unmarshal(rec.Response, &out); err != nil {
				return err
			}
			return nil
		}
		if err := s.operationConflict(tx, req.OperationID, "settings", hash, now); err != nil {
			return err
		}
		cur, _, err := s.loadSettings(tx)
		if err != nil {
			return err
		}
		if req.ExpectedRevision != cur.Revision {
			return apiError(409, "settings_revision_conflict")
		}
		if err := s.validateSettingsRequest(tx, cur, req); err != nil {
			return err
		}
		next := cur
		next.Enabled = req.Enabled
		next.IntervalMinutes = req.IntervalMinutes
		cleanTargets := make([]string, 0, len(req.Targets))
		for _, id := range req.Targets {
			cleanTargets = append(cleanTargets, strings.TrimSpace(id))
		}
		next.Targets = cleanTargets
		next.DailyStandard = req.DailyStandard
		next.DailyHourUTC = req.DailyHourUTC
		next.DailyMiB = req.DailyMiB
		next.Download = req.Download
		if strings.TrimSpace(req.PrimaryNode) != "" {
			next.PrimaryNode = strings.TrimSpace(req.PrimaryNode)
		} else if next.PrimaryNode == "" && len(s.opts.Nodes) > 0 {
			next.PrimaryNode = s.opts.Nodes[0].ID
		}
		next.Revision = cur.Revision + 1
		next.UpdatedAt = now
		if next.PrimaryNode != cur.PrimaryNode {
			if err := s.bumpProfileVersionTx(tx); err != nil {
				return err
			}
			if err := invalidateSummariesTx(tx); err != nil {
				return err
			}
		}
		if err := putJSON(tx, bucketMeta, "settings", next); err != nil {
			return err
		}
		out = s.settingsView(next)
		raw, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if err := s.storeOperation(tx, req.OperationID, "settings", hash, raw, now); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.wakeMonitor()
	s.wakeScheduler()
	return &out, nil
}

func (s *Service) validateSettingsRequest(tx *bolt.Tx, cur settingsRecord, req SettingsRequest) error {
	if req.IntervalMinutes < 5 || req.IntervalMinutes > 1440 {
		return apiError(400, "invalid_interval")
	}
	if req.DailyHourUTC < 0 || req.DailyHourUTC > 23 {
		return apiError(400, "invalid_daily_hour")
	}
	if req.DailyMiB < 0 {
		return apiError(400, "invalid_daily_mib")
	}
	if req.DailyMiB > s.opts.DailyMiB {
		return apiError(400, "daily_mib_exceeds_deployment")
	}
	if req.Download && !s.opts.Download {
		return apiError(400, "download_disabled")
	}
	if req.Download && req.DailyMiB == 0 {
		return apiError(400, "download_disabled")
	}
	if req.Enabled && len(req.Targets) == 0 {
		return apiError(400, "targets_required")
	}
	if s.opts.Domestic && req.Enabled && (req.IntervalMinutes < 60 || req.DailyStandard) {
		return apiError(400, "domestic_schedule_limit")
	}
	if len(req.Targets) > maxBatchTargets {
		return apiError(413, "batch_too_large")
	}
	slots := s.currentSlots()
	seen := make(map[string]bool, len(req.Targets))
	for _, id := range req.Targets {
		id = strings.TrimSpace(id)
		if id == "" {
			return apiError(400, "invalid_target")
		}
		if seen[id] {
			return apiError(400, "duplicate_target")
		}
		seen[id] = true
		if s.opts.Inventory != nil {
			if _, ok := slots[id]; !ok {
				return apiError(400, "unknown_target")
			}
		}
	}
	primary := strings.TrimSpace(req.PrimaryNode)
	if primary == "" {
		primary = cur.PrimaryNode
	}
	if primary == "" && len(s.opts.Nodes) > 0 {
		primary = s.opts.Nodes[0].ID
	}
	if primary != "" {
		found := false
		for _, n := range s.opts.Nodes {
			if n.ID == primary {
				found = true
				break
			}
		}
		if !found {
			return apiError(400, "unknown_primary_node")
		}
	}
	// The settings confirmation must never allow a schedule that exceeds the
	// deployment's daily caps.
	probe := settingsRecord{Enabled: req.Enabled, IntervalMinutes: req.IntervalMinutes, Targets: req.Targets, DailyStandard: req.DailyStandard}
	if e, _ := s.estimateSettings(probe); e > s.opts.DailyEchoes {
		return apiError(400, "schedule_exceeds_daily_echoes")
	}
	if req.Enabled && req.DailyStandard && req.Download {
		need := len(req.Targets) * downloadMiBStandard
		if need > req.DailyMiB {
			return apiError(400, "schedule_exceeds_daily_mib")
		}
	}
	_ = tx
	return nil
}

func (s *Service) currentProfileVersion(tx *bolt.Tx) string {
	if v := metaString(tx, "profile_version"); v != "" {
		return v
	}
	return s.opts.ProfileVersion
}

func (s *Service) bumpProfileVersionTx(tx *bolt.Tx) error {
	epoch := metaInt(tx, "profile_epoch") + 1
	base := metaString(tx, "profile_base")
	if base == "" {
		base = s.opts.ProfileVersion
	}
	if err := metaPutInt(tx, "profile_epoch", epoch); err != nil {
		return err
	}
	return metaPutString(tx, "profile_version", base+profileVersionSeparator+strconv.FormatInt(epoch, 10))
}

func invalidateSummariesTx(tx *bolt.Tx) error {
	b := tx.Bucket([]byte(bucketSummaries))
	c := b.Cursor()
	var names []string
	for k, _ := c.First(); k != nil; k, _ = c.Next() {
		names = append(names, string(k))
	}
	for _, name := range names {
		var rec summaryRecord
		ok, err := getJSON(tx, bucketSummaries, name, &rec)
		if err != nil || !ok {
			continue
		}
		rec.Latest = nil
		rec.LastAttempt = nil
		rec.Quick = nil
		if err := putJSON(tx, bucketSummaries, name, rec); err != nil {
			return err
		}
	}
	return nil
}

// lookupOperation implements the 24h operation-id idempotency check. It
// returns the stored record when the same kind+hash is replayed and a 409
// APIError when the id was used for a different request.
func (s *Service) lookupOperation(tx *bolt.Tx, opID, kind, hash string, now time.Time) (operationRecord, bool) {
	var rec operationRecord
	ok, err := getJSON(tx, bucketOperations, opID, &rec)
	if err != nil || !ok {
		return rec, false
	}
	if now.Sub(rec.At.UTC()) > operationRetention {
		_ = tx.Bucket([]byte(bucketOperations)).Delete([]byte(opID))
		return rec, false
	}
	if rec.Kind != kind || rec.Hash != hash {
		return rec, false
	}
	return rec, true
}

func (s *Service) storeOperation(tx *bolt.Tx, opID, kind, hash string, response []byte, now time.Time) error {
	rec := operationRecord{Kind: kind, Hash: hash, Response: append([]byte(nil), response...), At: now}
	return putJSON(tx, bucketOperations, opID, rec)
}

// operationConflict is returned by helpers that find an operation ID already
// bound to another payload. lookupOperation intentionally only returns bool;
// this probe gives the handler the correct 409.
func (s *Service) operationConflict(tx *bolt.Tx, opID, kind, hash string, now time.Time) error {
	var rec operationRecord
	ok, err := getJSON(tx, bucketOperations, opID, &rec)
	if err != nil || !ok {
		return nil
	}
	if now.Sub(rec.At.UTC()) > operationRetention {
		return nil
	}
	if rec.Kind == kind && rec.Hash == hash {
		return nil
	}
	return apiError(409, "operation_conflict")
}
