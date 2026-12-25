package proxyquality

import (
	"fmt"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// BusinessSummary is the near-24h anonymous chat outcome aggregate.
// Total = success + failure; canceled and unknown are kept separate so they
// never enlarge the denominator.
type BusinessSummary struct {
	Success    int  `json:"success"`
	Total      int  `json:"total"`
	Incomplete bool `json:"incomplete"`
	Canceled   int  `json:"canceled"`
	Unknown    int  `json:"unknown"`
}

// BusinessMinuteView is the sparse per-minute view over the last 1,440 UTC
// minutes. Only minutes with data are emitted.
type BusinessMinuteView struct {
	Minute   string `json:"minute"`
	Success  int    `json:"success"`
	Total    int    `json:"total"`
	Canceled int    `json:"canceled"`
	Unknown  int    `json:"unknown"`
	Lost     int    `json:"lost,omitempty"`
}

type businessBucket struct {
	SlotID     string `json:"slot_id,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	Minute     string `json:"minute"`
	Success    int    `json:"success,omitempty"`
	Failure    int    `json:"failure,omitempty"`
	Canceled   int    `json:"canceled,omitempty"`
	Unknown    int    `json:"unknown,omitempty"`
	Lost       int    `json:"lost,omitempty"`
}

const businessMinuteLayout = "2006-01-02T15:04"

func businessBucketKey(slot string, generation uint64, minute string) string {
	return fmt.Sprintf("%s\x00%d\x00%s", slot, generation, minute)
}

func businessMinute(t time.Time) string { return t.UTC().Format(businessMinuteLayout) }

func businessWindowStart(now time.Time) time.Time {
	return now.UTC().Truncate(time.Minute).Add(-(1440 - 1) * time.Minute)
}

// Observe accepts one final-outbound business outcome. It never blocks: if
// the bounded queue is full the sample is dropped and surfaced as
// "incomplete" rather than delaying the chat path. No identity is accepted.
func (s *Service) Observe(e BusinessEvent) {
	select {
	case s.bizCh <- e:
	default:
		s.bizDropped.Add(1)
	}
}

// flushBusinessNow drains the observation queue and persists pending minute
// aggregates. It is called by the background loop, Overview and Close.
func (s *Service) flushBusinessNow() {
	s.bizFlushMu.Lock()
	defer s.bizFlushMu.Unlock()
	s.drainBusiness()
	s.bizMu.Lock()
	if len(s.bizPending) == 0 && s.bizDropped.Load() == 0 {
		s.bizMu.Unlock()
		return
	}
	pending := s.bizPending
	s.bizPending = make(map[string]*businessBucket)
	dropped := s.bizDropped.Swap(0)
	s.bizMu.Unlock()
	now := s.now().UTC()
	if dropped > 0 {
		key := businessBucketKey("", 0, businessMinute(now))
		b := pending[key]
		if b == nil {
			b = &businessBucket{Minute: businessMinute(now)}
			pending[key] = b
		}
		b.Lost += int(dropped)
	}
	err := s.db.Update(func(tx *bolt.Tx) error {
		for key, inc := range pending {
			var cur businessBucket
			ok, err := getJSON(tx, bucketBusinessMinutes, key, &cur)
			if err != nil {
				return err
			}
			if !ok {
				cur = businessBucket{SlotID: inc.SlotID, Generation: inc.Generation, Minute: inc.Minute}
			}
			cur.Success += inc.Success
			cur.Failure += inc.Failure
			cur.Canceled += inc.Canceled
			cur.Unknown += inc.Unknown
			cur.Lost += inc.Lost
			if err := putJSON(tx, bucketBusinessMinutes, key, cur); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		for _, b := range pending {
			s.bizDropped.Add(int64(b.Success + b.Failure + b.Canceled + b.Unknown + b.Lost))
		}
	}
}

func (s *Service) drainBusiness() {
	for {
		select {
		case e := <-s.bizCh:
			s.addBusinessPending(e)
		default:
			return
		}
	}
}

func (s *Service) addBusinessPending(e BusinessEvent) {
	at := e.At
	if at.IsZero() {
		at = s.now()
	}
	minute := businessMinute(at)
	key := businessBucketKey(e.Target.ID, e.Target.Generation, minute)
	s.bizMu.Lock()
	defer s.bizMu.Unlock()
	b := s.bizPending[key]
	if b == nil {
		b = &businessBucket{SlotID: e.Target.ID, Generation: e.Target.Generation, Minute: minute}
		s.bizPending[key] = b
	}
	switch strings.ToLower(e.Outcome) {
	case "success":
		b.Success++
	case "failure", "failed":
		b.Failure++
	case "canceled", "cancelled":
		b.Canceled++
	default:
		b.Unknown++
	}
}

// businessSumFor filters by slot and generation. A zero slot means the global
// aggregate (including the synthetic lost bucket when slot == "").
func (s *Service) businessSumFor(tx *bolt.Tx, slot string, generation uint64, now time.Time) (BusinessSummary, []BusinessMinuteView) {
	start := businessWindowStart(now)
	end := now.UTC().Truncate(time.Minute)
	var sum BusinessSummary
	perMinute := make(map[string]*BusinessMinuteView)
	var currentSlots map[string]uint64
	if slot == "" && s.opts.Inventory != nil {
		currentSlots = s.currentSlots()
	}
	// Slot keys share a prefix. Avoid rescanning the entire 24h corpus per slot.
	c := tx.Bucket([]byte(bucketBusinessMinutes)).Cursor()
	prefix := ""
	if slot != "" {
		prefix = businessBucketKey(slot, generation, "")
		// Dropped events have no safe per-slot attribution. A loss in this
		// window makes all slot percentages incomplete, not just the global one.
		lostPrefix := businessBucketKey("", 0, "")
		key, _ := c.Seek([]byte(lostPrefix + businessMinute(start)))
		if strings.HasPrefix(string(key), lostPrefix) && string(key) <= lostPrefix+businessMinute(end) {
			sum.Incomplete = true
		}
	}
	for k, v := c.Seek([]byte(prefix)); k != nil && strings.HasPrefix(string(k), prefix); k, v = c.Next() {
		var b businessBucket
		if jsonUnmarshal(v, &b) != nil {
			continue
		}
		mt, err := time.ParseInLocation(businessMinuteLayout, b.Minute, time.UTC)
		if err != nil || mt.Before(start) || mt.After(end) {
			continue
		}
		if slot != "" {
			if b.SlotID != slot || b.Generation != generation {
				continue
			}
		} else if b.SlotID != "" && currentSlots != nil {
			if gen, ok := currentSlots[b.SlotID]; !ok || gen != b.Generation {
				continue
			}
		}
		sum.Success += b.Success
		sum.Canceled += b.Canceled
		sum.Unknown += b.Unknown
		sum.Total += b.Success + b.Failure
		mv := perMinute[b.Minute]
		if mv == nil {
			mv = &BusinessMinuteView{Minute: mt.UTC().Format(time.RFC3339)}
			perMinute[b.Minute] = mv
		}
		mv.Success += b.Success
		mv.Total += b.Success + b.Failure
		mv.Canceled += b.Canceled
		mv.Unknown += b.Unknown
		mv.Lost += b.Lost
		if b.Lost > 0 && slot != "" {
			sum.Incomplete = true
		}
	}
	// Coverage is incomplete until 24h since this store first opened, and
	// whenever any loss was recorded in the window.
	if s.bizDropped.Load() > 0 || now.Sub(s.bizSince.UTC()) < 24*time.Hour {
		sum.Incomplete = true
	}
	for _, mv := range perMinute {
		if mv.Lost > 0 {
			sum.Incomplete = true
		}
	}
	mins := make([]BusinessMinuteView, 0, len(perMinute))
	for _, mv := range perMinute {
		mins = append(mins, *mv)
	}
	sort.Slice(mins, func(i, j int) bool { return mins[i].Minute < mins[j].Minute })
	return sum, mins
}

// businessOverview returns the global window and the sparse minutes view.
func (s *Service) businessOverview(tx *bolt.Tx, now time.Time) (BusinessSummary, []BusinessMinuteView) {
	return s.businessSumFor(tx, "", 0, now)
}

// businessSummaryForSlot computes one slot's current-generation near-24h view.
func (s *Service) businessSummaryForSlot(tx *bolt.Tx, slot string, generation uint64, now time.Time) BusinessSummary {
	sum, _ := s.businessSumFor(tx, slot, generation, now)
	return sum
}
