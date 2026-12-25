package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/quotahistory"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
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

// A completed request must reach the shared history with no panel involved.
func TestQuotaHistoryRecorderSavesCompletedRequests(t *testing.T) {
	const file = "claude-recorder-test.json"
	manager := auth.NewManager(nil, nil, nil)
	if _, err := manager.Register(context.Background(), &auth.Auth{ID: file, FileName: file, Provider: "claude", Status: auth.StatusActive}); err != nil {
		t.Fatal(err)
	}
	server := &Server{handlers: &handlers.BaseAPIHandler{AuthManager: manager}}
	stop := server.startQuotaHistoryRecorder()

	ctx := logging.WithResponseHeadersHolder(context.Background())
	logging.SetResponseHeaders(ctx, http.Header{"Anthropic-Ratelimit-Unified-7d-Utilization": {"0.42"}})
	manager.MarkResult(ctx, auth.Result{AuthID: file, Provider: "claude", Model: "claude-test", Success: true})
	stop()

	got := quotahistory.Default().Snapshot()[file]
	if len(got) != 1 || got[0].R != 58 {
		t.Fatalf("history = %v, want one sample with 58%% left", got)
	}
}
