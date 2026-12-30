package pool

import (
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"time"
)

// Daily is the last receipt. Unknown credit is distinct from a confirmed zero.
type Daily struct {
	Day    string `json:"day,omitempty"`
	Realm  string `json:"realm,omitempty"`
	State  string `json:"state,omitempty"`
	Credit *int64 `json:"credit,omitempty"`
	Probes int    `json:"probes,omitempty"`
	Writes int    `json:"writes,omitempty"`
	Checks int    `json:"checks,omitempty"`
	Next   int64  `json:"next,omitempty"`
}

func (d Daily) Done() bool { return d.State == "checked" || d.State == "already" }

type Operation struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	State  string    `json:"state"`
	Credit *int64    `json:"credit,omitempty"`
}
type Maintenance struct {
	Daily       Daily       `json:"daily"`
	History     []Operation `json:"history,omitempty"`
	LastRefresh time.Time   `json:"last_refresh,omitempty"`
	LastBalance time.Time   `json:"last_balance,omitempty"`
}

func copyCredit(n *int64) *int64 {
	if n == nil {
		return nil
	}
	v := *n
	return &v
}
func (m Maintenance) clone() Maintenance {
	m.History = append([]Operation(nil), m.History...)
	m.Daily.Credit = copyCredit(m.Daily.Credit)
	for i := range m.History {
		m.History[i].Credit = copyCredit(m.History[i].Credit)
	}
	return m
}
func (e *entry) note(kind, state string) {
	m := &e.maintenance
	ev := Operation{At: time.Now(), Kind: kind, State: state}
	if kind == "checkin" && state == "checked" {
		ev.Credit = m.Daily.Credit
	}
	m.History = append([]Operation{ev}, m.History[:min(len(m.History), 49)]...)
	if state == "success" {
		switch kind {
		case "balance":
			m.LastBalance = ev.At
		case "refresh":
			m.LastRefresh = ev.At
		}
	}
}
func (p *Pool) Maintenance(uid string) Maintenance {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e := p.byUID[uid]; e != nil {
		return e.maintenance.clone()
	}
	return Maintenance{}
}

// Call sites pass fixed event codes only, never request content or upstream errors.
func (p *Pool) NoteOperation(uid, kind, state string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.byUID[uid]; e != nil {
		e.note(kind, state)
		p.dirty.Store(true)
	}
}
func (p *Pool) SetDaily(a *auth.Auth, d Daily) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.byUID[a.UID]
	if e == nil || e.a != a {
		return false
	}
	old := e.maintenance.Daily
	if old.Day == d.Day && old.Realm == d.Realm && old.Done() {
		return false
	}
	before := e.maintenance
	d.Credit = copyCredit(d.Credit)
	e.maintenance.Daily = d
	if d.Done() {
		e.lastCheckinDay = d.Day
	}
	if old.Checks != d.Checks || old.State != d.State || old.Day != d.Day || old.Realm != d.Realm {
		e.note("checkin", d.State)
	}
	p.dirty.Store(true)
	// Persist the intent before sending a write, so a restart reconciles instead of replaying.
	if d.State == "sending" || d.Done() {
		p.saveLocked()
		if d.State == "sending" && p.persistFails != 0 {
			e.maintenance = before
			return false
		}
	}
	return true
}
