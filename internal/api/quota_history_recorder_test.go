package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/quotahistory"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestRecordQuotaHistoryUsesWeeklyReadings(t *testing.T) {
	now := time.Now()
	credential := func(file, provider string, headers map[string]string) *auth.Auth {
		a := &auth.Auth{ID: file, FileName: file, Provider: provider}
		h := http.Header{}
		for key, value := range headers {
			h.Set(key, value)
		}
		a.Quota.ObserveResponseHeadersForProvider(provider, h, now)
		return a
	}
	store := quotahistory.NewStore()
	recordQuotaHistory(store, []*auth.Auth{
		credential("claude.json", "claude", map[string]string{
			"anthropic-ratelimit-unified-7d-utilization": "0.07",
			"anthropic-ratelimit-unified-5h-utilization": "0.9",
		}),
		credential("codex.json", "codex", map[string]string{
			"x-codex-primary-window-minutes": "300", "x-codex-primary-used-percent": "80",
			"x-codex-secondary-window-minutes": "10080", "x-codex-secondary-used-percent": "25",
		}),
		// No utilization must not be read as an untouched account.
		credential("unmeasured.json", "claude", map[string]string{"anthropic-ratelimit-unified-status": "allowed"}),
		credential("", "claude", map[string]string{"anthropic-ratelimit-unified-7d-utilization": "0.5"}),
		{ID: "idle", FileName: "idle.json", Provider: "claude"},
	})
	got := store.Snapshot()
	if len(got) != 2 || len(got["claude.json"]) != 1 || got["claude.json"][0].R != 93 ||
		len(got["codex.json"]) != 1 || got["codex.json"][0].R != 75 || got["codex.json"][0].T != now.UnixMilli() {
		t.Fatalf("unexpected history %v", got)
	}
}
