package auth

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// soonestResetProbeInterval bounds how often a credential with no known weekly reset is
// preferred over credentials whose reset is known.
const soonestResetProbeInterval = 10 * time.Minute

// SoonestResetSelector spends the credential whose weekly quota window resets first, so
// quota that is about to be refilled is not left unused.
//
// It reads the passive quota snapshot recorded from upstream responses and never issues
// quota requests itself. Within the highest available priority tier:
//  1. A credential with no known weekly reset is probed at most once per
//     soonestResetProbeInterval, because serving a request is how its reset is learned.
//  2. Otherwise the earliest known weekly reset wins.
//  3. Credentials with an unknown reset follow, then those with an exhausted window.
//
// Fable requests are ranked by Claude's separate weekly Fable window when it is known.
//
// Ties and pools without quota data fall back to round-robin.
type SoonestResetSelector struct {
	roundRobin RoundRobinSelector
	now        func() time.Time

	mu         sync.Mutex
	lastProbed map[string]time.Time
}

// Pick selects the available auth whose weekly quota resets soonest.
func (s *SoonestResetSelector) Pick(ctx context.Context, provider, model string, opts cliproxyexecutor.Options, auths []*Auth) (*Auth, error) {
	if isAntigravityPromptCacheKeepalive(provider, auths, opts) {
		return nil, unboundKeepaliveError()
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	available, err := getSelectorAvailableAuths(ctx, auths, provider, model, now)
	if err != nil {
		return nil, err
	}
	available = preferCodexWebsocketAuths(ctx, provider, available)
	return s.roundRobin.Pick(ctx, provider, model, opts, s.preferred(available, model, now))
}

// ForgetAuth drops probe state for a removed credential.
func (s *SoonestResetSelector) ForgetAuth(authID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.lastProbed, authID)
}

// preferred narrows available to the best-ranked candidates, preserving input order.
func (s *SoonestResetSelector) preferred(available []*Auth, model string, now time.Time) []*Auth {
	var soonest, unknown, exhausted []*Auth
	var soonestReset time.Time
	for _, auth := range available {
		quota := weeklyQuotaOf(auth, model, now)
		switch {
		case quota.exhausted:
			exhausted = append(exhausted, auth)
		case quota.reset.IsZero():
			unknown = append(unknown, auth)
		case len(soonest) == 0 || quota.reset.Before(soonestReset):
			soonest, soonestReset = []*Auth{auth}, quota.reset
		case quota.reset.Equal(soonestReset):
			soonest = append(soonest, auth)
		}
	}
	if len(soonest) == 0 {
		if len(unknown) > 0 {
			return unknown
		}
		return exhausted
	}
	if probe := s.claimProbe(unknown, now); probe != nil {
		return []*Auth{probe}
	}
	return soonest
}

// claimProbe returns the first credential due for a probe and marks it as probed.
func (s *SoonestResetSelector) claimProbe(unknown []*Auth, now time.Time) *Auth {
	if len(unknown) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, auth := range unknown {
		if last, ok := s.lastProbed[auth.ID]; ok && now.Sub(last) < soonestResetProbeInterval {
			continue
		}
		if s.lastProbed == nil {
			s.lastProbed = make(map[string]time.Time)
		}
		s.lastProbed[auth.ID] = now
		return auth
	}
	return nil
}

type weeklyQuota struct {
	// reset is when the weekly window refills; zero when unknown or already elapsed.
	reset time.Time
	// exhausted reports that the weekly or short window is used up until a future reset.
	exhausted bool
}

type quotaWindow struct {
	reset time.Time
	full  bool
	// usedPercent is meaningful only when measured is true.
	usedPercent float64
	measured    bool
}

// WeeklyQuotaRemaining reports the percentage left in the auth's weekly window as of
// auth.Quota.ObservedAt. It is false when no weekly reading has been observed.
func WeeklyQuotaRemaining(auth *Auth) (float64, bool) {
	if auth == nil {
		return 0, false
	}
	weekly, _ := quotaWindowsOf(auth)
	if !weekly.measured {
		return 0, false
	}
	return min(max(100-weekly.usedPercent, 0), 100), true
}

