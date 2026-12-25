package quotahistory

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

var base = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func newTestStore(now *time.Time) *Store {
	s := NewStore()
	s.now = func() time.Time { return *now }
	return s
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func TestMergeCombinesClientsInTimeOrder(t *testing.T) {
	now := base
	s := newTestStore(&now)
	s.Merge(History{"a": {{T: ms(base.Add(-2 * time.Hour)), R: 90}, {T: ms(base), R: 80}}})
	got := s.Merge(History{"a": {{T: ms(base.Add(-time.Hour)), R: 85}}})["a"]
	want := []Sample{{ms(base.Add(-2 * time.Hour)), 90}, {ms(base.Add(-time.Hour)), 85}, {ms(base), 80}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestMergeDropsInvalidExpiredAndDuplicateSamples(t *testing.T) {
	now := base
	s := newTestStore(&now)
	got := s.Merge(History{
		"a": {
			{T: ms(base.Add(-Keep - time.Hour)), R: 50}, // expired
			{T: ms(base.Add(time.Hour)), R: 50},         // future
			{T: ms(base), R: 101},                       // out of range
			{T: ms(base.Add(-10 * time.Minute)), R: 70},
			{T: ms(base.Add(-10*time.Minute + 30*time.Second)), R: 70}, // same reading within a minute
		},
		"": {{T: ms(base), R: 10}},
	})
	if len(got) != 1 || len(got["a"]) != 1 || got["a"][0].R != 70 {
		t.Fatalf("unexpected history %v", got)
	}
}

func TestSnapshotExpiresOldSamples(t *testing.T) {
	now := base
	s := newTestStore(&now)
	s.Merge(History{"a": {{T: ms(base), R: 40}}})
	now = base.Add(10 * 24 * time.Hour)
	s.Merge(History{"b": {{T: ms(now), R: 30}}})
	now = base.Add(Keep + time.Minute)
	got := s.Snapshot()
	if _, ok := got["a"]; ok {
		t.Fatalf("expired series kept: %v", got)
	}
	if len(got["b"]) != 1 {
		t.Fatalf("live series lost: %v", got)
	}
}

func TestFirstReadingAfterHistoryFillsAndExpires(t *testing.T) {
	now := base
	store := newTestStore(&now)
	full := History{}
	for index := range maxSeries {
		full[strconv.Itoa(index)] = []Sample{{T: ms(now), R: 50}}
	}
	store.Merge(full)
	now = now.Add(Keep + time.Millisecond)
	path := filepath.Join(t.TempDir(), "history.dat")
	if err := store.Load(path); err != nil {
		t.Fatal(err)
	}
	reading := Sample{T: ms(now), R: 75}
	store.Merge(History{"new": {reading}})
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reloaded := newTestStore(&now)
	if err := reloaded.Load(path); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Snapshot(); len(got) != 1 || len(got["new"]) != 1 || got["new"][0] != reading {
		t.Fatalf("expected only the new reading, got %v", got)
	}
}

func TestCloseAndLoadRoundTrip(t *testing.T) {
	now := base
	path := filepath.Join(t.TempDir(), ".quota-history.dat")
	s := newTestStore(&now)
	if err := s.Load(path); err != nil {
		t.Fatalf("load missing file: %v", err)
	}
	s.Merge(History{"a": {{T: ms(base), R: 55.5}}})
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reloaded := newTestStore(&now)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.Snapshot()["a"]; len(got) != 1 || got[0].R != 55.5 {
		t.Fatalf("reloaded %v", got)
	}
}

func TestRecordSkipsRepeatsAndStaleReadings(t *testing.T) {
	now := base.Add(time.Hour)
	s := newTestStore(&now)
	for _, step := range []struct {
		after time.Duration
		r     float64
	}{
		{0, 90},
		{time.Minute, 90},       // unchanged too soon
		{2 * time.Minute, 88},   // used
		{3 * time.Minute, 90},   // late response with an older reading
		{4 * time.Minute, 88},   // back to the real value, unchanged too soon
		{time.Minute, 70},       // older than the last sample
		{17 * time.Minute, 88},  // unchanged long enough
		{18 * time.Minute, 100}, // refill
	} {
		s.Record("a", Sample{T: ms(base.Add(step.after)), R: step.r})
	}
	want := []Sample{{ms(base), 90}, {ms(base.Add(2 * time.Minute)), 88}, {ms(base.Add(17 * time.Minute)), 88}, {ms(base.Add(18 * time.Minute)), 100}}
	got := s.Snapshot()["a"]
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
