package demand

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Cordtus/gh-runner-scaler/internal/domain"
)

func TestTrackerPersistsDeduplicatedDemandAndClearsCompletedJob(t *testing.T) {
	now := time.Date(2026, 7, 25, 18, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "demand.json")
	tracker, err := NewTracker(path, 30*time.Minute, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	job := domain.QueuedJob{ID: 42, Repo: "Cordtus/poolbet", Labels: []string{"runner-class-node"}, QueuedAt: now}

	if err := tracker.Queue("node", job); err != nil {
		t.Fatal(err)
	}
	if err := tracker.Queue("node", job); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewTracker(path, 30*time.Minute, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Snapshot("node").QueuedJobs; got != 1 {
		t.Fatalf("reloaded queued jobs = %d, want 1", got)
	}

	if err := reloaded.Clear("node", job.ID); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Snapshot("node").QueuedJobs; got != 0 {
		t.Fatalf("queued jobs after completion = %d, want 0", got)
	}
}

func TestTrackerExpiresAbandonedDemand(t *testing.T) {
	now := time.Date(2026, 7, 25, 18, 0, 0, 0, time.UTC)
	tracker, err := NewTracker(filepath.Join(t.TempDir(), "demand.json"), 30*time.Minute, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.Queue("node", domain.QueuedJob{ID: 7, QueuedAt: now}); err != nil {
		t.Fatal(err)
	}

	now = now.Add(31 * time.Minute)
	if got := tracker.Snapshot("node").QueuedJobs; got != 0 {
		t.Fatalf("expired queued jobs = %d, want 0", got)
	}
}

// A job GitHub queued long ago stays live while the scaler keeps observing
// it: expiry measures observation recency, not GitHub-side age. Before the
// ObservedAt field, an 18h-old queued job was re-pruned instantly after
// every audit refresh and stayed invisible to demand (cosmoclerk bug).
func TestTrackerKeepsOldQueuedJobWhileObserved(t *testing.T) {
	now := time.Date(2026, 7, 25, 18, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	tracker, err := NewTracker(filepath.Join(t.TempDir(), "demand.json"), 30*time.Minute, clock)
	if err != nil {
		t.Fatal(err)
	}
	queuedAt := now.Add(-18 * time.Hour)
	if err := tracker.Queue("cosmoclerk", domain.QueuedJob{ID: 91, QueuedAt: queuedAt}); err != nil {
		t.Fatal(err)
	}

	for cycle := 1; cycle <= 3; cycle++ {
		now = now.Add(20 * time.Minute)
		if err := tracker.Replace("cosmoclerk", []domain.QueuedJob{{ID: 91, QueuedAt: queuedAt}}); err != nil {
			t.Fatal(err)
		}
		if got := tracker.Snapshot("cosmoclerk").QueuedJobs; got != 1 {
			t.Fatalf("observed demand expired at cycle %d: queued jobs = %d, want 1", cycle, got)
		}
	}

	now = now.Add(31 * time.Minute)
	if got := tracker.Snapshot("cosmoclerk").QueuedJobs; got != 0 {
		t.Fatalf("unobserved demand expired = %d, want 0", got)
	}
}
