package cliproxy

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

const (
	quotaObservationsKey = "cpa:routing-state:v1:quota"
	sessionBindingsKey   = "cpa:routing-state:v1:session-bindings"
	// routingStateTTL outlives the longest quota window; bindings also carry their own expiry.
	routingStateTTL          = 8 * 24 * time.Hour
	routingStateSaveInterval = time.Minute
	routingStateSaveTimeout  = 10 * time.Second
)

// routingStatePersister keeps observed quota and session bindings across restarts in the
// local KV store, so routing neither re-probes credentials nor moves live conversations.
type routingStatePersister struct {
	mu sync.Mutex
	// restored guards against a failed startup overwriting saved state with nothing.
	restored bool
	written  map[string][]byte
}

func (p *routingStatePersister) restore(ctx context.Context, manager *coreauth.Manager) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.restored = true

	var quota map[string]coreauth.QuotaObservation
	if _, found, errGet := kvstore.KVGetJSONRequired(ctx, quotaObservationsKey, &quota); errGet != nil {
		log.Warnf("failed to load saved quota observations: %v", errGet)
	} else if found {
		log.Infof("restored quota observations for %d of %d credentials", manager.RestoreQuotaObservations(quota), len(quota))
	}
	var bindings []coreauth.SessionBindingRecord
	if _, found, errGet := kvstore.KVGetJSONRequired(ctx, sessionBindingsKey, &bindings); errGet != nil {
		log.Warnf("failed to load saved session bindings: %v", errGet)
	} else if found {
		log.Infof("restored %d of %d session bindings", manager.RestoreSessionBindings(bindings), len(bindings))
	}
}

func (p *routingStatePersister) save(ctx context.Context, manager *coreauth.Manager) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.restored {
		return
	}
	p.write(ctx, quotaObservationsKey, manager.QuotaObservations())
	p.write(ctx, sessionBindingsKey, manager.SessionBindings())
}

// write stores value unless it is unchanged since the last successful write.
func (p *routingStatePersister) write(ctx context.Context, key string, value any) {
	raw, errMarshal := json.Marshal(value)
	if errMarshal != nil {
		log.Warnf("failed to encode routing state: %v", errMarshal)
		return
	}
	if bytes.Equal(p.written[key], raw) {
		return
	}
	stored, errSet := kvstore.KVSetBytesRequired(ctx, key, raw, routingStateTTL)
	if errSet != nil {
		log.Warnf("failed to save routing state: %v", errSet)
		return
	}
	if !stored {
		return
	}
	if p.written == nil {
		p.written = make(map[string][]byte)
	}
	p.written[key] = raw
}

// startRoutingStatePersistence restores saved routing state and saves it every minute
// until ctx is done. Shutdown saves it a last time.
func (s *Service) startRoutingStatePersistence(ctx context.Context) {
	s.routingState.restore(ctx, s.coreManager)
	go func() {
		ticker := time.NewTicker(routingStateSaveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.saveRoutingState()
			}
		}
	}()
}

func (s *Service) saveRoutingState() {
	// In Home mode the KV store is shared by the cluster and Home owns scheduling.
	if cfg := s.currentConfig(); s.coreManager == nil || cfg == nil || cfg.Home.Enabled {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), routingStateSaveTimeout)
	defer cancel()
	s.routingState.save(ctx, s.coreManager)
}
