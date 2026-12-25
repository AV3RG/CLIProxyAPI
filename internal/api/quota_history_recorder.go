package api

import (
	"math"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/quotahistory"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const quotaHistoryInterval = time.Minute

// startQuotaHistoryRecorder samples observed quota until the returned function is called,
// which takes a final sample.
func (s *Server) startQuotaHistoryRecorder() func() {
	if s.handlers == nil || s.handlers.AuthManager == nil {
		return func() {}
	}
	manager := s.handlers.AuthManager
	stop := make(chan struct{})
	var done sync.WaitGroup
	done.Go(func() {
		ticker := time.NewTicker(quotaHistoryInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				recordQuotaHistory(quotahistory.Default(), manager.List())
			case <-stop:
				recordQuotaHistory(quotahistory.Default(), manager.List())
				return
			}
		}
	})
	return func() {
		close(stop)
		done.Wait()
	}
}

// recordQuotaHistory stores each credential's latest weekly reading. It uses quota already
// observed on normal responses and sends no requests. Keys match the panel's: the file name.
func recordQuotaHistory(store *quotahistory.Store, auths []*auth.Auth) {
	for _, credential := range auths {
		name := strings.TrimSpace(credential.FileName)
		if name == "" || credential.Quota.ObservedAt.IsZero() {
			continue
		}
		remaining, ok := auth.WeeklyQuotaRemaining(credential)
		if !ok {
			continue
		}
		store.Record(name, quotahistory.Sample{
			T: credential.Quota.ObservedAt.UnixMilli(),
			R: math.Round(remaining*100) / 100,
		})
	}
}
