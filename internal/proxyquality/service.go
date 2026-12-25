package proxyquality

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Options is the frozen process-level entry point used by the coordinator.
// Path must point at the private quality database (stateSibling(...,"proxy_quality.db")).
type Options struct {
	Domestic       bool
	Path           string
	Nodes          []Node
	ProfileVersion string
	DailyMiB       int
	DailyEchoes    int
	Download       bool
	Inventory      Inventory
	Measurer       Measurer
	Now            func() time.Time
}

// Capabilities mirrors the code fixture consumed by the panel.
type Capabilities struct {
	Domestic bool `json:"domestic,omitempty"`
	Enabled  bool `json:"enabled"`
	Deep     bool `json:"deep"`
	Download bool `json:"download"`
	Geo      bool `json:"geo"`
}

// BudgetView is the remaining daily allowance. Bytes are download body bytes.
type BudgetView struct {
	RemainingBytes  int64     `json:"remaining_bytes"`
	RemainingEchoes int       `json:"remaining_echoes"`
	DailyBytes      int64     `json:"daily_bytes,omitempty"`
	DailyEchoes     int       `json:"daily_echoes,omitempty"`
	UsedBytes       int64     `json:"used_bytes,omitempty"`
	ReservedBytes   int64     `json:"reserved_bytes,omitempty"`
	UsedEchoes      int       `json:"used_echoes,omitempty"`
	ReservedEchoes  int       `json:"reserved_echoes,omitempty"`
	ActualBytes     int64     `json:"actual_bytes,omitempty"`
	ResetAt         time.Time `json:"reset_at,omitempty"`
}

// ExitGroup is one observed shared exit address (current generation, current
// primary node, fresh standard report only).
type ExitGroup struct {
	IP  string   `json:"ip"`
	IDs []string `json:"ids"`
}

