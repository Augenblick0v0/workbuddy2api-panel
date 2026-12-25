package proxyquality

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Job states (frozen).
const (
	JobQueued      = "queued"
	JobRunning     = "running"
	JobCanceling   = "canceling"
	JobCompleted   = "completed"
	JobCanceled    = "canceled"
	JobInterrupted = "interrupted"
)

// Item states: the frozen job state set plus the per-item extras described by
// the plan. failed/error/stale are counted in Job.Failed so the invariant
// queued+running+completed+failed+skipped+canceled == total still holds.
const (
	ItemQueued    = "queued"
	ItemRunning   = "running"
	ItemCompleted = "completed"
	ItemFailed    = "failed"
	ItemSkipped   = "skipped"
	ItemCanceled  = "canceled"
	ItemStale     = "stale"
	ItemError     = "error"
)

// JobItem is one target row in a job snapshot.
type JobItem struct {
	ID         string  `json:"id"`
	Generation uint64  `json:"generation"`
	State      string  `json:"state"`
	Stage      string  `json:"stage,omitempty"`
	Code       string  `json:"code,omitempty"`
	ReportID   string  `json:"report_id,omitempty"`
	Summary    *Report `json:"summary,omitempty"`
}

// JobView is the frozen Job shape plus a few additive fields useful to the UI.
type JobView struct {
	JobID          string    `json:"job_id"`
	State          string    `json:"state"`
	Mode           string    `json:"mode"`
	Total          int       `json:"total"`
	Completed      int       `json:"completed"`
	Failed         int       `json:"failed"`
	Skipped        int       `json:"skipped"`
	Canceled       int       `json:"canceled"`
	Running        int       `json:"running"`
	Queued         int       `json:"queued"`
	Cursor         uint64    `json:"cursor"`
	NextCursor     uint64    `json:"next_cursor"`
	Items          []JobItem `json:"items"`
	Reset          bool      `json:"reset,omitempty"`
	RunSeq         uint64    `json:"run_seq,omitempty"`
	Download       bool      `json:"download,omitempty"`
	ProfileVersion string    `json:"profile_version,omitempty"`
	Targets        []Target  `json:"targets,omitempty"`
	CreatedAt      time.Time `json:"created_at,omitempty"`
	UpdatedAt      time.Time `json:"updated_at,omitempty"`
	Auto           bool      `json:"auto,omitempty"`
}

// CreateResponse is the success body of POST /proxy-quality/jobs. Reused is
// true for both operation-id replay and single-flight reuse.
type CreateResponse struct {
	JobID          string   `json:"job_id"`
	State          string   `json:"state"`
	Total          int      `json:"total"`
	RunSeq         uint64   `json:"run_seq"`
	ReservedBytes  int64    `json:"reserved_bytes"`
	Reused         bool     `json:"reused"`
	Cursor         uint64   `json:"cursor"`
	Mode           string   `json:"mode,omitempty"`
	Targets        []Target `json:"targets,omitempty"`
	Download       bool     `json:"download,omitempty"`
	ProfileVersion string   `json:"profile_version,omitempty"`
}

