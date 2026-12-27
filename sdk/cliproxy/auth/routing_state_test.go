package auth

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func routingStateManager(t *testing.T, selector Selector, auths ...*Auth) *Manager {
	t.Helper()
	manager := NewManager(nil, selector, nil)
	for _, auth := range auths {
		if _, err := manager.Register(WithSkipPersist(context.Background()), auth); err != nil {
			t.Fatalf("Register(%s) error = %v", auth.ID, err)
		}
	}
	return manager
}

func affinitySelector(t *testing.T) *SessionAffinitySelector {
	t.Helper()
	selector := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{Fallback: &RoundRobinSelector{}, TTL: time.Hour})
	t.Cleanup(selector.Stop)
	return selector
}

func TestRestoreQuotaObservations(t *testing.T) {
	now := time.Now()
	source := routingStateManager(t, nil,
		claudeResetAuth("kept", now, 24*time.Hour, "0.4", "0.1"),
		claudeResetAuth("newer", now, 24*time.Hour, "0.4", "0.1"),
		claudeResetAuth("other-provider", now, 24*time.Hour, "0.4", "0.1"),
		claudeResetAuth("removed", now, 24*time.Hour, "0.4", "0.1"),
		&Auth{ID: "unobserved", Provider: "claude"},
	)
	saved := source.QuotaObservations()
	if len(saved) != 4 {
		t.Fatalf("saved %d observations, want 4", len(saved))
	}

	target := routingStateManager(t, nil,
		&Auth{ID: "kept", Provider: "claude"},
		claudeResetAuth("newer", now.Add(time.Minute), 24*time.Hour, "0.9", "0.1"),
		&Auth{ID: "other-provider", Provider: "codex"},
	)
	if got := target.RestoreQuotaObservations(saved); got != 1 {
		t.Fatalf("restored %d observations, want 1", got)
	}
	for id, want := range map[string]float64{"kept": 60, "newer": 10} {
		auth, _ := target.GetByID(id)
		if got, ok := WeeklyQuotaRemaining(auth); !ok || got < want-0.01 || got > want+0.01 {
			t.Errorf("%s remaining = %v, %v; want %v", id, got, ok, want)
		}
	}
	if auth, _ := target.GetByID("other-provider"); !auth.Quota.ObservedAt.IsZero() {
		t.Error("restored a snapshot onto another provider's credential")
	}
}

func TestRestoreSessionBindingsKeepsConversationsOnTheirCredential(t *testing.T) {
	auths := []*Auth{{ID: "a", Provider: "claude", Status: StatusActive}, {ID: "b", Provider: "claude", Status: StatusActive}}
	pick := func(selector Selector, session string, auths ...*Auth) string {
		t.Helper()
		opts := cliproxyexecutor.Options{Headers: http.Header{"X-Session-Id": []string{session}}}
		picked, err := selector.Pick(context.Background(), "claude", "claude-test", opts, auths)
		if err != nil {
			t.Fatalf("Pick() error = %v", err)
		}
		return picked.ID
	}

	before := affinitySelector(t)
	source := routingStateManager(t, before, auths...)
	if first, second := pick(before, "one", auths...), pick(before, "two", auths...); first != "a" || second != "b" {
		t.Fatalf("initial picks = %s, %s; want a, b", first, second)
	}
	saved := source.SessionBindings()

	after := affinitySelector(t)
	target := routingStateManager(t, after, auths...)
	if got := target.RestoreSessionBindings(saved); got != 2 {
		t.Fatalf("restored %d bindings, want 2", got)
	}
	if got := target.SessionBindings(); !reflect.DeepEqual(got, saved) {
		t.Fatalf("bindings changed across restore:\n got %+v\nwant %+v", got, saved)
	}
	// A fresh round-robin would send the first pick to "a".
	if got := pick(after, "two", auths...); got != "b" {
		t.Fatalf("restored session picked %s, want b", got)
	}
	// Restored bindings still fail over.
	if got := pick(after, "two", auths[0]); got != "a" {
		t.Fatalf("session with an unavailable credential picked %s, want a", got)
	}
}

func TestRestoreSessionBindingsSkipsUnusable(t *testing.T) {
	now := time.Now()
	selector := affinitySelector(t)
	manager := routingStateManager(t, selector,
		&Auth{ID: "a", Provider: "claude", Status: StatusActive},
		&Auth{ID: "off", Provider: "claude", Status: StatusDisabled, Disabled: true},
	)
	selector.cache.Set("live", "a")
	record := func(key, authID string, ttl time.Duration) SessionBindingRecord {
		return SessionBindingRecord{Keys: []string{key}, AuthID: authID, ExpiresAt: now.Add(ttl)}
	}
	got := manager.RestoreSessionBindings([]SessionBindingRecord{
		record("expired", "a", -time.Minute),
		record("disabled", "off", time.Minute),
		record("removed", "gone", time.Minute),
		record("live", "a", time.Minute),
		record("", "a", time.Minute),
		record("long", "a", 10*time.Hour),
	})
	if got != 1 {
		t.Fatalf("restored %d bindings, want only the long one", got)
	}
	for _, binding := range manager.SessionBindings() {
		if binding.ExpiresAt.After(time.Now().Add(time.Hour)) {
			t.Errorf("%v expires at %v, past the configured TTL", binding.Keys, binding.ExpiresAt)
		}
	}
}

func TestSessionBindingsWithoutAffinity(t *testing.T) {
	manager := routingStateManager(t, &RoundRobinSelector{})
	if got := manager.SessionBindings(); got != nil {
		t.Fatalf("SessionBindings() = %v, want nil", got)
	}
	if got := manager.RestoreSessionBindings([]SessionBindingRecord{{Keys: []string{"k"}, AuthID: "a"}}); got != 0 {
		t.Fatalf("restored %d bindings without affinity", got)
	}
}
