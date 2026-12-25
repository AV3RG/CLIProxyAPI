// Package quotahistory keeps the quota samples recorded by the server and the
// management panel, so every browser draws burn rates and run-out projections from one shared
// history instead of its own local copy.
package quotahistory

import (
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MoeForge/moego/json"
	log "github.com/sirupsen/logrus"
)

const (
	// Keep is how far back samples are kept.
	Keep = 21 * 24 * time.Hour
	// maxSamples bounds one series; a sample every minute for Keep fits.
	maxSamples = 21 * 24 * 60
	// maxSeries bounds the number of tracked quota windows.
	maxSeries = 2000
	// maxKeyLen bounds a series key (a credential cache key or lane name).
	maxKeyLen = 512
	// futureSkew tolerates clients whose clocks run ahead of the server.
	futureSkew = 10 * time.Minute
	// duplicateGap collapses repeated equal readings taken within this gap.
	duplicateGap = time.Minute
	flushDelay   = 5 * time.Second
	// unchangedGap spaces out Record samples while a reading stays the same.
	unchangedGap = 15 * time.Minute
	// minRise is the smallest increase Record treats as a refill. A slow response
	// carries the reading from when it started, so a small rise is usually stale;
	// keeping it would make the next sample count the same usage twice.
	minRise = 5
)

// Sample is one reading of a quota window: Unix milliseconds and remaining percent (0..100).
type Sample struct {
	T int64   `json:"t"`
	R float64 `json:"r"`
}

// History maps a quota window key to its samples, oldest first.
type History map[string][]Sample

// Store holds the shared history. It is safe for concurrent use.
type Store struct {
	mu     sync.Mutex
	path   string
	series History
	timer  *time.Timer
	dirty  bool
	closed bool
	now    func() time.Time
}

// NewStore returns an empty in-memory store.
func NewStore() *Store {
	return &Store{series: History{}, now: time.Now}
}

var defaultStore = NewStore()

// Default returns the process-wide store.
func Default() *Store { return defaultStore }

// Load sets the persistence file and merges its content into the store.
// A missing file is not an error.
func (s *Store) Load(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.path = path
	data, errRead := os.ReadFile(path)
	if errors.Is(errRead, os.ErrNotExist) {
		return nil
	}
	if errRead != nil {
		return errRead
	}
	var stored History
	if errUnmarshal := json.Unmarshal(data, &stored); errUnmarshal != nil {
		return errUnmarshal
	}
	s.mergeLocked(stored)
	return nil
}

// Merge adds samples to the store and returns the full history afterwards.
// Invalid samples are dropped; samples at an instant already stored replace it.
func (s *Store) Merge(in History) History {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mergeLocked(in) {
		s.scheduleFlushLocked()
	}
	return s.snapshotLocked()
}

// Record adds one server-side reading unless it is older than the last sample,
// repeats it too soon, or looks like a stale response.
func (s *Store) Record(key string, sample Sample) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if samples := s.series[key]; len(samples) > 0 {
		last := samples[len(samples)-1]
		if sample.T <= last.T ||
			(sample.R > last.R && sample.R-last.R < minRise) ||
			(sample.R == last.R && sample.T-last.T < unchangedGap.Milliseconds()) {
			return
		}
	}
	if s.mergeLocked(History{key: {sample}}) {
		s.scheduleFlushLocked()
	}
}

// Snapshot returns a copy of the history with expired samples removed.
func (s *Store) Snapshot() History {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *Store) mergeLocked(in History) bool {
	now := s.now()
	from := now.Add(-Keep).UnixMilli()
	until := now.Add(futureSkew).UnixMilli()
	if len(s.series)+len(in) > maxSeries {
		maps.DeleteFunc(s.series, func(_ string, samples []Sample) bool {
			return len(samples) == 0 || samples[len(samples)-1].T < from
		})
	}
	changed := false
	for rawKey, samples := range in {
		key := strings.TrimSpace(rawKey)
		if key == "" || len(key) > maxKeyLen {
			continue
		}
		existing, known := s.series[key]
		if !known && len(s.series) >= maxSeries {
			continue
		}
		merged := append([]Sample(nil), existing...)
		for _, sample := range samples {
			if sample.T < from || sample.T > until || math.IsNaN(sample.R) || sample.R < 0 || sample.R > 100 {
				continue
			}
			merged = append(merged, sample)
		}
		if len(merged) == len(existing) {
			continue
		}
		s.series[key] = compact(merged, from)
		changed = true
	}
	return changed
}

// compact sorts samples, keeps the last reading per instant, drops expired
// samples and equal readings within duplicateGap, and caps the length.
func compact(samples []Sample, from int64) []Sample {
	sort.SliceStable(samples, func(i, j int) bool { return samples[i].T < samples[j].T })
	out := samples[:0]
	for _, sample := range samples {
		if sample.T < from {
			continue
		}
		if n := len(out); n > 0 {
			last := out[n-1]
			if last.T == sample.T {
				out[n-1] = sample
				continue
			}
			if last.R == sample.R && sample.T-last.T < duplicateGap.Milliseconds() {
				continue
			}
		}
		out = append(out, sample)
	}
	if len(out) > maxSamples {
		out = out[len(out)-maxSamples:]
	}
	return append([]Sample(nil), out...)
}

func (s *Store) snapshotLocked() History {
	from := s.now().Add(-Keep).UnixMilli()
	out := make(History, len(s.series))
	for key, samples := range s.series {
		start := sort.Search(len(samples), func(i int) bool { return samples[i].T >= from })
		if start == len(samples) {
			delete(s.series, key)
			continue
		}
		out[key] = append([]Sample(nil), samples[start:]...)
	}
	return out
}

func (s *Store) scheduleFlushLocked() {
	s.dirty = true
	if s.closed {
		if errFlush := s.flushLocked(); errFlush != nil {
			log.Warnf("quota history: failed to persist samples: %v", errFlush)
		}
		return
	}
	if s.path == "" || s.timer != nil {
		return
	}
	s.timer = time.AfterFunc(flushDelay, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.timer = nil
		if errFlush := s.flushLocked(); errFlush != nil {
			log.Warnf("quota history: failed to persist samples: %v", errFlush)
		}
	})
}

// Close writes pending samples and writes any later merge immediately.
// Call it on shutdown, when the delayed flush timer may never fire.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	return s.flushLocked()
}

func (s *Store) flushLocked() error {
	if !s.dirty || s.path == "" {
		return nil
	}
	data, errMarshal := json.Marshal(s.snapshotLocked())
	if errMarshal != nil {
		return errMarshal
	}
	if errMkdir := os.MkdirAll(filepath.Dir(s.path), 0o700); errMkdir != nil {
		return errMkdir
	}
	tmp := s.path + ".tmp"
	if errWrite := os.WriteFile(tmp, data, 0o600); errWrite != nil {
		return errWrite
	}
	if errRename := os.Rename(tmp, s.path); errRename != nil {
		return errRename
	}
	s.dirty = false
	return nil
}
