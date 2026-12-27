package auth

import (
	"maps"
	"slices"
	"strings"
	"time"
)

// QuotaObservation is a credential's passive quota snapshot in a form that can be saved.
type QuotaObservation struct {
	Provider   string            `json:"provider"`
	ObservedAt time.Time         `json:"observed_at"`
	Signals    map[string]string `json:"signals"`
}

// SessionBindingRecord is one session-affinity binding in a form that can be saved.
type SessionBindingRecord struct {
	AuthID               string            `json:"auth_id"`
	ExpiresAt            time.Time         `json:"expires_at"`
	Keys                 []string          `json:"keys"`
	CrossAccount         bool              `json:"cross_account,omitempty"`
	CallerScope          string            `json:"caller_scope,omitempty"`
	SessionID            string            `json:"session_id,omitempty"`
	AliasSessionIDs      []string          `json:"alias_session_ids,omitempty"`
	AffinityOnlyAliases  []string          `json:"affinity_only_aliases,omitempty"`
	AliasKeySessionIDs   map[string]string `json:"alias_key_session_ids,omitempty"`
	PrimaryKeySessionIDs map[string]string `json:"primary_key_session_ids,omitempty"`
	Provider             string            `json:"provider,omitempty"`
	Sequence             uint64            `json:"sequence,omitempty"`
}

// QuotaObservations returns the passive quota snapshot of every credential that has one,
// keyed by auth ID.
func (m *Manager) QuotaObservations() map[string]QuotaObservation {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]QuotaObservation)
	for id, auth := range m.auths {
		if auth == nil || auth.Quota.ObservedAt.IsZero() || len(auth.Quota.Signals) == 0 {
			continue
		}
		out[id] = QuotaObservation{
			Provider:   strings.ToLower(strings.TrimSpace(auth.Provider)),
			ObservedAt: auth.Quota.ObservedAt,
			Signals:    maps.Clone(auth.Quota.Signals),
		}
	}
	return out
}

// RestoreQuotaObservations fills in saved quota snapshots that are newer than what each
// credential holds and returns how many were restored. Cooldown state is not touched.
func (m *Manager) RestoreQuotaObservations(saved map[string]QuotaObservation) int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	var restored []*Auth
	for id, observation := range saved {
		auth := m.auths[id]
		if auth == nil || len(observation.Signals) == 0 ||
			!ProviderSupportsQuotaObservation(auth.Provider) ||
			!strings.EqualFold(observation.Provider, strings.TrimSpace(auth.Provider)) ||
			!observation.ObservedAt.After(auth.Quota.ObservedAt) {
			continue
		}
		auth.Quota.ObservedAt = observation.ObservedAt
		auth.Quota.Signals = maps.Clone(observation.Signals)
		restored = append(restored, auth.Clone())
	}
	m.mu.Unlock()
	for _, auth := range restored {
		m.scheduler.upsertAuth(auth)
	}
	return len(restored)
}

// SessionBindings returns the unexpired session bindings, least recently used first.
// It is empty when session affinity is off. Prefix-matched (LCP) bindings are not included.
func (m *Manager) SessionBindings() []SessionBindingRecord {
	selector, ok := m.Selector().(*SessionAffinitySelector)
	if !ok || selector == nil {
		return nil
	}
	return selector.cache.bindingRecords()
}

// RestoreSessionBindings restores saved bindings whose credential still exists and is
// enabled, and returns how many were restored. Live bindings are never replaced.
func (m *Manager) RestoreSessionBindings(records []SessionBindingRecord) int {
	selector, ok := m.Selector().(*SessionAffinitySelector)
	if !ok || selector == nil {
		return 0
	}
	m.mu.RLock()
	usable := make([]SessionBindingRecord, 0, len(records))
	for _, record := range records {
		if auth := m.auths[record.AuthID]; auth != nil && !auth.Disabled && auth.Status != StatusDisabled {
			usable = append(usable, record)
		}
	}
	m.mu.RUnlock()
	return selector.cache.restoreBindingRecords(usable)
}

func (c *SessionCache) bindingRecords() []SessionBindingRecord {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.evictionOrder == nil {
		return nil
	}
	now := c.now()
	records := make([]SessionBindingRecord, 0, len(c.groups))
	for elem := c.evictionOrder.Front(); elem != nil; elem = elem.Next() {
		primaryKey, _ := elem.Value.(string)
		entry, ok := c.groups[primaryKey]
		if !ok || entry.authID == "" || !now.Before(entry.expiresAt) {
			continue
		}
		records = append(records, SessionBindingRecord{
			AuthID:               entry.authID,
			ExpiresAt:            entry.expiresAt,
			Keys:                 slices.Clone(entry.aliases),
			CrossAccount:         entry.crossAccount,
			CallerScope:          entry.binding.callerScope,
			SessionID:            entry.binding.sessionID,
			AliasSessionIDs:      slices.Clone(entry.binding.aliasSessionIDs),
			AffinityOnlyAliases:  slices.Sorted(maps.Keys(entry.binding.affinityOnlyAliases)),
			AliasKeySessionIDs:   maps.Clone(entry.binding.aliasKeySessionIDs),
			PrimaryKeySessionIDs: maps.Clone(entry.binding.primaryKeySessionIDs),
			Provider:             entry.binding.provider,
			Sequence:             entry.binding.sequence,
		})
	}
	return records
}

func (c *SessionCache) restoreBindingRecords(records []SessionBindingRecord) int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureInitializedLocked()
	now := c.now()
	// The TTL may have been shortened since the bindings were saved.
	latestExpiry := now.Add(c.ttl)
	restored := 0
	for _, record := range records {
		keys := compactSessionAliases(mergeSessionAliases(nil, record.Keys...))
		if record.AuthID == "" || len(keys) == 0 || !now.Before(record.ExpiresAt) ||
			slices.ContainsFunc(keys, func(key string) bool { _, bound := c.entries[key]; return bound }) {
			continue
		}
		expiresAt := record.ExpiresAt
		if expiresAt.After(latestExpiry) {
			expiresAt = latestExpiry
		}
		var affinityOnly map[string]struct{}
		if len(record.AffinityOnlyAliases) > 0 {
			affinityOnly = make(map[string]struct{}, len(record.AffinityOnlyAliases))
			for _, alias := range record.AffinityOnlyAliases {
				affinityOnly[alias] = struct{}{}
			}
		}
		c.replaceAliasGroupsLocked(record.AuthID, expiresAt, keys, sessionBinding{
			callerScope:          record.CallerScope,
			sessionID:            record.SessionID,
			aliasSessionIDs:      record.AliasSessionIDs,
			affinityOnlyAliases:  affinityOnly,
			aliasKeySessionIDs:   record.AliasKeySessionIDs,
			primaryKeySessionIDs: record.PrimaryKeySessionIDs,
			provider:             record.Provider,
			sequence:             record.Sequence,
		}, record.CrossAccount)
		c.bindingSequence = max(c.bindingSequence, record.Sequence)
		restored++
	}
	return restored
}