// OverviewResponse is the JSON object returned by GET /proxy-quality/overview.
type NodeStatus struct {
	Paused      bool       `json:"paused"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
}
type OverviewResponse struct {
	NodeStatus       map[string]NodeStatus  `json:"node_status,omitempty"`
	Databases        map[string]string      `json:"databases,omitempty"`
	Capabilities     Capabilities           `json:"capabilities"`
	ProfileVersion   string                 `json:"profile_version"`
	Nodes            []Node                 `json:"nodes"`
	Budget           BudgetView             `json:"budget"`
	SettingsRevision int64                  `json:"settings_revision"`
	MetadataRevision int64                  `json:"metadata_revision"`
	ActiveJobs       []JobView              `json:"active_jobs"`
	SlotSummaries    map[string]SlotSummary `json:"slot_summaries"`
	Groups           []ExitGroup            `json:"groups"`
	Alerts           []Alert                `json:"alerts"`
	AsOf             time.Time              `json:"as_of"`
	Business         BusinessSummary        `json:"business"`
	BusinessMinutes  []BusinessMinuteView   `json:"business_minutes,omitempty"`
	BusinessStart    time.Time              `json:"business_start,omitempty"`
}

// Service owns the quality job store, its scheduler and the anonymous
// business counters. It never performs network I/O itself: measurement is
// delegated to the injected Measurer.
type Service struct {
	opts Options
	now  func() time.Time
	db   *bolt.DB

	mu        sync.Mutex
	closed    bool
	closeOnce sync.Once
	closeErr  error

	rootCtx    context.Context
	rootCancel context.CancelFunc
	wg         sync.WaitGroup

	wake        chan struct{}
	monitorWake chan struct{}
	itemCancels map[string]context.CancelFunc

	// Download admission: two deployment-wide tokens, one auto-job token.
	dlTokens     chan struct{}
	dlAutoTokens chan struct{}

	bizCh       chan BusinessEvent
	bizFlushMu  sync.Mutex
	bizMu       sync.Mutex
	bizPending  map[string]*businessBucket
	bizDropped  atomic.Int64
	bizSince    time.Time
	lastCleanup time.Time
	cleanupMu   sync.Mutex

	nodeHealth map[string]*nodeHealthState

	monitorMu sync.Mutex
}

// Open opens (or creates) the private bbolt store and starts the background
// scheduler, monitor, business-counter and cleanup loops.
func Open(opts Options) (*Service, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.DailyMiB <= 0 && opts.Download {
		opts.DailyMiB = 500
	}
	if opts.DailyEchoes <= 0 {
		opts.DailyEchoes = 5000
	}
	if opts.ProfileVersion == "" {
		opts.ProfileVersion = "v1"
	}
	opts.Nodes = append([]Node(nil), opts.Nodes...)

	db, err := openQualityStore(opts.Path)
	if err != nil {
		return nil, err
	}
	s := &Service{
		opts:         opts,
		now:          opts.Now,
		db:           db,
		wake:         make(chan struct{}, 1),
		monitorWake:  make(chan struct{}, 1),
		itemCancels:  make(map[string]context.CancelFunc),
		dlTokens:     make(chan struct{}, maxDownloadConcurrency),
		dlAutoTokens: make(chan struct{}, maxAutoDownloadConcurrency),
		bizCh:        make(chan BusinessEvent, businessQueueSize),
		bizPending:   make(map[string]*businessBucket),
		nodeHealth:   make(map[string]*nodeHealthState),
	}
	if err := s.bootstrap(); err != nil {
		_ = db.Close()
		return nil, err
	}
	s.rootCtx, s.rootCancel = context.WithCancel(context.Background())
	s.wg.Add(4)
	go s.schedulerLoop()
	go s.monitorLoop()
	go s.businessLoop()
	go s.cleanupLoop()
	return s, nil
}

func (s *Service) bootstrap() error {
	now := s.now().UTC()
	err := s.db.Update(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte(bucketMeta)).Get([]byte("metadata_revision")) == nil {
			if err := metaPutInt(tx, "metadata_revision", 0); err != nil {
				return err
			}
		}
		rec, ok, err := s.loadSettings(tx)
		if err != nil {
			return err
		}
		if !ok {
			primary := ""
			if len(s.opts.Nodes) > 0 {
				primary = s.opts.Nodes[0].ID
			}
			rec = settingsRecord{
				Revision:        1,
				Enabled:         false,
				IntervalMinutes: 30,
				Targets:         []string{},
				DailyStandard:   false,
				DailyHourUTC:    3,
				DailyMiB:        s.opts.DailyMiB,
				PrimaryNode:     primary,
				Download:        s.opts.Download,
				UpdatedAt:       now,
			}
			if s.opts.Domestic {
				rec.IntervalMinutes = 120
			}
			if err := putJSON(tx, bucketMeta, "settings", rec); err != nil {
				return err
			}
		}
		// A replacement registry must not silently reuse the old schedule or old results.
		if prev := metaString(tx, "profile_base"); prev != "" && prev != s.opts.ProfileVersion {
			if err := metaPutString(tx, "profile_base", s.opts.ProfileVersion); err != nil {
				return err
			}
			if err := s.bumpProfileVersionTx(tx); err != nil {
				return err
			}
			if err := invalidateSummariesTx(tx); err != nil {
				return err
			}
			rec.Enabled = false
			if len(s.opts.Nodes) > 0 {
				rec.PrimaryNode = s.opts.Nodes[0].ID
			}
			rec.Revision++
		}
		if ok {
			echoes, _ := s.estimateSettings(rec)
			if rec.DailyMiB > s.opts.DailyMiB || !s.opts.Download && rec.Download || echoes > s.opts.DailyEchoes || s.opts.Domestic && rec.Enabled && (rec.IntervalMinutes < 60 || rec.DailyStandard) {
				rec.Enabled = false
				rec.DailyMiB = min(rec.DailyMiB, s.opts.DailyMiB)
				rec.Download = rec.Download && s.opts.Download
				rec.Revision++
			}
			if len(s.opts.Nodes) > 0 {
				found := false
				for _, n := range s.opts.Nodes {
					if n.ID == rec.PrimaryNode {
						found = true
						break
					}
				}
				if !found {
					return apiError(503, "registry_changed")
				}
			}
			if err := putJSON(tx, bucketMeta, "settings", rec); err != nil {
				return err
			}
		}
		if metaString(tx, "profile_base") == "" {
			if err := metaPutString(tx, "profile_base", s.opts.ProfileVersion); err != nil {
				return err
			}
		}
		if metaString(tx, "profile_version") == "" {
			if err := metaPutString(tx, "profile_version", s.opts.ProfileVersion); err != nil {
				return err
			}
		}
		if metaString(tx, "profile_epoch") == "" {
			if err := metaPutInt(tx, "profile_epoch", 0); err != nil {
				return err
			}
		}
		{ // A restart leaves an unobserved gap until the rolling window fills again.
			if err := metaPutString(tx, "business_since", now.Format(time.RFC3339)); err != nil {
				return err
			}
		}
		if metaString(tx, "last_cleanup") == "" {
			if err := metaPutString(tx, "last_cleanup", now.Format(time.RFC3339)); err != nil {
				return err
			}
		}
		return s.recoverOnOpenTx(tx, now)
	})
	if err != nil {
		return err
	}
	if ts, err := time.Parse(time.RFC3339, metaStringValue(s.db, "business_since")); err == nil {
		s.bizSince = ts
	} else {
		s.bizSince = now
	}
	if ts, err := time.Parse(time.RFC3339, metaStringValue(s.db, "last_cleanup")); err == nil {
		s.lastCleanup = ts
	} else {
		s.lastCleanup = now
	}
	// Startup cleanup is best effort; a read-only/failed cleanup must not stop
	// the service from coming up.
	_ = s.cleanupOnce(now)
	return nil
}

// metaStringValue is a tiny convenience for bootstrap paths without a live tx.
func metaStringValue(db *bolt.DB, key string) string {
	var out string
	_ = db.View(func(tx *bolt.Tx) error {
		out = metaString(tx, key)
		return nil
	})
	return out
}

func (s *Service) wakeScheduler() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) wakeMonitor() {
	select {
	case s.monitorWake <- struct{}{}:
	default:
	}
}

// Close stops accepting new work, cancels in-flight measurements, waits a
// bounded time for workers, persists interrupted terminal states and closes
// the database. It is safe to call more than once.
func (s *Service) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		// Settle every active item before cancelling contexts so the
		// in-flight workers become no-ops instead of racing the shutdown.
		firstErr := s.db.Update(func(tx *bolt.Tx) error {
			return s.interruptActiveTx(tx, s.now().UTC(), "interrupted")
		})
		for _, cancel := range s.itemCancels {
			cancel()
		}
		s.mu.Unlock()
		if s.rootCancel != nil {
			s.rootCancel()
		}
		done := make(chan struct{})
		go func() {
			s.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(closeGracePeriod):
		}
		s.flushBusinessNow()
		s.closeErr = errors.Join(firstErr, s.finalizeOnClose(), s.db.Close())
	})
	return s.closeErr
}

// The gateway remains available. No further samples can be admitted before
// the operator repairs the private store and startup settles unfinished jobs.
func (s *Service) stopOnStoreErrorLocked() {
	if !s.closed {
		log.Print("[quality] disabled: job store unavailable; check private storage before restart")
		s.closed = true
		s.rootCancel()
	}
}

func (s *Service) finalizeOnClose() error {
	now := s.now().UTC()
	return s.db.Update(func(tx *bolt.Tx) error {
		return s.interruptActiveTx(tx, now, "interrupted")
	})
}

const (
	maxRunningSlots                  = 5
	maxDownloadConcurrency           = 2
	maxAutoRunningSlots              = 2
	maxAutoDownloadConcurrency       = 1
	businessQueueSize                = 4096
	closeGracePeriod                 = 3 * time.Second
	maxBatchTargets                  = 500
	maxPendingItems                  = 1000
	reportRetention                  = 30 * 24 * time.Hour
	jobRetention                     = 24 * time.Hour
	operationRetention               = 24 * time.Hour
	budgetRetention                  = 7 * 24 * time.Hour
	alertRetention                   = 30 * 24 * time.Hour
	businessMinuteRetention          = 25 * time.Hour
	metadataPreviewLifetime          = 5 * time.Minute
	defaultIntervalMinutes           = 30
	profileVersionSeparator          = "#"
	downloadMiBStandard              = 2
	downloadMiBDeepPrimary           = 2
	downloadMiBDeepPeer              = 3
	bytesPerMiB                int64 = 1 << 20
)

// Overview implements GET /proxy-quality/overview. It never returns samples.
func (s *Service) Overview() (any, error) {
	s.flushBusinessNow()
	s.maybeCleanup()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, apiError(503, "unavailable")
	}
	now := s.now().UTC()
	out := &OverviewResponse{
		Nodes:         append([]Node(nil), s.opts.Nodes...),
		SlotSummaries: map[string]SlotSummary{},
		ActiveJobs:    []JobView{},
		Groups:        []ExitGroup{},
		Alerts:        []Alert{},
		AsOf:          now,
	}
	out.NodeStatus = map[string]NodeStatus{}
	for _, node := range s.opts.Nodes {
		v := NodeStatus{}
		if h := s.nodeHealth[node.ID]; h != nil {
			v.Paused = h.Paused
			if !h.LastOK.IsZero() {
				at := h.LastOK
				v.LastSuccess = &at
			}
		}
		out.NodeStatus[node.ID] = v
	}
	err := s.db.View(func(tx *bolt.Tx) error {
		rec, _, err := s.loadSettings(tx)
		if err != nil {
			return err
		}
		v := s.settingsView(rec)
		out.SettingsRevision = v.Revision
		out.MetadataRevision = metaInt(tx, "metadata_revision")
		out.ProfileVersion = s.currentProfileVersion(tx)
		out.Budget, err = s.budgetView(tx, rec, now)
		if err != nil {
			return err
		}
		out.Capabilities = Capabilities{
			Domestic: s.opts.Domestic,
			Enabled:  true,
			Deep:     len(s.opts.Nodes) >= 3,
			Download: s.opts.Download && v.Download && v.DailyMiB > 0,
			Geo:      false,
		}
		if engine, ok := s.opts.Measurer.(*Engine); ok {
			geo := engine.GeoStatus()
			out.Capabilities.Geo = geo["city"] && geo["asn"]
			out.Databases = engine.DatabaseDates()
		}
		sums, err := s.slotSummariesForOverview(tx, now)
		if err != nil {
			return err
		}
		out.SlotSummaries = sums
		out.Groups = s.groupsForOverview(tx, now)
		out.Alerts, err = s.listAlerts(tx)
		if err != nil {
			return err
		}
		out.ActiveJobs, err = s.activeJobsForOverview(tx, now)
		if err != nil {
			return err
		}
		biz, mins := s.businessOverview(tx, now)
		out.Business = biz
		out.BusinessMinutes = mins
		out.BusinessStart = s.bizSince.UTC()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) schedulerLoop() {
	defer s.wg.Done()
	// Enqueues and completions wake the scheduler; only retry lost wakes periodically.
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.rootCtx.Done():
			return
		case <-s.wake:
			s.dispatch()
		case <-ticker.C:
			s.dispatch()
		}
	}
}

func (s *Service) monitorLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.rootCtx.Done():
			return
		case <-s.monitorWake:
			s.monitorTick(s.now().UTC())
		case <-ticker.C:
			s.monitorTick(s.now().UTC())
		}
	}
}

func (s *Service) businessLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.rootCtx.Done():
			return
		case <-ticker.C:
			s.flushBusinessNow()
		}
	}
}

func (s *Service) cleanupLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.rootCtx.Done():
			return
		case <-ticker.C:
			s.maybeCleanup()
		}
	}
}

func (s *Service) maybeCleanup() {
	now := s.now().UTC()
	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()
	if !s.lastCleanup.IsZero() && now.After(s.lastCleanup) && now.Sub(s.lastCleanup) < time.Minute {
		return
	}
	if now.Before(s.lastCleanup) {
		// A test or restored clock moved backwards: still allow a sweep.
	}
	s.lastCleanup = now
	_ = s.cleanupOnce(now)
}

func (s *Service) cleanupOnce(now time.Time) error {
	err := s.db.Update(func(tx *bolt.Tx) error {
		return s.cleanupExpiredTx(tx, now)
	})
	return err
}

// cleanupExpiredTx deletes expired jobs, operations, budgets, alerts, business
// minute buckets, previews and reports. It never recreates a damaged store.
func (s *Service) cleanupExpiredTx(tx *bolt.Tx, now time.Time) error {
	var inventory map[string]uint64
	if s.opts.Inventory != nil {
		inventory = s.opts.Inventory.Slots()
	}

	// budgets older than 7 days
	var keys [][]byte
	c := tx.Bucket([]byte(bucketBudgets)).Cursor()
	for k, _ := c.First(); k != nil; k, _ = c.Next() {
		d, err := time.Parse("2006-01-02", string(k))
		if err == nil && now.Sub(d.UTC()) > budgetRetention {
			keys = append(keys, append([]byte(nil), k...))
		}
	}
	for _, k := range keys {
		_ = tx.Bucket([]byte(bucketBudgets)).Delete(k)
	}

	// operations older than 24h
	keys = keys[:0]
	c = tx.Bucket([]byte(bucketOperations)).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var rec operationRecord
		if jsonUnmarshal(v, &rec) == nil && now.Sub(rec.At) > operationRetention {
			keys = append(keys, append([]byte(nil), k...))
		}
	}
	for _, k := range keys {
		_ = tx.Bucket([]byte(bucketOperations)).Delete(k)
	}

	// reports: expiry, deleted-slot cleanup
	type reportKey struct {
		key []byte
		idx string
	}
	var rkeys []reportKey
	c = tx.Bucket([]byte(bucketReports)).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var sr storedReport
		if jsonUnmarshal(v, &sr) != nil {
			continue
		}
		age := now.Sub(sr.StoredAt.UTC())
		if sr.StoredAt.IsZero() {
			age = now.Sub(sr.FinishedAt.UTC())
		}
		drop := age > reportRetention
		if inventory != nil {
			if _, ok := inventory[sr.SlotID]; !ok {
				drop = true
			}
		}
		if drop {
			rkeys = append(rkeys, reportKey{key: append([]byte(nil), k...), idx: sr.IndexKey})
		}
	}
	for _, rk := range rkeys {
		_ = tx.Bucket([]byte(bucketReports)).Delete(rk.key)
		if rk.idx != "" {
			_ = tx.Bucket([]byte(bucketReportIndex)).Delete([]byte(rk.idx))
		}
	}
	// Drop summary pointers whose report is no longer in the valid window.
	if len(rkeys) > 0 {
		reports := tx.Bucket([]byte(bucketReports))
		sums := tx.Bucket([]byte(bucketSummaries))
		sc := sums.Cursor()
		var sids []string
		for k, _ := sc.First(); k != nil; k, _ = sc.Next() {
			sids = append(sids, string(k))
		}
		for _, sid := range sids {
			var rec summaryRecord
			ok, err := getJSON(tx, bucketSummaries, sid, &rec)
			if err != nil || !ok {
				continue
			}
			changed := false
			if rec.Latest != nil && reports.Get([]byte(rec.Latest.ReportID)) == nil {
				rec.Latest = nil
				changed = true
			}
			if rec.LastAttempt != nil && reports.Get([]byte(rec.LastAttempt.ReportID)) == nil {
				rec.LastAttempt = nil
				changed = true
			}
			if rec.Quick != nil && reports.Get([]byte(rec.Quick.ReportID)) == nil {
				rec.Quick = nil
				changed = true
			}
			if changed {
				if err := putJSON(tx, bucketSummaries, sid, rec); err != nil {
					return err
				}
			}
		}
	}

	// alerts older than 30d
	keys = keys[:0]
	c = tx.Bucket([]byte(bucketAlerts)).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var a Alert
		if jsonUnmarshal(v, &a) == nil && now.Sub(a.At.UTC()) > alertRetention {
			keys = append(keys, append([]byte(nil), k...))
		}
	}
	for _, k := range keys {
		_ = tx.Bucket([]byte(bucketAlerts)).Delete(k)
	}

	// business minute buckets older than 25h, deleted slots
	keys = keys[:0]
	c = tx.Bucket([]byte(bucketBusinessMinutes)).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var b businessBucket
		if jsonUnmarshal(v, &b) != nil {
			continue
		}
		mt, err := time.ParseInLocation("2006-01-02T15:04", b.Minute, time.UTC)
		drop := err == nil && now.Sub(mt) > businessMinuteRetention
		if inventory != nil && b.SlotID != "" {
			if _, ok := inventory[b.SlotID]; !ok {
				drop = true
			}
		}
		if drop {
			keys = append(keys, append([]byte(nil), k...))
		}
	}
	for _, k := range keys {
		_ = tx.Bucket([]byte(bucketBusinessMinutes)).Delete(k)
	}

	// metadata previews older than 5 minutes
	keys = keys[:0]
	c = tx.Bucket([]byte(bucketMetadataPreviews)).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var p metadataPreview
		if jsonUnmarshal(v, &p) == nil && now.Sub(p.At.UTC()) > metadataPreviewLifetime {
			keys = append(keys, append([]byte(nil), k...))
		}
	}
	for _, k := range keys {
		_ = tx.Bucket([]byte(bucketMetadataPreviews)).Delete(k)
	}

	// terminal jobs older than 24h + their items
	keys = keys[:0]
	c = tx.Bucket([]byte(bucketJobs)).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		var j jobRecord
		if jsonUnmarshal(v, &j) == nil && isTerminalJobState(j.State) && now.Sub(j.UpdatedAt.UTC()) > jobRetention {
			keys = append(keys, append([]byte(nil), k...))
		}
	}
	for _, k := range keys {
		_ = deleteItemsForJobTx(tx, string(k))
		_ = tx.Bucket([]byte(bucketJobs)).Delete(k)
	}

	// per-slot records whose slot was deleted
	if inventory != nil {
		for _, bucket := range []string{bucketSummaries, bucketSlotMeta, bucketMonitorState} {
			keys = keys[:0]
			c = tx.Bucket([]byte(bucket)).Cursor()
			for k, _ := c.First(); k != nil; k, _ = c.Next() {
				if _, ok := inventory[string(k)]; !ok {
					keys = append(keys, append([]byte(nil), k...))
				}
			}
			for _, k := range keys {
				_ = tx.Bucket([]byte(bucket)).Delete(k)
			}
		}
	}

	if err := metaPutString(tx, "last_cleanup", now.Format(time.RFC3339)); err != nil {
		return err
	}
	return nil
}

// jsonUnmarshal is bbolt-record decoding without the bucket lookup wrapper.
func jsonUnmarshal(data []byte, dst any) error {
	return json.Unmarshal(data, dst)
}
