package daemon

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/Cordtus/gh-runner-scaler/internal/domain"
)

type runnerLifecycle struct {
	jobs map[string]struct{}
}

func (d *Daemon) collectLogDerivedMetrics(ctx context.Context) {
	if d.metrics == nil || d.logStore == nil {
		return
	}

	version := d.logStore.Version()
	lifecycle, logCandidates, cached := d.cachedLogDerivedMetrics(version)
	if !cached {
		var entries []domain.LogEntry
		version, entries = d.logStore.SnapshotWithVersion()
		lifecycle = buildLifecycleMetrics(entries)
		logCandidates = selectLogEntries(entries)
		d.storeLogDerivedMetrics(version, lifecycle, logCandidates)
	}
	if err := d.metrics.PushLifecycleMetrics(ctx, lifecycle); err != nil {
		d.log.Error("failed to push lifecycle metrics", "error", err)
	}

	logEntries := d.logDelivered.filterNew(logCandidates, logEventKey)
	if len(logEntries) == 0 {
		return
	}
	if len(logEntries) > logDeliveryBatchLimit {
		logEntries = logEntries[:logDeliveryBatchLimit]
	}

	if err := d.metrics.PushLogs(ctx, logEntries); err != nil {
		d.log.Error("failed to push logs", "event_type", "log_delivery", "action", "push_failed", "error", err)
		return
	}
	d.logDelivered.markDelivered(logEntries, logEventKey, d.log, "logs")
}

func (d *Daemon) cachedLogDerivedMetrics(version uint64) (domain.LifecycleMetrics, []domain.LogEntry, bool) {
	d.analyticsMu.Lock()
	defer d.analyticsMu.Unlock()

	if d.logAnalyticsCached && d.logAnalyticsVersion == version {
		return d.cachedLifecycleMetrics, append([]domain.LogEntry(nil), d.cachedLogEntries...), true
	}
	return domain.LifecycleMetrics{}, nil, false
}

func (d *Daemon) storeLogDerivedMetrics(version uint64, lifecycle domain.LifecycleMetrics, logEntries []domain.LogEntry) {
	d.analyticsMu.Lock()
	defer d.analyticsMu.Unlock()

	d.cachedLifecycleMetrics = lifecycle
	d.cachedLogEntries = append(d.cachedLogEntries[:0], logEntries...)
	d.logAnalyticsVersion = version
	d.logAnalyticsCached = true
}

// logDeliveryMaxAge bounds how much retained history the first delivery after
// startup may backfill. The window is relative to the newest retained entry so
// a daemon restart does not push an unbounded store.
const (
	logDeliveryMaxAge     = time.Hour
	logDeliveryBatchLimit = 1000
)

// selectLogEntries returns the daemon log entries worth shipping to the log
// backend. The delivery-failure event is excluded so a broken push cannot
// feed its own errors back into the stream.
func selectLogEntries(entries []domain.LogEntry) []domain.LogEntry {
	if len(entries) == 0 {
		return nil
	}

	var newest time.Time
	for _, entry := range entries {
		if entry.Time.After(newest) {
			newest = entry.Time
		}
	}
	cutoff := newest.Add(-logDeliveryMaxAge)

	selected := make([]domain.LogEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.EventType == "log_delivery" {
			continue
		}
		if !entry.Time.IsZero() && entry.Time.Before(cutoff) {
			continue
		}
		selected = append(selected, entry)
	}
	return selected
}