type jobRecord struct {
	JobID          string    `json:"job_id"`
	OperationID    string    `json:"operation_id,omitempty"`
	Mode           string    `json:"mode"`
	State          string    `json:"state"`
	ProfileVersion string    `json:"profile_version"`
	Download       bool      `json:"download"`
	Auto           bool      `json:"auto"`
	Total          int       `json:"total"`
	Completed      int       `json:"completed"`
	Failed         int       `json:"failed"`
	Skipped        int       `json:"skipped"`
	Canceled       int       `json:"canceled"`
	Running        int       `json:"running"`
	Queued         int       `json:"queued"`
	Cursor         uint64    `json:"cursor"`
	RunSeq         uint64    `json:"run_seq"`
	ReservedBytes  int64     `json:"reserved_bytes"`
	ReservedEchoes int       `json:"reserved_echoes"`
	Targets        []Target  `json:"targets,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	StartedAt      time.Time `json:"started_at,omitempty"`
	FinishedAt     time.Time `json:"finished_at,omitempty"`
}

type itemRecord struct {
	JobID               string    `json:"job_id"`
	ID                  string    `json:"id"`
	Generation          uint64    `json:"generation"`
	Order               int       `json:"order"`
	State               string    `json:"state"`
	Stage               string    `json:"stage,omitempty"`
	Code                string    `json:"code,omitempty"`
	ReportID            string    `json:"report_id,omitempty"`
	Summary             *Report   `json:"summary,omitempty"`
	Seq                 uint64    `json:"seq"`
	EchoCost            int       `json:"echo_cost"`
	EchoAdmitted        int       `json:"echo_admitted"`
	DownloadCost        int64     `json:"download_cost"`
	DownloadCharged     int64     `json:"download_charged"`
	BudgetDay           string    `json:"budget_day,omitempty"`
	ReservationReleased bool      `json:"reservation_released,omitempty"`
	StartedAt           time.Time `json:"started_at,omitempty"`
	FinishedAt          time.Time `json:"finished_at,omitempty"`
}

var (
	errAdmissionDenied      = errors.New("proxyquality: admission denied")
	errDownloadQueueTimeout = errors.New("proxyquality: download queue timeout")
)

func isTerminalJobState(s string) bool {
	return s == JobCompleted || s == JobCanceled || s == JobInterrupted
}

func isActiveJobState(s string) bool {
	return s == JobQueued || s == JobRunning || s == JobCanceling
}

func isTerminalItemState(s string) bool {
	switch s {
	case ItemCompleted, ItemFailed, ItemSkipped, ItemCanceled, ItemStale, ItemError:
		return true
	}
	return false
}

func stageForState(state string) string {
	switch state {
	case ItemQueued:
		return "queued"
	case ItemRunning:
		return "measuring"
	case ItemSkipped:
		return "skipped"
	case ItemCanceled:
		return "canceled"
	case ItemStale:
		return "stale"
	case ItemError, ItemFailed:
		return "error"
	default:
		return "done"
	}
}

func itemKey(jobID, slotID string) string { return jobID + "\x00" + slotID }

func addJobCount(j *jobRecord, state string, delta int) {
	switch state {
	case ItemQueued:
		j.Queued += delta
	case ItemRunning:
		j.Running += delta
	case ItemCompleted:
		j.Completed += delta
	case ItemCanceled:
		j.Canceled += delta
	case ItemSkipped:
		j.Skipped += delta
	case ItemFailed, ItemError, ItemStale:
		j.Failed += delta
	}
}

func recountJobCounts(j *jobRecord, items []*itemRecord) {
	j.Queued, j.Running, j.Completed, j.Failed, j.Skipped, j.Canceled = 0, 0, 0, 0, 0, 0
	for _, it := range items {
		addJobCount(j, it.State, 1)
	}
}

func finalizeJobIfDone(j *jobRecord, now time.Time) {
	if j.Queued > 0 || j.Running > 0 {
		return
	}
	switch j.State {
	case JobQueued, JobRunning:
		j.State = JobCompleted
	case JobCanceling:
		j.State = JobCanceled
	}
	if isTerminalJobState(j.State) && j.FinishedAt.IsZero() {
		j.FinishedAt = now
	}
}

func (s *Service) loadJobTx(tx *bolt.Tx, id string) (*jobRecord, error) {
	var j jobRecord
	ok, err := getJSON(tx, bucketJobs, id, &j)
	if err != nil || !ok {
		return nil, err
	}
	if j.Targets == nil {
		j.Targets = []Target{}
	}
	return &j, nil
}

func (s *Service) loadItemTx(tx *bolt.Tx, jobID, slotID string) (*itemRecord, error) {
	var it itemRecord
	ok, err := getJSON(tx, bucketItems, itemKey(jobID, slotID), &it)
	if err != nil || !ok {
		return nil, err
	}
	return &it, nil
}

func (s *Service) loadItemsForJobTx(tx *bolt.Tx, jobID string) ([]*itemRecord, error) {
	prefix := []byte(jobID + "\x00")
	c := tx.Bucket([]byte(bucketItems)).Cursor()
	out := make([]*itemRecord, 0)
	for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, v = c.Next() {
		var it itemRecord
		if err := json.Unmarshal(v, &it); err != nil {
			return nil, err
		}
		out = append(out, &it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func deleteItemsForJobTx(tx *bolt.Tx, jobID string) error {
	prefix := []byte(jobID + "\x00")
	b := tx.Bucket([]byte(bucketItems))
	c := b.Cursor()
	var keys [][]byte
	for k, _ := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, _ = c.Next() {
		keys = append(keys, append([]byte(nil), k...))
	}
	for _, k := range keys {
		if err := b.Delete(k); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) loadAllJobsTx(tx *bolt.Tx) ([]*jobRecord, error) {
	c := tx.Bucket([]byte(bucketJobs)).Cursor()
	out := make([]*jobRecord, 0)
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var j jobRecord
		if err := json.Unmarshal(v, &j); err != nil {
			return nil, err
		}
		out = append(out, &j)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RunSeq != out[j].RunSeq {
			return out[i].RunSeq < out[j].RunSeq
		}
		return out[i].JobID < out[j].JobID
	})
	return out, nil
}

func (s *Service) checkSlot(t Target) string {
	if s.opts.Inventory == nil {
		return ""
	}
	return s.opts.Inventory.Check(t)
}

func (s *Service) downloadAllowedTx(tx *bolt.Tx) bool {
	if !s.opts.Download {
		return false
	}
	rec, _, err := s.loadSettings(tx)
	if err != nil {
		return false
	}
	return rec.Download && rec.DailyMiB > 0
}

// planCost returns planned per-slot echo count and download body bytes.
func (s *Service) planCost(mode string, download bool) (int, int64) {
	if s.opts.Domestic {
		// Five cold HEADs and one optional, independently charged exit query.
		if mode == Standard && download {
			return domesticCalls, downloadMiBStandard * bytesPerMiB
		}
		return domesticCalls, 0
	}
	switch mode {
	case Quick:
		return 1, 0
	case Standard:
		if download {
			return 5, downloadMiBStandard * bytesPerMiB
		}
		return 5, 0
	case Deep:
		if download {
			return 15, (downloadMiBDeepPrimary + 2*downloadMiBDeepPeer) * bytesPerMiB
		}
		return 15, 0
	}
	return 0, 0
}

func sameTargetSet(a, b []Target) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]uint64, len(a))
	for _, t := range a {
		seen[t.ID] = t.Generation
	}
	for _, t := range b {
		g, ok := seen[t.ID]
		if !ok || g != t.Generation {
			return false
		}
	}
	return true
}

func createResponseFromJob(j *jobRecord, reused bool) CreateResponse {
	return CreateResponse{
		JobID: j.JobID, State: j.State, Total: j.Total, RunSeq: j.RunSeq,
		ReservedBytes: j.ReservedBytes, Reused: reused, Cursor: 0,
		Mode: j.Mode, Targets: append([]Target(nil), j.Targets...), Download: j.Download,
		ProfileVersion: j.ProfileVersion,
	}
}

// Create implements POST /proxy-quality/jobs for a manual (browser) request.
func (s *Service) Create(req CreateRequest) (any, error) { return s.createJob(req, false) }

func (s *Service) createJob(req CreateRequest, auto bool) (any, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, apiError(503, "unavailable")
	}
	now := s.now().UTC()
	opID := strings.TrimSpace(req.OperationID)
	if opID == "" {
		s.mu.Unlock()
		return nil, apiError(400, "operation_id_required")
	}
	if len(opID) > 128 {
		s.mu.Unlock()
		return nil, apiError(400, "operation_id_too_long")
	}
	hash := shortHash(struct {
		R CreateRequest
		A bool
	}{req, auto})
	var out CreateResponse
	err := s.db.Update(func(tx *bolt.Tx) error {
		if rec, ok := s.lookupOperation(tx, opID, "create", hash, now); ok {
			if err := json.Unmarshal(rec.Response, &out); err != nil {
				return err
			}
			out.Reused = true
			return nil
		}
		if err := s.operationConflict(tx, opID, "create", hash, now); err != nil {
			return err
		}
		mode := strings.ToLower(strings.TrimSpace(req.Mode))
		switch mode {
		case Quick, Standard, Deep:
		default:
			return apiError(400, "invalid_mode")
		}
		if len(req.Targets) == 0 {
			return apiError(400, "invalid_targets")
		}
		if len(req.Targets) > maxBatchTargets {
			return apiError(413, "batch_too_large")
		}
		if mode == Quick && req.Download {
			return apiError(400, "quick_download_forbidden")
		}
		if req.Download && !s.downloadAllowedTx(tx) {
			return apiError(400, "download_disabled")
		}
		if mode == Deep && len(s.opts.Nodes) < 3 {
			return apiError(503, "deep_unavailable")
		}
		profile := s.currentProfileVersion(tx)
		if req.ProfileVersion != profile {
			return apiError(409, "profile_version_conflict")
		}

		slots := s.currentSlots()
		seen := make(map[string]bool, len(req.Targets))
		targets := make([]Target, 0, len(req.Targets))
		for _, t := range req.Targets {
			id := strings.TrimSpace(t.ID)
			if id == "" {
				return apiError(400, "invalid_target")
			}
			if seen[id] {
				return apiError(400, "duplicate_target")
			}
			seen[id] = true
			if slots != nil {
				g, ok := slots[id]
				if !ok {
					return apiError(400, "unknown_target")
				}
				if g != t.Generation {
					return apiError(409, "generation_conflict")
				}
				if chk := s.checkSlot(Target{ID: id, Generation: t.Generation}); chk != "" {
					return apiError(409, "slot_unavailable")
				}
			}
			targets = append(targets, Target{ID: id, Generation: t.Generation})
		}

		jobs, err := s.loadAllJobsTx(tx)
		if err != nil {
			return err
		}
		var reuse *jobRecord
		busySet := map[string]bool{}
		for _, j := range jobs {
			if !isActiveJobState(j.State) {
				continue
			}
			if sameTargetSet(j.Targets, targets) && j.Mode == mode && j.ProfileVersion == profile && j.Download == req.Download {
				reuse = j
				break
			}
			if j.Download != req.Download || j.Mode != mode || j.ProfileVersion != profile || !sameTargetSet(j.Targets, targets) {
				for _, jt := range j.Targets {
					if seen[jt.ID] {
						busySet[jt.ID] = true
					}
				}
			}
		}
		if reuse != nil {
			out = createResponseFromJob(reuse, true)
			raw, err := json.Marshal(out)
			if err != nil {
				return err
			}
			return s.storeOperation(tx, opID, "create", hash, raw, now)
		}
		if len(busySet) > 0 {
			ids := make([]string, 0, len(busySet))
			for id := range busySet {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			return apiErrorBusy(ids)
		}

		echoPer, bytesPer := s.planCost(mode, req.Download)
		totalEcho := echoPer * len(targets)
		totalBytes := bytesPer * int64(len(targets))
		rec, _, err := s.loadSettings(tx)
		if err != nil {
			return err
		}
		day := dayKey(now)
		b, err := loadBudget(tx, day)
		if err != nil {
			return err
		}
		echoAvail := s.opts.DailyEchoes - b.EchoUsed - b.EchoReserved
		byteAvail := int64(rec.DailyMiB)*bytesPerMiB - b.BytesUsed - b.BytesReserved
		if totalEcho > echoAvail || totalBytes > byteAvail {
			return apiErrorRetry(429, "budget_insufficient", retryAfterSeconds(now))
		}
		pending := 0
		for _, j := range jobs {
			if isActiveJobState(j.State) {
				pending += j.Queued + j.Running
			}
		}
		if pending+len(targets) > maxPendingItems {
			return apiErrorRetry(429, "queue_full", 5)
		}

		jobID := randomToken("job-")
		for tx.Bucket([]byte(bucketJobs)).Get([]byte(jobID)) != nil {
			jobID = randomToken("job-")
		}
		runSeq := uint64(metaInt(tx, "run_seq") + 1)
		if err := metaPutInt(tx, "run_seq", int64(runSeq)); err != nil {
			return err
		}
		jr := &jobRecord{
			JobID: jobID, OperationID: opID, Mode: mode, State: JobQueued,
			ProfileVersion: profile, Download: req.Download, Auto: auto, Total: len(targets),
			Queued: len(targets), RunSeq: runSeq, ReservedBytes: totalBytes, ReservedEchoes: totalEcho,
			Targets: targets, CreatedAt: now, UpdatedAt: now,
		}
		if err := putJSON(tx, bucketJobs, jobID, jr); err != nil {
			return err
		}
		for i, t := range targets {
			it := &itemRecord{
				JobID: jobID, ID: t.ID, Generation: t.Generation, Order: i,
				State: ItemQueued, Stage: stageForState(ItemQueued),
				EchoCost: echoPer, DownloadCost: bytesPer, BudgetDay: day,
			}
			if err := putJSON(tx, bucketItems, itemKey(jobID, t.ID), it); err != nil {
				return err
			}
		}
		b.EchoReserved += totalEcho
		b.BytesReserved += totalBytes
		if err := saveBudget(tx, b); err != nil {
			return err
		}
		out = createResponseFromJob(jr, false)
		raw, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if err := s.storeOperation(tx, opID, "create", hash, raw, now); err != nil {
			return err
		}
		return nil
	})
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	s.wakeScheduler()
	return &out, nil
}

// Job implements GET /proxy-quality/jobs/{job}?after=cursor.
func (s *Service) Job(id string, after uint64) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, apiError(503, "unavailable")
	}
	var out *JobView
	err := s.db.View(func(tx *bolt.Tx) error {
		j, err := s.loadJobTx(tx, id)
		if err != nil {
			return err
		}
		if j == nil {
			return apiError(404, "job_not_found")
		}
		items, err := s.loadItemsForJobTx(tx, j.JobID)
		if err != nil {
			return err
		}
		out = buildJobView(j, items, after)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func buildJobView(j *jobRecord, items []*itemRecord, after uint64) *JobView {
	v := &JobView{
		JobID: j.JobID, State: j.State, Mode: j.Mode, Total: j.Total,
		Cursor: j.Cursor, NextCursor: j.Cursor, RunSeq: j.RunSeq,
		Download: j.Download, ProfileVersion: j.ProfileVersion,
		Targets:   append([]Target(nil), j.Targets...),
		CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt, Auto: j.Auto,
		Items: []JobItem{},
	}
	v.Completed, v.Failed, v.Skipped, v.Canceled, v.Running, v.Queued = 0, 0, 0, 0, 0, 0
	for _, it := range items {
		addJobCountFromView(v, it.State)
	}
	for _, it := range items {
		if after == 0 {
			v.Items = append(v.Items, jobItemFromRecord(it))
			continue
		}
		if after > j.Cursor {
			v.Reset = true
			v.Items = append(v.Items, jobItemFromRecord(it))
			continue
		}
		if it.Seq > after {
			v.Items = append(v.Items, jobItemFromRecord(it))
		}
	}
	if after > j.Cursor {
		v.Reset = true
	}
	return v
}

func addJobCountFromView(v *JobView, state string) {
	switch state {
	case ItemQueued:
		v.Queued++
	case ItemRunning:
		v.Running++
	case ItemCompleted:
		v.Completed++
	case ItemCanceled:
		v.Canceled++
	case ItemSkipped:
		v.Skipped++
	case ItemFailed, ItemError, ItemStale:
		v.Failed++
	}
}

func jobItemFromRecord(it *itemRecord) JobItem {
	return JobItem{
		ID: it.ID, Generation: it.Generation, State: it.State, Stage: it.Stage,
		Code: it.Code, ReportID: it.ReportID, Summary: it.Summary,
	}
}

func (s *Service) activeJobsForOverview(tx *bolt.Tx, now time.Time) ([]JobView, error) {
	jobs, err := s.loadAllJobsTx(tx)
	if err != nil {
		return nil, err
	}
	out := make([]JobView, 0)
	for _, j := range jobs {
		if !isActiveJobState(j.State) {
			continue
		}
		items, err := s.loadItemsForJobTx(tx, j.JobID)
		if err != nil {
			return nil, err
		}
		out = append(out, *buildJobView(j, items, 0))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RunSeq < out[j].RunSeq })
	return out, nil
}

// transitionItemStateTx is the only mutator of item state and job counters.
func (s *Service) transitionItemStateTx(tx *bolt.Tx, j *jobRecord, it *itemRecord, state, code string, now time.Time) error {
	old := it.State
	if old != state {
		addJobCount(j, old, -1)
		addJobCount(j, state, 1)
	}
	it.State = state
	it.Code = code
	it.Stage = stageForState(state)
	if state == ItemRunning && it.StartedAt.IsZero() {
		it.StartedAt = now
	}
	if isTerminalItemState(state) && it.FinishedAt.IsZero() {
		if err := s.releaseItemReservationTx(tx, it); err != nil {
			return err
		}
		it.FinishedAt = now
	}
	j.Cursor++
	it.Seq = j.Cursor
	j.UpdatedAt = now
	finalizeJobIfDone(j, now)
	if err := putJSON(tx, bucketItems, itemKey(it.JobID, it.ID), it); err != nil {
		return err
	}
	return putJSON(tx, bucketJobs, j.JobID, j)
}

// budgetView reports today's remaining budget (settings.DailyMiB is the
// effective download cap, defaulting to the deployment value).
func (s *Service) budgetView(tx *bolt.Tx, rec settingsRecord, now time.Time) (BudgetView, error) {
	b, err := loadBudget(tx, dayKey(now))
	if err != nil {
		return BudgetView{}, err
	}
	dailyBytes := int64(rec.DailyMiB) * bytesPerMiB
	remBytes := dailyBytes - b.BytesUsed - b.BytesReserved
	if remBytes < 0 {
		remBytes = 0
	}
	remEchoes := s.opts.DailyEchoes - b.EchoUsed - b.EchoReserved
	if remEchoes < 0 {
		remEchoes = 0
	}
	return BudgetView{
		RemainingBytes: remBytes, RemainingEchoes: remEchoes,
		DailyBytes: dailyBytes, DailyEchoes: s.opts.DailyEchoes,
		UsedBytes: b.BytesUsed, ReservedBytes: b.BytesReserved,
		UsedEchoes: b.EchoUsed, ReservedEchoes: b.EchoReserved,
		ActualBytes: b.BytesActual, ResetAt: nextUTCMidnight(now),
	}, nil
}

func (s *Service) subtractItemReservationTx(tx *bolt.Tx, it *itemRecord) error {
	if it.BudgetDay == "" {
		return nil
	}
	b, err := loadBudget(tx, it.BudgetDay)
	if err != nil {
		return err
	}
	echoLeft := it.EchoCost - it.EchoAdmitted
	bytesLeft := it.DownloadCost - it.DownloadCharged
	if echoLeft < 0 || bytesLeft < 0 || b.EchoReserved < echoLeft || b.BytesReserved < bytesLeft ||
		tx.Bucket([]byte(bucketBudgets)).Get([]byte(it.BudgetDay)) == nil {
		return apiError(503, "budget_unavailable")
	}
	b.EchoReserved -= echoLeft
	b.BytesReserved -= bytesLeft
	return saveBudget(tx, b)
}

func (s *Service) releaseItemReservationTx(tx *bolt.Tx, it *itemRecord) error {
	if it.ReservationReleased {
		return nil
	}
	if err := s.subtractItemReservationTx(tx, it); err != nil {
		return err
	}
	it.ReservationReleased = true
	return nil
}

func (s *Service) reserveItemBudgetTx(tx *bolt.Tx, it *itemRecord, day string, rec settingsRecord) (bool, error) {
	echoNeed := it.EchoCost - it.EchoAdmitted
	byteNeed := it.DownloadCost - it.DownloadCharged
	if echoNeed < 0 || byteNeed < 0 {
		return false, apiError(503, "budget_unavailable")
	}
	b, err := loadBudget(tx, day)
	if err != nil {
		return false, err
	}
	echoAvail := s.opts.DailyEchoes - b.EchoUsed - b.EchoReserved
	byteAvail := int64(rec.DailyMiB)*bytesPerMiB - b.BytesUsed - b.BytesReserved
	if echoNeed > echoAvail || byteNeed > byteAvail {
		return false, nil
	}
	b.EchoReserved += echoNeed
	b.BytesReserved += byteNeed
	if err := saveBudget(tx, b); err != nil {
		return false, err
	}
	it.BudgetDay = day
	it.ReservationReleased = false
	return true, nil
}

// dispatch fills free running slots. Manual jobs are preferred; auto jobs are
// capped at two slots. All state changes happen in one bbolt transaction.
func (s *Service) dispatch() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	now := s.now().UTC()
	type startPair struct{ jobID, slotID string }
	var starts []startPair
	err := s.db.Update(func(tx *bolt.Tx) error {
		jobs, err := s.loadAllJobsTx(tx)
		if err != nil {
			return err
		}
		sort.SliceStable(jobs, func(i, j int) bool {
			if jobs[i].Auto != jobs[j].Auto {
				return !jobs[i].Auto
			}
			if jobs[i].RunSeq != jobs[j].RunSeq {
				return jobs[i].RunSeq < jobs[j].RunSeq
			}
			return jobs[i].JobID < jobs[j].JobID
		})
		itemsBy := make(map[string][]*itemRecord, len(jobs))
		running, autoRunning := 0, 0
		for _, j := range jobs {
			if !isActiveJobState(j.State) {
				continue
			}
			its, err := s.loadItemsForJobTx(tx, j.JobID)
			if err != nil {
				return err
			}
			itemsBy[j.JobID] = its
			for _, it := range its {
				if it.State == ItemRunning {
					running++
					if j.Auto {
						autoRunning++
					}
				}
			}
		}
		profile := s.currentProfileVersion(tx)
		primary := s.primaryNodeID(tx)
		rec, _, err := s.loadSettings(tx)
		if err != nil {
			return err
		}
		day := dayKey(now)

		for {
			if running >= maxRunningSlots || s.opts.Domestic && running >= 1 {
				break
			}
			var chosenJob *jobRecord
			var chosenItem *itemRecord
			for _, j := range jobs {
				if j.State != JobQueued && j.State != JobRunning {
					continue
				}
				if j.Auto && autoRunning >= maxAutoRunningSlots {
					continue
				}
				for _, it := range itemsBy[j.JobID] {
					if it.State != ItemQueued {
						continue
					}
					if j.ProfileVersion != profile {
						if err := s.transitionItemStateTx(tx, j, it, ItemStale, "profile_version", now); err != nil {
							return err
						}
						continue
					}
					if chk := s.checkSlot(Target{ID: it.ID, Generation: it.Generation}); chk != "" {
						if err := s.transitionItemStateTx(tx, j, it, ItemStale, "slot_unavailable", now); err != nil {
							return err
						}
						continue
					}
					if !s.nodeDispatchAllowed(primary, j.JobID) {
						if err := s.transitionItemStateTx(tx, j, it, ItemSkipped, "node_paused", now); err != nil {
							return err
						}
						continue
					}
					if it.BudgetDay != day {
						if err := s.subtractItemReservationTx(tx, it); err != nil {
							return err
						}
						it.ReservationReleased = true
						it.BudgetDay = ""
						ok, err := s.reserveItemBudgetTx(tx, it, day, rec)
						if err != nil {
							return err
						}
						if !ok {
							if err := s.transitionItemStateTx(tx, j, it, ItemSkipped, "budget", now); err != nil {
								return err
							}
							continue
						}
					}
					chosenJob = j
					chosenItem = it
					break
				}
				if chosenItem != nil {
					break
				}
			}
			if chosenItem == nil {
				break
			}
			if chosenJob.State == JobQueued {
				chosenJob.State = JobRunning
			}
			if chosenJob.StartedAt.IsZero() {
				chosenJob.StartedAt = now
			}
			if err := s.transitionItemStateTx(tx, chosenJob, chosenItem, ItemRunning, "", now); err != nil {
				return err
			}
			running++
			if chosenJob.Auto {
				autoRunning++
			}
			starts = append(starts, startPair{chosenJob.JobID, chosenItem.ID})
		}
		return nil
	})
	if err != nil {
		s.stopOnStoreErrorLocked()
		s.mu.Unlock()
		return
	}
	if len(starts) > 0 {
		s.wg.Add(len(starts))
	}
	s.mu.Unlock()
	for _, st := range starts {
		go s.runItem(st.jobID, st.slotID)
	}
	if len(starts) > 0 {
		s.wakeScheduler()
	}
}

// Roll the unspent part of a running reservation forward atomically. An item
// may cross midnight while measuring or waiting for a download permit.
func (s *Service) recheckAdmission(tx *bolt.Tx, j *jobRecord, it *itemRecord, download bool) error {
	if s.closed || j.ProfileVersion != s.currentProfileVersion(tx) || s.checkSlot(Target{ID: it.ID, Generation: it.Generation}) != "" {
		return errAdmissionDenied
	}
	rec, _, err := s.loadSettings(tx)
	if err != nil {
		return err
	}
	if download && (!s.opts.Download || !rec.Download || rec.DailyMiB <= 0) {
		return errAdmissionDenied
	}
	day := dayKey(s.now().UTC())
	if day != it.BudgetDay {
		if err := s.subtractItemReservationTx(tx, it); err != nil {
			return err
		}
		ok, err := s.reserveItemBudgetTx(tx, it, day, rec)
		if err != nil {
			return err
		}
		if !ok {
			return errAdmissionDenied
		}
	}
	return nil
}

// admitEcho charges one reserved echo to used. Called by the Measurer just
// before an echo attempt.
func (s *Service) admitEcho(jobID, slotID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errAdmissionDenied
	}
	err := s.db.Update(func(tx *bolt.Tx) error {
		j, err := s.loadJobTx(tx, jobID)
		if err != nil {
			return err
		}
		if j == nil || j.State != JobRunning {
			return errAdmissionDenied
		}
		it, err := s.loadItemTx(tx, jobID, slotID)
		if err != nil {
			return err
		}
		if it == nil || it.State != ItemRunning {
			return errAdmissionDenied
		}
		if it.EchoAdmitted >= it.EchoCost {
			return errAdmissionDenied
		}
		if err := s.recheckAdmission(tx, j, it, false); err != nil {
			return err
		}
		b, err := loadBudget(tx, it.BudgetDay)
		if err != nil {
			return err
		}
		if b.EchoReserved < 1 || b.EchoUsed >= s.opts.DailyEchoes {
			return errAdmissionDenied
		}
		b.EchoReserved--
		b.EchoUsed++
		if err := saveBudget(tx, b); err != nil {
			return err
		}
		it.EchoAdmitted++
		return putJSON(tx, bucketItems, itemKey(jobID, slotID), it)
	})
	if err != nil {
		return err
	}
	return nil
}

func (s *Service) acquireDownloadSlot(ctx context.Context, auto bool) (func(), error) {
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if auto {
		select {
		case s.dlAutoTokens <- struct{}{}:
		case <-wctx.Done():
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errDownloadQueueTimeout
		}
	}
	select {
	case s.dlTokens <- struct{}{}:
	case <-wctx.Done():
		if auto {
			<-s.dlAutoTokens
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errDownloadQueueTimeout
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		<-s.dlTokens
		if auto {
			<-s.dlAutoTokens
		}
	}
	return release, nil
}

// admitDownload is the Admit callback for positive byte requests: it blocks
// up to 15s for a download token, then moves the bytes from reserved to used.
func (s *Service) admitDownload(ctx context.Context, jobID, slotID string, bytes int64, chargedDay *string) (func(), error) {
	if bytes <= 0 {
		return nil, errAdmissionDenied
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errAdmissionDenied
	}
	var auto bool
	err := s.db.View(func(tx *bolt.Tx) error {
		j, err := s.loadJobTx(tx, jobID)
		if err != nil {
			return err
		}
		if j == nil || j.State != JobRunning {
			return errAdmissionDenied
		}
		it, err := s.loadItemTx(tx, jobID, slotID)
		if err != nil {
			return err
		}
		if it == nil || it.State != ItemRunning {
			return errAdmissionDenied
		}
		if it.DownloadCharged+bytes > it.DownloadCost {
			return errAdmissionDenied
		}
		auto = j.Auto
		return nil
	})
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	release, err := s.acquireDownloadSlot(ctx, auto)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	err = s.db.Update(func(tx *bolt.Tx) error {
		j, err := s.loadJobTx(tx, jobID)
		if err != nil {
			return err
		}
		if j == nil || j.State != JobRunning {
			return errAdmissionDenied
		}
		it, err := s.loadItemTx(tx, jobID, slotID)
		if err != nil {
			return err
		}
		if it == nil || it.State != ItemRunning {
			return errAdmissionDenied
		}
		if it.DownloadCharged+bytes > it.DownloadCost {
			return errAdmissionDenied
		}
		if err := s.recheckAdmission(tx, j, it, true); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b, err := loadBudget(tx, it.BudgetDay)
		if err != nil {
			return err
		}
		rec, _, err := s.loadSettings(tx)
		if err != nil {
			return err
		}
		if b.BytesReserved < bytes || b.BytesUsed+bytes > int64(rec.DailyMiB)*bytesPerMiB {
			return errAdmissionDenied
		}
		b.BytesReserved -= bytes
		b.BytesUsed += bytes
		if err := saveBudget(tx, b); err != nil {
			return err
		}
		it.DownloadCharged += bytes
		*chargedDay = it.BudgetDay
		return putJSON(tx, bucketItems, itemKey(jobID, slotID), it)
	})
	s.mu.Unlock()
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (s *Service) primaryNodeFromDB() string {
	var out string
	_ = s.db.View(func(tx *bolt.Tx) error {
		out = s.primaryNodeID(tx)
		return nil
	})
	return out
}

func peerNodeIDs(nodes []Node, primary string) []string {
	out := make([]string, 0, 2)
	for _, n := range nodes {
		if n.ID == primary {
			continue
		}
		out = append(out, n.ID)
		if len(out) == 2 {
			break
		}
	}
	return out
}

func (s *Service) downloadMiBFor(mode, node string, primary string, download bool) int {
	if !download {
		return 0
	}
	switch mode {
	case Standard:
		return downloadMiBStandard
	case Deep:
		if node == primary {
			return downloadMiBDeepPrimary
		}
		return downloadMiBDeepPeer
	}
	return 0
}

// runItem executes one job item: primary measurement then (deep) two peers,
// serially. It never holds s.mu across a Measurer call.
func (s *Service) slotWallClock(mode string) time.Duration {
	if s.opts.Domestic {
		if mode == Quick {
			return 36 * time.Second
		}
		return 65 * time.Second
	}
	switch mode {
	case Quick:
		return 8 * time.Second
	case Standard:
		return 55 * time.Second
	case Deep:
		return 160 * time.Second
	}
	return 0
}

func (s *Service) runItem(jobID, slotID string) {
	defer s.wg.Done()
	key := jobID + "\x00" + slotID
	ctx, cancel := context.WithCancel(s.rootCtx)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		return
	}
	s.itemCancels[key] = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.itemCancels, key)
		s.mu.Unlock()
	}()

	s.mu.Lock()
	var snapJob *jobRecord
	var snapItem *itemRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		j, err := s.loadJobTx(tx, jobID)
		if err != nil {
			return err
		}
		if j == nil {
			return nil
		}
		it, err := s.loadItemTx(tx, jobID, slotID)
		if err != nil {
			return err
		}
		snapJob, snapItem = j, it
		return nil
	})
	if err != nil {
		s.stopOnStoreErrorLocked()
	}
	s.mu.Unlock()
	if err != nil || snapJob == nil || snapItem == nil || snapItem.State != ItemRunning || snapJob.State != JobRunning {
		if err == nil && snapItem != nil && snapItem.State == ItemRunning {
			s.finishItemWithoutMeasure(jobID, slotID, "canceled")
		}
		return
	}

	now := s.now().UTC()
	if d := s.slotWallClock(snapJob.Mode); d > 0 {
		wctx, wcancel := context.WithTimeout(ctx, d)
		defer wcancel()
		ctx = wctx
	}
	if snapJob.ProfileVersion != s.currentProfileVersionTx() || s.checkSlot(Target{ID: snapItem.ID, Generation: snapItem.Generation}) != "" {
		s.finishItemWithoutMeasure(jobID, slotID, "stale")
		return
	}
	primary := s.primaryNodeFromDB()
	// nodeDispatchAllowed was already checked during dispatch; re-checking
	// here would consume the single probe allowance for a paused node.

	target := Target{ID: snapItem.ID, Generation: snapItem.Generation}
	actualByDay := make(map[string]int64)
	var callErr error
	measure := func(node string, downloadMiB int) (rep Report) {
		if s.opts.Measurer == nil {
			return Report{State: "error", Verdict: "source_error", Warnings: []string{"measurer_not_configured"}}
		}
		var chargedDay string
		var release func()
		defer func() {
			if release != nil {
				release()
			}
			if recover() != nil {
				// Never expose arbitrary panic text (it may contain proxy credentials).
				callErr = errors.New("measurement failed")
				cancel()
			}
		}()
		admit := func(c context.Context, bytes int64) (func(), error) {
			if bytes <= 0 {
				if err := s.admitEcho(jobID, slotID); err != nil {
					return nil, err
				}
				return func() {}, nil
			}
			if release != nil {
				return nil, errAdmissionDenied
			}
			var err error
			release, err = s.admitDownload(c, jobID, slotID, bytes, &chargedDay)
			return release, err
		}
		rep = s.opts.Measurer.Measure(ctx, Measurement{
			Target: target, NodeID: node, Mode: snapJob.Mode, DownloadMiB: downloadMiB, Admit: admit,
		})
		if chargedDay != "" && rep.Download.Bytes > 0 {
			actualByDay[chargedDay] += rep.Download.Bytes
		}
		return rep
	}

	primaryRep := measure(primary, s.downloadMiBFor(snapJob.Mode, primary, primary, snapJob.Download))
	if primaryRep.NodeID == "" {
		primaryRep.NodeID = primary
	}
	var peers []Report
	if snapJob.Mode == Deep && ctx.Err() == nil && !proxyAuthRejected(&primaryRep) {
		for _, pn := range peerNodeIDs(s.opts.Nodes, primary) {
			s.mu.Lock()
			paused := !s.nodeDispatchAllowed(pn, jobID)
			s.mu.Unlock()
			if paused || ctx.Err() != nil {
				continue
			}
			pr := measure(pn, s.downloadMiBFor(snapJob.Mode, pn, primary, snapJob.Download))
			if pr.NodeID == "" {
				pr.NodeID = pn
			}
			peers = append(peers, pr)
			if proxyAuthRejected(&pr) {
				break
			}
		}
	}
	s.finishItemRun(jobID, slotID, &primaryRep, peers, actualByDay, callErr, now)
}

func (s *Service) currentProfileVersionTx() string {
	var out string
	_ = s.db.View(func(tx *bolt.Tx) error {
		out = s.currentProfileVersion(tx)
		return nil
	})
	return out
}

// finishItemWithoutMeasure handles stale, pause or preempted items.
func (s *Service) finishItemWithoutMeasure(jobID, slotID, reason string) {
	now := s.now().UTC()
	s.mu.Lock()
	err := s.db.Update(func(tx *bolt.Tx) error {
		j, err := s.loadJobTx(tx, jobID)
		if err != nil || j == nil {
			return err
		}
		it, err := s.loadItemTx(tx, jobID, slotID)
		if err != nil || it == nil {
			return err
		}
		if it.State != ItemRunning {
			return nil
		}
		state := ItemStale
		code := reason
		switch reason {
		case "canceled":
			state = ItemCanceled
		case "node_paused":
			state = ItemSkipped
		case "budget":
			state = ItemSkipped
		default:
			state = ItemStale
			code = "stale"
		}
		if err := s.releaseItemReservationTx(tx, it); err != nil {
			return err
		}
		return s.transitionItemStateTx(tx, j, it, state, code, now)
	})
	if err != nil {
		s.stopOnStoreErrorLocked()
	}
	s.mu.Unlock()
	s.wakeScheduler()
}

func fillReport(rep *Report, job *jobRecord, it *itemRecord, nodeID, mode string, startedAt, now time.Time) {
	if rep == nil {
		return
	}
	if rep.ReportID == "" {
		rep.ReportID = randomToken("r-")
	}
	rep.SlotID = it.ID
	rep.Generation = it.Generation
	rep.JobID = job.JobID
	rep.RunSeq = job.RunSeq
	if rep.Mode == "" {
		rep.Mode = mode
	}
	if rep.NodeID == "" {
		rep.NodeID = nodeID
	}
	rep.ProfileVersion = job.ProfileVersion
	if rep.MethodVersion == "" {
		rep.MethodVersion = MethodVersion
	}
	if rep.StartedAt.IsZero() {
		rep.StartedAt = startedAt
	}
	if rep.FinishedAt.IsZero() {
		rep.FinishedAt = now
	}
	rep.StartedAt = rep.StartedAt.UTC()
	rep.FinishedAt = rep.FinishedAt.UTC()
	if rep.State == "" {
		rep.State = "completed"
	}
	if rep.Exits == nil {
		rep.Exits = []Exit{}
	}
	if rep.Warnings == nil {
		rep.Warnings = []string{}
	}
	if rep.Quality.Parts == nil {
		rep.Quality.Parts = map[string]int{}
	}
	if rep.Quality.Missing == nil {
		rep.Quality.Missing = []string{}
	}
}

func reportVerdictSourceError(r *Report) bool {
	return r != nil && (r.Verdict == "source_error" || r.State == "source_error")
}

func firstWarningCode(warnings []string, fallback string) string {
	for _, w := range warnings {
		if w != "" {
			return w
		}
	}
	return fallback
}

// finishItemRun commits the measurement result, report and summary index.
func (s *Service) finishItemRun(jobID, slotID string, primary *Report, peers []Report, actualByDay map[string]int64, callErr error, startedAt time.Time) {
	now := s.now().UTC()
	s.mu.Lock()
	err := s.db.Update(func(tx *bolt.Tx) error {
		j, err := s.loadJobTx(tx, jobID)
		if err != nil || j == nil {
			return err
		}
		it, err := s.loadItemTx(tx, jobID, slotID)
		if err != nil || it == nil {
			return err
		}
		if it.State != ItemRunning {
			return nil
		}

		state := ItemCompleted
		code := ""
		storeOK := false

		if callErr != nil {
			state = ItemError
			code = "measure_error"
			if errors.Is(callErr, context.Canceled) {
				state = ItemCanceled
				code = "canceled"
			} else if errors.Is(callErr, context.DeadlineExceeded) {
				code = "timeout"
			}
		} else if primary == nil {
			state = ItemError
			code = "measure_error"
		} else {
			fillReport(primary, j, it, primary.NodeID, j.Mode, startedAt, now)
			for i := range peers {
				fillReport(&peers[i], j, it, peers[i].NodeID, j.Mode, startedAt, now)
			}
			switch {
			case primary.State == "stale":
				state = ItemStale
				code = "stale"
			case primary.State == "skipped":
				state = ItemSkipped
				code = firstWarningCode(primary.Warnings, "skipped")
			case reportVerdictSourceError(primary) || primary.State == "error" || primary.State == "failed":
				state = ItemError
				code = "source_error"
				if primary.Verdict != "" && primary.Verdict != "source_error" {
					code = primary.Verdict
				}
				storeOK = true
			case primary.State == "canceled":
				state = ItemCanceled
				code = "canceled"
				storeOK = true
			default:
				state = ItemCompleted
				code = primary.Verdict
				storeOK = true
			}
		}

		// Re-check the inventory generation and profile version immediately
		// before committing, closing the last-check-to-write gap.
		if storeOK || state == ItemCompleted {
			if j.ProfileVersion != s.currentProfileVersion(tx) {
				state = ItemStale
				code = "profile_version"
				storeOK = false
			} else if chk := s.checkSlot(Target{ID: it.ID, Generation: it.Generation}); chk != "" {
				state = ItemStale
				code = "slot_unavailable"
				storeOK = false
			}
		}

		// A late/stale result must not erase traffic already received. Deep
		// measurements may span UTC midnight; use each download's charge day.
		for day, actual := range actualByDay {
			b, err := loadBudget(tx, day)
			if err != nil {
				return err
			}
			b.BytesActual += actual
			if err := saveBudget(tx, b); err != nil {
				return err
			}
		}
		if storeOK && primary != nil {
			if err := s.storeReportTx(tx, primary, peers, now); err != nil {
				return err
			}
			it.ReportID = primary.ReportID
			it.Summary = trimReport(primary)
			if err := s.noteReportObservedTx(tx, primary, j.Auto, now); err != nil {
				return err
			}
			for i := range peers {
				if err := s.noteNodeOutcomeTx(tx, &peers[i], now); err != nil {
					return err
				}
			}
		}
		if err := s.releaseItemReservationTx(tx, it); err != nil {
			return err
		}
		return s.transitionItemStateTx(tx, j, it, state, code, now)
	})
	if err != nil {
		s.stopOnStoreErrorLocked()
	}
	s.mu.Unlock()
	s.wakeScheduler()
}

// Cancel implements POST /proxy-quality/jobs/{job}/cancel. It is idempotent
// and lets an already terminal job win.
func (s *Service) Cancel(id string) (any, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, apiError(503, "unavailable")
	}
	now := s.now().UTC()
	var out *JobView
	var toCancel []context.CancelFunc
	err := s.db.Update(func(tx *bolt.Tx) error {
		j, err := s.loadJobTx(tx, id)
		if err != nil {
			return err
		}
		if j == nil {
			return apiError(404, "job_not_found")
		}
		if isTerminalJobState(j.State) {
			items, err := s.loadItemsForJobTx(tx, id)
			if err != nil {
				return err
			}
			out = buildJobView(j, items, 0)
			return nil
		}
		if j.State == JobQueued || j.State == JobRunning {
			j.State = JobCanceling
			j.UpdatedAt = now
		}
		items, err := s.loadItemsForJobTx(tx, id)
		if err != nil {
			return err
		}
		for _, it := range items {
			switch it.State {
			case ItemQueued:
				if err := s.releaseItemReservationTx(tx, it); err != nil {
					return err
				}
				if err := s.transitionItemStateTx(tx, j, it, ItemCanceled, "canceled", now); err != nil {
					return err
				}
			case ItemRunning:
				if c := s.itemCancels[itemKey(id, it.ID)]; c != nil {
					toCancel = append(toCancel, c)
				}
			}
		}
		finalizeJobIfDone(j, now)
		if err := putJSON(tx, bucketJobs, id, j); err != nil {
			return err
		}
		items, err = s.loadItemsForJobTx(tx, id)
		if err != nil {
			return err
		}
		out = buildJobView(j, items, 0)
		return nil
	})
	for _, c := range toCancel {
		c()
	}
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	s.wakeScheduler()
	return out, nil
}

// recoverOnOpenTx closes jobs that were in flight when the previous process
// died. No network work is resumed and already-used budget is not refunded.
func (s *Service) recoverOnOpenTx(tx *bolt.Tx, now time.Time) error {
	jobs, err := s.loadAllJobsTx(tx)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if !isActiveJobState(j.State) {
			continue
		}
		wasCanceling := j.State == JobCanceling
		items, err := s.loadItemsForJobTx(tx, j.JobID)
		if err != nil {
			return err
		}
		for _, it := range items {
			changed := false
			switch it.State {
			case ItemQueued:
				it.State = ItemSkipped
				it.Code = "interrupted"
				changed = true
			case ItemRunning:
				it.State = ItemError
				it.Code = "interrupted"
				changed = true
			}
			it.Stage = stageForState(it.State)
			if changed {
				j.Cursor++
				it.Seq = j.Cursor
			}
			if err := s.releaseItemReservationTx(tx, it); err != nil {
				return err
			}
			if err := putJSON(tx, bucketItems, itemKey(j.JobID, it.ID), it); err != nil {
				return err
			}
		}
		recountJobCounts(j, items)
		if wasCanceling {
			j.State = JobCanceled
		} else {
			j.State = JobInterrupted
		}
		j.UpdatedAt = now
		j.FinishedAt = now
		if err := putJSON(tx, bucketJobs, j.JobID, j); err != nil {
			return err
		}
	}
	return nil
}

// interruptActiveTx is used by Close: mark anything still active interrupted.
func (s *Service) interruptActiveTx(tx *bolt.Tx, now time.Time, code string) error {
	jobs, err := s.loadAllJobsTx(tx)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if !isActiveJobState(j.State) {
			continue
		}
		wasCanceling := j.State == JobCanceling
		items, err := s.loadItemsForJobTx(tx, j.JobID)
		if err != nil {
			return err
		}
		for _, it := range items {
			changed := false
			switch it.State {
			case ItemQueued:
				it.State = ItemSkipped
				it.Code = code
				changed = true
			case ItemRunning:
				it.State = ItemError
				it.Code = code
				changed = true
			}
			it.Stage = stageForState(it.State)
			if changed {
				j.Cursor++
				it.Seq = j.Cursor
			}
			if err := s.releaseItemReservationTx(tx, it); err != nil {
				return err
			}
			if err := putJSON(tx, bucketItems, itemKey(j.JobID, it.ID), it); err != nil {
				return err
			}
		}
		recountJobCounts(j, items)
		if wasCanceling {
			j.State = JobCanceled
		} else {
			j.State = JobInterrupted
		}
		j.UpdatedAt = now
		j.FinishedAt = now
		if err := putJSON(tx, bucketJobs, j.JobID, j); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) jobDebugString(j *jobRecord) string {
	return fmt.Sprintf("%s:%s", j.JobID, j.State)
}
