package auth

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func claudeResetAuth(id string, now time.Time, weeklyReset time.Duration, weeklyUsed, shortUsed string) *Auth {
	auth := &Auth{ID: id, Provider: "claude", Status: StatusActive}
	headers := http.Header{}
	headers.Set("anthropic-ratelimit-unified-7d-reset", fmt.Sprint(now.Add(weeklyReset).Unix()))
	headers.Set("anthropic-ratelimit-unified-7d-utilization", weeklyUsed)
	headers.Set("anthropic-ratelimit-unified-5h-reset", fmt.Sprint(now.Add(time.Hour).Unix()))
	headers.Set("anthropic-ratelimit-unified-5h-utilization", shortUsed)
	auth.Quota.ObserveResponseHeadersForProvider("claude", headers, now)
	return auth
}

func codexResetAuth(id string, now time.Time, signals map[string]string) *Auth {
	auth := &Auth{ID: id, Provider: "codex", Status: StatusActive}
	headers := http.Header{}
	for key, value := range signals {
		headers.Set(key, value)
	}
	auth.Quota.ObserveResponseHeadersForProvider("codex", headers, now)
	return auth
}

func pickIDs(t *testing.T, selector Selector, provider string, count int, auths ...*Auth) []string {
	t.Helper()
	ids := make([]string, 0, count)
	for range count {
		picked, err := selector.Pick(context.Background(), provider, "", cliproxyexecutor.Options{}, auths)
		if err != nil {
			t.Fatalf("Pick() error = %v", err)
		}
		ids = append(ids, picked.ID)
	}
	return ids
}

func assertIDs(t *testing.T, got []string, want ...string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("picked %v, want %v", got, want)
	}
}

func TestSoonestResetSelectorClaude(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	highPriority := claudeResetAuth("p", now, 6*day, "0.1", "0.1")
	highPriority.Attributes = map[string]string{"priority": "10"}
	disabled := claudeResetAuth("d", now, time.Hour, "0.1", "0.1")
	disabled.Disabled = true

	tests := []struct {
		name  string
		auths []*Auth
		want  []string
	}{
		{"earliest weekly reset wins", []*Auth{claudeResetAuth("a", now, 4*day, "0.1", "0.1"), claudeResetAuth("b", now, day, "0.9", "0.1")}, []string{"b", "b", "b"}},
		{"weekly exhausted is last", []*Auth{claudeResetAuth("a", now, 4*day, "0.1", "0.1"), claudeResetAuth("b", now, day, "1.0", "0.1")}, []string{"a", "a"}},
		{"short window exhausted is last", []*Auth{claudeResetAuth("a", now, 4*day, "0.1", "0.1"), claudeResetAuth("b", now, day, "0.2", "1.0")}, []string{"a", "a"}},
		{"exhausted still used when alone", []*Auth{claudeResetAuth("a", now, day, "1.0", "0.1")}, []string{"a"}},
		{"equal resets rotate", []*Auth{claudeResetAuth("a", now, day, "0.1", "0.1"), claudeResetAuth("b", now, day, "0.1", "0.1")}, []string{"a", "b", "a"}},
		{"no data rotates", []*Auth{{ID: "a", Provider: "claude"}, {ID: "b", Provider: "claude"}}, []string{"a", "b", "a"}},
		{"unknown probed once", []*Auth{claudeResetAuth("a", now, day, "0.1", "0.1"), {ID: "b", Provider: "claude"}}, []string{"b", "a", "a"}},
		{"elapsed reset probed once", []*Auth{claudeResetAuth("a", now, day, "0.1", "0.1"), claudeResetAuth("b", now, -time.Hour, "1.0", "0.1")}, []string{"b", "a", "a"}},
		{"priority outranks reset", []*Auth{claudeResetAuth("a", now, day, "0.1", "0.1"), highPriority}, []string{"p", "p"}},
		{"disabled skipped", []*Auth{claudeResetAuth("a", now, day, "0.1", "0.1"), disabled}, []string{"a", "a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			selector := &SoonestResetSelector{now: func() time.Time { return now }}
			assertIDs(t, pickIDs(t, selector, "claude", len(tt.want), tt.auths...), tt.want...)
		})
	}
}

func TestSoonestResetSelectorReprobesAfterInterval(t *testing.T) {
	now := time.Now()
	clock := now
	selector := &SoonestResetSelector{now: func() time.Time { return clock }}
	auths := []*Auth{claudeResetAuth("a", now, 24*time.Hour, "0.1", "0.1"), {ID: "b", Provider: "claude"}}
	assertIDs(t, pickIDs(t, selector, "claude", 2, auths...), "b", "a")
	clock = now.Add(soonestResetProbeInterval)
	assertIDs(t, pickIDs(t, selector, "claude", 2, auths...), "b", "a")
	selector.ForgetAuth("b")
	assertIDs(t, pickIDs(t, selector, "claude", 2, auths...), "b", "a")
}

