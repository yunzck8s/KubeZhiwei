package service

import (
	"log"
	"sort"
	"strings"
	"time"

	"github.com/prometheus/alertmanager/template"
)

// AM 恢复通知独立重试，不占用活动告警状态；超过保留期后丢弃，避免失效渠道造成永久重试。
const (
	resolvedRetryInterval   = time.Minute
	resolvedRetryMaxAge     = time.Hour
	resolvedCacheMaxEntries = 1000
)

func resolvedRetryExpired(state *alertState, now time.Time) bool {
	if state == nil {
		return true
	}
	resolvedAt := state.alert.EndsAt
	if resolvedAt.IsZero() {
		resolvedAt = state.lastNotified
	}
	if resolvedAt.IsZero() {
		return true
	}
	return now.Sub(resolvedAt) >= resolvedRetryMaxAge
}

// 缓存优先淘汰无需重试的记录，并保护本次写入的条目。
func (p *AlertPipeline) cacheResolvedStateLocked(key string, state *alertState) {
	p.recentlyResolved[key] = state
	if len(p.recentlyResolved) <= resolvedCacheMaxEntries {
		return
	}
	for cachedKey, cachedState := range p.recentlyResolved {
		if cachedKey != key && !cachedState.pendingRetry {
			delete(p.recentlyResolved, cachedKey)
			break
		}
	}
	if len(p.recentlyResolved) <= resolvedCacheMaxEntries {
		return
	}
	for cachedKey := range p.recentlyResolved {
		if cachedKey != key {
			delete(p.recentlyResolved, cachedKey)
			break
		}
	}
}

func (p *AlertPipeline) deferResolvedRetryLocked(key string, a template.Alert, succeededChannels []string) bool {
	if _, active := p.states[key]; active {
		if _, pending := p.recentlyResolved[key]; pending {
			delete(p.recentlyResolved, key)
			return true
		}
		return false
	}
	if p.recentlyResolved == nil {
		p.recentlyResolved = make(map[string]*alertState)
	}
	state, ok := p.recentlyResolved[key]
	if !ok {
		state = &alertState{
			firstSeen:    a.StartsAt,
			lastNotified: a.EndsAt,
			notified:     true,
		}
		p.recentlyResolved[key] = state
	}
	state.alert = a
	state.alert.Status = "resolved"
	state.pendingRetry = true
	if state.deliveredChannels == nil {
		state.deliveredChannels = make(map[string]time.Time)
	}
	now := time.Now()
	for _, channel := range succeededChannels {
		state.deliveredChannels[channel] = now
	}
	return true
}

// Rollback 在通知全部失败时恢复可重试状态。
// AM resolved 仅进入独立通知重试队列；内部周期源仍恢复原状态，供下一轮检测重新产出。
func (p *AlertPipeline) Rollback(source string, failedAlerts []template.Alert) {
	if len(failedAlerts) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	changed := false
	for _, a := range failedAlerts {
		key := alertKey(a)
		if a.Status == "resolved" {
			if source == "" {
				if p.deferResolvedRetryLocked(key, a, nil) {
					changed = true
				}
				continue
			}
			if _, exists := p.states[key]; !exists {
				if old, ok := p.recentlyResolved[key]; ok {
					p.states[key] = old
					delete(p.recentlyResolved, key)
				} else {
					p.states[key] = &alertState{
						alert:        a,
						firstSeen:    a.StartsAt,
						lastNotified: a.EndsAt,
						notified:     true,
					}
				}
				if p.cycleSets[source] == nil {
					p.cycleSets[source] = make(map[string]struct{})
				}
				p.cycleSets[source][key] = struct{}{}
				changed = true
			}
			continue
		}
		if st, exists := p.states[key]; exists && st.hasPrev {
			st.notified = st.prevNotified
			st.lastNotified = st.prevLastNotified
			st.deliveredChannels = st.prevDelivered
			st.pendingRetry = false
			st.hasPrev = false
			changed = true
		}
	}
	if changed {
		p.persistStatesLocked()
	}
}

func (p *AlertPipeline) pendingResolvedRetriesLocked(now time.Time) ([]template.Alert, bool) {
	var retries []template.Alert
	changed := false
	keys := make([]string, 0)
	for key, state := range p.recentlyResolved {
		if !strings.HasPrefix(key, "am:") || !state.pendingRetry {
			continue
		}
		if _, active := p.states[key]; active {
			delete(p.recentlyResolved, key)
			changed = true
			continue
		}
		if resolvedRetryExpired(state, now) {
			log.Printf("[AlertPipeline] 恢复通知重试已超过 %s，丢弃 %s", resolvedRetryMaxAge, key)
			delete(p.recentlyResolved, key)
			changed = true
			continue
		}
		if now.Sub(state.lastNotified) < resolvedRetryInterval {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		state := p.recentlyResolved[key]
		state.lastNotified = now
		a := state.alert
		a.Status = "resolved"
		retries = append(retries, a)
	}
	if len(keys) > 0 {
		changed = true
	}
	return retries, changed
}
