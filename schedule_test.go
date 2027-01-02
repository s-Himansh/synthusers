package synthusers

import (
	"context"
	"testing"
	"time"
)

// After a start, every site gets its first visit within the default interval,
// or its own when shorter, however rarely it is visited after that.
func TestFirstVisitDoesNotWaitForTheSitesInterval(t *testing.T) {
	now := time.Now()
	store := NewMemoryStore()
	e := New(Config{Interval: 5 * time.Minute, Now: func() time.Time { return now }}, store)
	longest := map[string]time.Duration{
		"default": 5 * time.Minute, "daily": 5 * time.Minute, "often": 30 * time.Second, "subsecond": time.Second,
	}
	for id, interval := range map[string]time.Duration{"default": 0, "daily": 24 * time.Hour, "often": 30 * time.Second, "subsecond": time.Millisecond} {
		if err := e.AddTarget(Target{ID: id, StartURL: "http://shop.test", Interval: Duration(interval), Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	stopped, cancel := context.WithCancel(t.Context())
	cancel() // only the start-up seeding matters here
	e.Start(stopped)

	targets, err := store.ListTargets(t.Context())
	if err != nil || len(targets) != len(longest) {
		t.Fatalf("targets: %d %v", len(targets), err)
	}
	for _, target := range targets {
		wait := e.lastRun[target.ID].Add(e.intervalOf(target)).Sub(now)
		if wait < 0 || wait > longest[target.ID] {
			t.Errorf("%s: first visit after %s, want at most %s", target.ID, wait, longest[target.ID])
		}
	}
}