func TestSoonestResetSelectorCodexWindows(t *testing.T) {
	now := time.Now()
	// The five-hour window resets sooner on "a", but only the weekly window decides order.
	a := codexResetAuth("a", now, map[string]string{
		"x-codex-primary-window-minutes": "300", "x-codex-primary-used-percent": "10", "x-codex-primary-reset-after-seconds": "60",
		"x-codex-secondary-window-minutes": "10080", "x-codex-secondary-used-percent": "10", "x-codex-secondary-reset-after-seconds": "400000",
	})
	weeklyPrimary := codexResetAuth("b", now, map[string]string{
		"x-codex-primary-window-minutes": "10080", "x-codex-primary-used-percent": "80",
		"x-codex-primary-reset-at": fmt.Sprint(now.Add(time.Hour).Unix()),
	})
	assertIDs(t, pickIDs(t, &SoonestResetSelector{}, "codex", 2, a, weeklyPrimary), "b", "b")

	full := codexResetAuth("c", now, map[string]string{
		"x-codex-primary-window-minutes": "10080", "x-codex-primary-used-percent": "100", "x-codex-primary-reset-after-seconds": "60",
	})
	assertIDs(t, pickIDs(t, &SoonestResetSelector{}, "codex", 2, a, full), "a", "a")
}

func TestSoonestResetSelectorKeepsAffinityBinding(t *testing.T) {
	now := time.Now()
	selector := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{Fallback: &SoonestResetSelector{}, TTL: time.Hour})
	pick := func(session string, auths ...*Auth) string {
		opts := cliproxyexecutor.Options{Headers: http.Header{"X-Session-Id": []string{session}}}
		picked, err := selector.Pick(context.Background(), "claude", "claude-test", opts, auths)
		if err != nil {
			t.Fatalf("Pick() error = %v", err)
		}
		return picked.ID
	}
	a := claudeResetAuth("a", now, 24*time.Hour, "0.1", "0.1")
	b := claudeResetAuth("b", now, 48*time.Hour, "0.1", "0.1")
	if got := pick("one", a, b); got != "a" {
		t.Fatalf("new session picked %s, want a", got)
	}
	b = claudeResetAuth("b", now, time.Hour, "0.1", "0.1")
	if got := pick("one", a, b); got != "a" {
		t.Fatalf("bound session moved to %s, want a", got)
	}
	if got := pick("two", a, b); got != "b" {
		t.Fatalf("new session picked %s, want b", got)
	}
}

func TestSoonestResetSelectorConcurrentPicks(t *testing.T) {
	now := time.Now()
	selector := &SoonestResetSelector{}
	auths := []*Auth{claudeResetAuth("a", now, time.Hour, "0.1", "0.1"), {ID: "b", Provider: "claude"}}
	var mu sync.Mutex
	counts := map[string]int{}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			picked, err := selector.Pick(context.Background(), "claude", "", cliproxyexecutor.Options{}, auths)
			if err != nil {
				t.Errorf("Pick() error = %v", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			counts[picked.ID]++
		})
	}
	wg.Wait()
	if counts["b"] != 1 {
		t.Fatalf("unknown credential probed %d times, want 1", counts["b"])
	}
}

func TestSoonestResetSelectorFableWindow(t *testing.T) {
	now := time.Now()
	const fable, opus = "claude-fable-5-2", "claude-opus-5-5"
	day := 24 * time.Hour
	withFable := func(auth *Auth, reset time.Duration, used string, modelScoped bool) *Auth {
		signals := map[string]string{
			"Anthropic-Ratelimit-Unified-7d_oi-Reset":       fmt.Sprint(now.Add(reset).Unix()),
			"Anthropic-Ratelimit-Unified-7d_oi-Utilization": used,
		}
		if modelScoped {
			auth.ModelStates = map[string]*ModelState{fable: {Status: StatusActive, Quota: QuotaState{ObservedAt: now, Signals: signals}}}
			return auth
		}
		for key, value := range signals {
			auth.Quota.Signals[key] = value
		}
		return auth
	}
	account := func(id string, reset time.Duration, used string) *Auth {
		return claudeResetAuth(id, now, reset, used, "0.1")
	}

	tests := []struct {
		name  string
		model string
		auths []*Auth
		want  string
	}{
		{"fable reset decides", fable, []*Auth{withFable(account("a", day, "0.1"), 5*day, "0.1", true), withFable(account("b", 3*day, "0.1"), 2*day, "0.1", true)}, "b"},
		{"other models ignore it", opus, []*Auth{withFable(account("a", day, "0.1"), 5*day, "1.0", false), withFable(account("b", 3*day, "0.1"), 2*day, "0.1", false)}, "a"},
		{"fable exhausted is last", fable, []*Auth{withFable(account("a", day, "0.1"), day, "1.0", true), account("b", 3*day, "0.1")}, "b"},
		{"credential snapshot is used", fable, []*Auth{withFable(account("a", day, "0.1"), day, "1.0", false), account("b", 3*day, "0.1")}, "b"},
		{"shared week exhausted is last", fable, []*Auth{withFable(account("a", day, "1.0"), day, "0.1", true), account("b", 3*day, "0.1")}, "b"},
		{"elapsed fable window falls back", fable, []*Auth{withFable(account("a", day, "0.1"), -day, "1.0", true), account("b", 3*day, "0.1")}, "a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			selector := &SoonestResetSelector{now: func() time.Time { return now }}
			picked, err := selector.Pick(context.Background(), "claude", tt.model, cliproxyexecutor.Options{}, tt.auths)
			if err != nil {
				t.Fatalf("Pick() error = %v", err)
			}
			if picked.ID != tt.want {
				t.Fatalf("picked %s, want %s", picked.ID, tt.want)
			}
		})
	}
}
