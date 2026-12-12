package pool

import "time"

// MaxPriority 是面板支持的最高调度优先级；缺省为 0。
const MaxPriority = 100

// SetPriority 只修改调度偏好，不触碰冷却、用量、凭证或会话绑定。
// 返回 false 表示账号不存在或优先级越界。
func (p *Pool) SetPriority(uid string, priority int) bool {
	if priority < 0 || priority > MaxPriority {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	if e.priority != priority {
		e.priority = priority
		p.dirty.Store(true)
	}
	return true
}

// prefer filters an already eligible set in a single pass. Only ties reach
// model-cost/rotation selection or the idle-session/hash selection.
func prefer[T any](out, items []T, lookup func(T) *entry, strict bool, now time.Time) []T {
	best := -1
	var first time.Time
	for _, v := range items {
		e := lookup(v)
		if e == nil || e.priority < best {
			continue
		}
		var at time.Time
		if strict && e.credits > 0 {
			at = e.nextBatch(now).At
		}
		if e.priority == best && !first.IsZero() && (at.IsZero() || at.After(first)) {
			continue
		}
		if e.priority > best || !at.Equal(first) {
			out = out[:0]
			best, first = e.priority, at
		}
		out = append(out, v)
	}
	return out
}

// PreferNew 从可用会话候选中执行与普通选号相同的筛选，保留同组的原顺序和虚拟实例。
// 不修改输入，也不用于已有绑定的健康校验。
func (p *Pool) PreferNew(uids []string) []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return prefer(make([]string, 0, len(uids)), uids, func(uid string) *entry { return p.byUID[uid] }, p.strictExpiry, time.Now())
}
