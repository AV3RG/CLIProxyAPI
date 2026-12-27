package cliproxy

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func routingStateService(t *testing.T, cfg *config.Config, auths ...*coreauth.Auth) (*Service, coreauth.Selector) {
	t.Helper()
	selector := newRoutingSelector(normalizedRoutingRuntimeState(cfg))
	if affinity, ok := selector.(*coreauth.SessionAffinitySelector); ok {
		t.Cleanup(affinity.Stop)
	}
	manager := coreauth.NewManager(nil, selector, nil)
	for _, auth := range auths {
		if _, err := manager.Register(coreauth.WithSkipPersist(context.Background()), auth); err != nil {
			t.Fatalf("Register(%s) error = %v", auth.ID, err)
		}
	}
	return &Service{cfg: cfg, coreManager: manager}, selector
}

func TestRoutingStateSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	openStore := func() {
		t.Helper()
		if err := kvstore.ConfigureLocal(true, path); err != nil {
			t.Fatalf("ConfigureLocal() error = %v", err)
		}
	}
	openStore()
	t.Cleanup(func() { _ = kvstore.ShutdownLocal() })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := &config.Config{Routing: config.RoutingConfig{SessionAffinity: true, SessionAffinityTTL: "1h"}}
	newAuth := func(id string) *coreauth.Auth {
		return &coreauth.Auth{ID: id, Provider: "claude", Status: coreauth.StatusActive}
	}
	observed := newAuth("a")
	observed.Quota = coreauth.QuotaState{
		ObservedAt: time.Now(),
		Signals:    map[string]string{"Anthropic-Ratelimit-Unified-7d-Utilization": "0.25"},
	}

	before, selector := routingStateService(t, cfg, observed, newAuth("b"))
	before.startRoutingStatePersistence(ctx)
	opts := cliproxyexecutor.Options{Headers: http.Header{"X-Session-Id": []string{"conversation"}}}
	if _, err := selector.Pick(ctx, "claude", "claude-test", opts, []*coreauth.Auth{newAuth("b")}); err != nil {
		t.Fatalf("Pick() error = %v", err)
	}
	if err := before.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}

	openStore()
	// A service that failed before restoring must not wipe the saved state.
	failed, _ := routingStateService(t, cfg)
	failed.saveRoutingState()

	after, selector := routingStateService(t, cfg, newAuth("a"), newAuth("b"))
	after.startRoutingStatePersistence(ctx)
	restored, _ := after.coreManager.GetByID("a")
	if got, ok := coreauth.WeeklyQuotaRemaining(restored); !ok || got != 75 {
		t.Fatalf("remaining after restart = %v, %v; want 75", got, ok)
	}
	picked, err := selector.Pick(ctx, "claude", "claude-test", opts, []*coreauth.Auth{newAuth("a"), newAuth("b")})
	if err != nil || picked.ID != "b" {
		t.Fatalf("conversation after restart picked %v, %v; want b", picked, err)
	}
}

func TestRoutingStateNotSavedInHomeMode(t *testing.T) {
	if err := kvstore.ConfigureLocal(true, filepath.Join(t.TempDir(), "kv.db")); err != nil {
		t.Fatalf("ConfigureLocal() error = %v", err)
	}
	t.Cleanup(func() { _ = kvstore.ShutdownLocal() })
	service, _ := routingStateService(t, &config.Config{Home: config.HomeConfig{Enabled: true}})
	service.routingState.restored = true
	service.saveRoutingState()
	var out any
	if _, found, err := kvstore.KVGetJSONRequired(context.Background(), quotaObservationsKey, &out); found || err != nil {
		t.Fatalf("found = %v, err = %v; want nothing saved", found, err)
	}
}