func quotaWindowsOf(auth *Auth) (weekly, short quotaWindow) {
	switch strings.ToLower(strings.TrimSpace(auth.Provider)) {
	case "claude":
		return claudeQuotaWindow(auth.Quota.Signals, "7d"), claudeQuotaWindow(auth.Quota.Signals, "5h")
	case "codex":
		return codexQuotaWindows(auth.Quota)
	}
	return weekly, short
}

func weeklyQuotaOf(auth *Auth, model string, now time.Time) weeklyQuota {
	weekly, short := quotaWindowsOf(auth)
	sharedFull := weekly.full && weekly.reset.After(now)
	if fable := fableQuotaWindow(auth, model, now); !fable.reset.IsZero() {
		weekly = fable
	}
	var quota weeklyQuota
	if weekly.reset.After(now) {
		quota.reset = weekly.reset
		quota.exhausted = weekly.full
	}
	if sharedFull || (short.full && short.reset.After(now)) {
		quota.exhausted = true
	}
	return quota
}

// fableQuotaWindow returns Claude's separate weekly Fable window ("7d_oi") when model is a
// Fable model and the window has a known future reset. Only some responses carry it, so the
// model's own snapshot is read before the credential-wide one.
func fableQuotaWindow(auth *Auth, model string, now time.Time) quotaWindow {
	if !strings.EqualFold(strings.TrimSpace(auth.Provider), "claude") || !strings.Contains(strings.ToLower(model), "fable") {
		return quotaWindow{}
	}
	if state := existingModelState(auth, model); state != nil {
		if window := claudeQuotaWindow(state.Quota.Signals, "7d_oi"); window.reset.After(now) {
			return window
		}
	}
	if window := claudeQuotaWindow(auth.Quota.Signals, "7d_oi"); window.reset.After(now) {
		return window
	}
	return quotaWindow{}
}

func claudeQuotaWindow(signals map[string]string, window string) quotaWindow {
	prefix := "Anthropic-Ratelimit-Unified-" + window + "-"
	used, errUsed := strconv.ParseFloat(signals[prefix+"Utilization"], 64)
	return quotaWindow{
		reset:       unixSignal(signals[prefix+"Reset"]),
		full:        used >= 1 || strings.EqualFold(signals[prefix+"Status"], "rejected"),
		usedPercent: used * 100,
		measured:    errUsed == nil,
	}
}

// codexWeeklyWindowMinutes is the minimum length treated as a weekly window. Codex reports
// windows by position (primary, secondary), and some plans have only a weekly primary.
const codexWeeklyWindowMinutes = 6 * 24 * 60

func codexQuotaWindows(quota QuotaState) (weekly, short quotaWindow) {
	for _, name := range []string{"Primary", "Secondary"} {
		prefix := "X-Codex-" + name + "-"
		window := quotaWindow{reset: unixSignal(quota.Signals[prefix+"Reset-At"])}
		if window.reset.IsZero() && !quota.ObservedAt.IsZero() {
			if seconds, err := strconv.ParseInt(quota.Signals[prefix+"Reset-After-Seconds"], 10, 64); err == nil && seconds > 0 {
				window.reset = quota.ObservedAt.Add(time.Duration(seconds) * time.Second)
			}
		}
		used, errUsed := strconv.ParseFloat(quota.Signals[prefix+"Used-Percent"], 64)
		window.full = used >= 100
		window.usedPercent, window.measured = used, errUsed == nil
		minutes, _ := strconv.ParseInt(quota.Signals[prefix+"Window-Minutes"], 10, 64)
		if minutes >= codexWeeklyWindowMinutes {
			weekly = window
		} else {
			short = window
		}
	}
	return weekly, short
}

func unixSignal(value string) time.Time {
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}
