package scheduler

import (
	"context"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"strings"
	"time"
)

type Window struct{ start, end int }

func ParseWindow(spec string) (Window, error) {
	if spec == "" {
		return Window{}, nil
	}
	parts := strings.Split(spec, "-")
	if len(parts) != 2 {
		return Window{}, fmt.Errorf("maintenance_window: expected HH:MM-HH:MM")
	}
	var mins [2]int
	for i, v := range parts {
		t, e := time.Parse("15:04", v)
		if e != nil || len(v) != 5 {
			return Window{}, fmt.Errorf("maintenance_window: invalid time")
		}
		mins[i] = t.Hour()*60 + t.Minute()
	}
	if mins[0] == mins[1] {
		return Window{}, fmt.Errorf("maintenance_window: empty interval")
	}
	return Window{mins[0], mins[1]}, nil
}
func (w Window) Contains(t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	if w.start < w.end {
		return m >= w.start && m < w.end
	}
	return m >= w.start || m < w.end
}
func (w Window) Next(t time.Time) time.Time {
	if t.IsZero() || w.Contains(t) {
		return t
	}
	for i := 0; i < 3*1440; i++ {
		t = t.Truncate(time.Minute).Add(time.Minute)
		if w.Contains(t) {
			return t
		}
	}
	return time.Time{}
}

// NextFire also considers a tick postponed until the next window opens.
// An intervening task or restart must not move that tick to tomorrow.
func (w Window) NextFire(now time.Time, hours []int) time.Time {
	if w.start == w.end {
		return nextFire(now, hours)
	}
	var first time.Time
	for _, h := range hours {
		for day := -1; day <= 1; day++ {
			at := time.Date(now.Year(), now.Month(), now.Day()+day, h, 0, 0, 0, now.Location())
			candidate := w.Next(at)
			if candidate.After(now) && (first.IsZero() || candidate.Before(first)) {
				first = candidate
			}
		}
	}
	return first
}
func (s *Scheduler) SetMaintenance(spec string, horizon int, global bool) {
	w, err := ParseWindow(spec)
	if err != nil {
		return
	}
	s.schedMu.Lock()
	s.window = w
	s.horizon = time.Duration(horizon) * time.Hour
	s.globalDaily = global
	s.schedMu.Unlock()
	poke(s.rearmSchedule)
}
func (s *Scheduler) GlobalDaily() bool {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.globalDaily
}
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
func (s *Scheduler) UpdateBalance(a *auth.Auth, revive bool) (upstream.Balance, error) {
	b, err := s.cfg.Upstream.BalanceSnapshot(a, s.ExpiringSoonWindow())
	if err != nil {
		return b, err
	}
	if !s.cfg.Pool.ApplyFreshBalance(a, b.Epoch, b.Revision, b.Remain, b.Total, b.Expiring, b.Batches, revive) {
		return upstream.Balance{}, fmt.Errorf("balance changed, refresh again")
	}
	return b, nil
}

// A pending write is reconciled with reads only. Never infer awards from a balance delta.
func (s *Scheduler) Checkin(ctx context.Context, a *auth.Auth, review bool) pool.Daily {
	return s.CheckinWith(ctx, a, s.cfg.Upstream, review)
}
func (s *Scheduler) CheckinWith(ctx context.Context, a *auth.Auth, up *upstream.Client, review bool) pool.Daily {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	release, err := a.BeginMaintenance(ctx)
	if err != nil {
		return pool.Daily{State: "retryable"}
	}
	defer release()
	now := time.Now()
	day := now.Format(time.DateOnly)
	d := pool.Daily{Day: day, Realm: a.Realm()}
	p := s.cfg.Pool
	if a.IsEnterprise() {
		d.State = "unsupported"
		return d
	}
	prev := p.Maintenance(a.UID).Daily
	same := prev.Day == day && prev.Realm == d.Realm
	if same && prev.Done() {
		d.State = "already"
		return d
	}
	if st, ok := p.Status(a.UID); ok && st.CheckinDone && prev.Day == "" {
		d.State = "already"
		return d
	}
	pending := same && (prev.State == "sending" || prev.State == "retryable" || prev.State == "pending")
	if review && !pending {
		return d
	}
	if pending && (prev.Next > now.Unix() || (!review && prev.Next == 0) || prev.Checks >= 3) {
		if prev.State == "sending" {
			prev.State = "pending"
		}
		return prev
	}
	if same {
		d.Probes, d.Writes = prev.Probes, prev.Writes
	}
	if pending {
		d.Checks = prev.Checks + 1
	}
	if a.IsGlobal() && !up.GlobalEnabled {
		d.State = "unsupported"
		return d
	}
	if up.Egress != nil && up == s.cfg.Upstream {
		h, e := up.Egress.ResolveAccount(a.UID)
		if e != nil {
			d.State = "failed"
			if pending {
				d.State = "pending"
				scheduleReview(&d, now)
			}
			p.SetDaily(a, d)
			return d
		}
		defer h.Release()
		up = up.ForRoute(h)
	}
	epoch, _ := a.Revision()
	if !pending {
		d.Probes++
	}
	active, checked, known, blocked := up.DailyActivity(ctx, a)
	switch {
	case known && checked:
		d.State = "already"
	case known && !active:
		d.State = "ended"
	case pending:
		d.State = "pending"
	case a.IsGlobal() && !known:
		d.State = "unsupported"
	case blocked || ctx.Err() != nil:
		d.State = "failed"
	default:
		if ep, _ := a.Revision(); ep != epoch || time.Now().Format(time.DateOnly) != day {
			d.State = "failed"
			return d
		}
		d.Writes++
		d.State = "sending"
		scheduleReview(&d, now)
		if !p.SetDaily(a, d) {
			d.State = "failed"
			return d
		}
		a.InvalidateBalance()
		result := up.SubmitDaily(ctx, a)
		a.InvalidateBalance()
		d.State, d.Credit = result.State, result.Credit
	}
	scheduleReview(&d, now)
	if time.Now().Format(time.DateOnly) != day {
		return d
	}
	if ep, _ := a.Revision(); ep != epoch {
		d.State = "pending"
		d.Credit = nil
		scheduleReview(&d, now)
	}
	p.SetDaily(a, d)
	return d
}
func scheduleReview(d *pool.Daily, now time.Time) {
	d.Next = 0
	if (d.State == "pending" || d.State == "retryable" || d.State == "sending") && d.Checks < 3 {
		next := now.Add(time.Minute * time.Duration(1<<(2*d.Checks)))
		if next.Format(time.DateOnly) == d.Day {
			d.Next = next.Unix()
		}
	}
}
func (s *Scheduler) reviewPending(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if s.cfg.Pool == nil || s.cfg.Upstream == nil {
				continue
			}
			for _, st := range s.cfg.Pool.List() {
				d := st.Daily
				if d.Next <= 0 || d.Next > now.Unix() || d.Day != now.Format(time.DateOnly) || st.Disabled && !s.includeDisabledInTasks() {
					continue
				}
				if ctx.Err() != nil {
					return
				}
				a := s.cfg.Pool.AuthByUID(st.UID)
				if a == nil || a.Realm() != d.Realm || (a.IsGlobal() && !s.GlobalDaily()) {
					continue
				}
				if s.Checkin(ctx, a, true).Done() {
					_, _ = s.UpdateBalance(a, true)
				}
			}
		}
	}
}