func buildLifecycleMetrics(entries []domain.LogEntry) domain.LifecycleMetrics {
	metrics := domain.LifecycleMetrics{}
	if len(entries) == 0 {
		return metrics
	}

	sortedEntries := append([]domain.LogEntry(nil), entries...)
	sort.SliceStable(sortedEntries, func(i, j int) bool {
		return sortedEntries[i].Time.Before(sortedEntries[j].Time)
	})

	metrics.WindowStart = sortedEntries[0].Time.UTC().Format(time.RFC3339)
	metrics.WindowEnd = sortedEntries[len(sortedEntries)-1].Time.UTC().Format(time.RFC3339)

	queueStarts := make(map[string]time.Time)
	activeLifecycles := make(map[string]*runnerLifecycle)
	pendingRunnerJobs := make(map[string]map[string]struct{})
	var queueWaits []float64
	var lifecycleJobCounts []float64
	var scaleGaps []float64
	var lastScaleDownAt time.Time
	var scaleUpStarts, adoptions int
	adoptMarks := make(map[string]bool)

	for _, entry := range sortedEntries {
		switch {
		case entry.EventType == "workflow_job" && entry.Action == "queued":
			queueStarts[analyticsJobKey(entry)] = entry.Time
		case entry.EventType == "workflow_job" && entry.Action == "in_progress":
			key := analyticsJobKey(entry)
			if queuedAt, ok := queueStarts[key]; ok && !entry.Time.Before(queuedAt) {
				queueWaits = append(queueWaits, entry.Time.Sub(queuedAt).Seconds())
				delete(queueStarts, key)
			}
			if entry.Runner != "" {
				if lifecycle := activeLifecycles[entry.Runner]; lifecycle != nil {
					lifecycle.jobs[key] = struct{}{}
				} else {
					if pendingRunnerJobs[entry.Runner] == nil {
						pendingRunnerJobs[entry.Runner] = make(map[string]struct{})
					}
					pendingRunnerJobs[entry.Runner][key] = struct{}{}
				}
			}
		case entry.EventType == "scale_up" && entry.Action == "completed" && entry.Runner != "":
			lifecycle := &runnerLifecycle{jobs: make(map[string]struct{})}
			for key := range pendingRunnerJobs[entry.Runner] {
				lifecycle.jobs[key] = struct{}{}
			}
			delete(pendingRunnerJobs, entry.Runner)
			activeLifecycles[entry.Runner] = lifecycle
		case entry.EventType == "scale_up" && entry.Action == "started" && entry.Runner != "":
			scaleUpStarts++
			if adoptMarks[entry.Runner] {
				// An in-place registration: the adopt log precedes the
				// provisioning start for the same runner name.
				adoptions++
				delete(adoptMarks, entry.Runner)
			}
		case entry.EventType == "scale_up" && entry.Action == "adopting" && entry.Runner != "":
			adoptMarks[entry.Runner] = true
		case entry.EventType == "scale_up" && entry.Action == "requested":
			if !lastScaleDownAt.IsZero() && !entry.Time.Before(lastScaleDownAt) {
				scaleGaps = append(scaleGaps, entry.Time.Sub(lastScaleDownAt).Seconds())
				lastScaleDownAt = time.Time{}
			}
		case entry.EventType == "scale_down" && entry.Action == "started" && entry.Runner != "":
			if lifecycle := activeLifecycles[entry.Runner]; lifecycle != nil {
				lifecycleJobCounts = append(lifecycleJobCounts, float64(len(lifecycle.jobs)))
				delete(activeLifecycles, entry.Runner)
			}
			delete(pendingRunnerJobs, entry.Runner)
			lastScaleDownAt = entry.Time
		}
	}

	metrics.QueueWaitSamples = len(queueWaits)
	metrics.AvgQueueWaitS = average(queueWaits)
	metrics.P95QueueWaitS = percentile(queueWaits, 0.95)
	metrics.LifecycleSamples = len(lifecycleJobCounts)
	metrics.AvgJobsPerLifecycle = average(lifecycleJobCounts)
	metrics.ReusedLifecyclePct = reusedLifecyclePct(lifecycleJobCounts)
	metrics.ScaleDownToScaleUpSamples = len(scaleGaps)
	metrics.AvgScaleDownToScaleUpS = average(scaleGaps)
	metrics.AdoptionSamples = adoptions
	if scaleUpStarts > 0 {
		metrics.AdoptionPct = float64(adoptions) / float64(scaleUpStarts) * 100
	}
	return metrics
}

func analyticsJobKey(entry domain.LogEntry) string {
	if entry.JobID != 0 {
		return strconv.FormatInt(entry.JobID, 10)
	}
	return fmt.Sprintf("%s|%d|%d|%s|%s", entry.Repo, entry.RunID, entry.RunAttempt, entry.Workflow, entry.Job)
}

func average(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	total := 0.0
	for _, value := range values {
		total += value
	}
	return total / float64(len(values))
}

func percentile(values []float64, target float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	if target <= 0 {
		return sorted[0]
	}
	if target >= 1 {
		return sorted[len(sorted)-1]
	}
	index := int(target*float64(len(sorted)-1) + 0.999999999)
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

func reusedLifecyclePct(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	reused := 0
	for _, value := range values {
		if value > 1 {
			reused++
		}
	}
	return float64(reused) / float64(len(values)) * 100
}
