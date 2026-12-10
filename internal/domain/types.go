// Package domain defines shared value types used across the scaler.
// No package in domain/ imports from provider/ or engine/.
package domain

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// CachePrunePolicy controls opportunistic cleanup of shared cache paths.
type CachePrunePolicy struct {
	Enabled    bool
	Interval   time.Duration
	MaxAge     time.Duration
	TempMaxAge time.Duration
	Paths      []string
}

// ContainerStatus represents the runtime state of a container.
type ContainerStatus int

const (
	StatusUnknown ContainerStatus = iota
	StatusRunning
	StatusStopped
)

func (s ContainerStatus) String() string {
	switch s {
	case StatusRunning:
		return "running"
	case StatusStopped:
		return "stopped"
	default:
		return "unknown"
	}
}

// Container is a minimal representation of a managed container.
type Container struct {
	Name   string
	Status ContainerStatus
}

// Runner represents a GitHub Actions runner (or equivalent CI runner).
type Runner struct {
	ID     int64
	Name   string
	Status string // "online" / "offline"
	Busy   bool
	Labels []string
	IsAuto bool
}

// RunnerSnapshot is a point-in-time summary of the runner pool.
type RunnerSnapshot struct {
	Total     int
	Busy      int
	Idle      int
	Online    int
	Offline   int
	Auto      int
	Permanent int
	Runners   []Runner
}

// WebhookEventType classifies incoming webhook events.
type WebhookEventType int

const (
	EventUnknown WebhookEventType = iota
	EventJobQueued
	EventJobInProgress
	EventJobCompleted
	EventPush
)

// QueuedJob is a provider-agnostic unit of pending runner demand.
type QueuedJob struct {
	ID       int64     `json:"id"`
	Repo     string    `json:"repo"`
	Labels   []string  `json:"labels,omitempty"`
	QueuedAt time.Time `json:"queued_at"`
}

// CapacityDemand summarizes active queued work for a runner class.
type CapacityDemand struct {
	QueuedJobs int
	OldestAge  time.Duration
}

// WebhookEvent is a provider-agnostic representation of a webhook payload.
type WebhookEvent struct {
	Type          WebhookEventType
	EventType     string
	Action        string
	Repo          string // e.g. "ExampleOrg/example-repo"
	Ref           string // e.g. "refs/heads/main"
	DefaultBranch string // e.g. "main"
	Branch        string
	Commit        string
	Workflow      string
	Job           string
	JobID         int64
	Runner        string
	Status        string
	Conclusion    string
	RunID         int64
	RunAttempt    int
	Detail        string // human-readable summary for logging
	Labels        []string
}

// RunnerDetail is a per-runner entry in metrics payloads.
type RunnerDetail struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Busy   bool   `json:"busy"`
	IsAuto bool   `json:"is_auto"`
}

// RunnerMetrics is the runner pool state pushed to the metrics backend.
// JSON field names must match the Grafana dashboard queries exactly.
type RunnerMetrics struct {
	GroupID                string         `json:"group_id,omitempty"`
	TotalRunners           int            `json:"total_runners"`
	BusyRunners            int            `json:"busy_runners"`
	IdleRunners            int            `json:"idle_runners"`
	AvailableOnlineRunners int            `json:"available_online_runners"`
	OnlineRunners          int            `json:"online_runners"`
	OfflineRunners         int            `json:"offline_runners"`
	AutoRunners            int            `json:"auto_runners"`
	PermanentRunners       int            `json:"permanent_runners"`
	ProvisioningRunners    int            `json:"provisioning_runners"`
	QueuedJobs             int            `json:"queued_jobs"`
	OldestQueuedS          int            `json:"oldest_queued_s"`
	BaselineConfigured     bool           `json:"baseline_configured"`
	BaselineOnline         bool           `json:"baseline_online"`
	OverflowRunners        int            `json:"overflow_runners"`
	RunnerDistribution     string         `json:"runner_distribution_version,omitempty"`
	UtilizationPct         float64        `json:"utilization_pct"`
	RunnerInventoryStale   bool           `json:"runner_inventory_stale,omitempty"`
	RunnerInventoryAgeS    int            `json:"runner_inventory_age_s,omitempty"`
	RunnerInventoryAt      string         `json:"runner_inventory_at,omitempty"`
	RunnerInventoryError   string         `json:"runner_inventory_error,omitempty"`
	Runners                []RunnerDetail `json:"runners"`
}

// RunnerInventoryMeta describes the freshness of the runner inventory used for metrics.
type RunnerInventoryMeta struct {
	Stale     bool
	AgeS      int
	FetchedAt string
	Error     string
}

// WorkflowMetrics captures a single completed workflow run.
type WorkflowMetrics struct {
	RunID         int64  `json:"run_id,omitempty"`
	RunAttempt    int    `json:"run_attempt,omitempty"`
	Repo          string `json:"repo"`
	Workflow      string `json:"workflow"`
	Conclusion    string `json:"conclusion"`
	DurationS     int    `json:"duration_s"`
	RunNumber     int    `json:"run_number"`
	Event         string `json:"event"`
	Branch        string `json:"branch"`
	CompletedAt   string `json:"completed_at,omitempty"`
	FailedJob     string `json:"failed_job,omitempty"`
	FailedStep    string `json:"failed_step,omitempty"`
	FailureReason string `json:"failure_reason,omitempty"`
}

// IssueEvent captures a single warning/error-worthy daemon event for observability.
type IssueEvent struct {
	Level      string `json:"level"`
	Kind       string `json:"kind"`
	Reason     string `json:"reason"`
	Message    string `json:"message,omitempty"`
	Error      string `json:"error,omitempty"`
	Detail     string `json:"detail,omitempty"`
	EventType  string `json:"event_type,omitempty"`
	Action     string `json:"action,omitempty"`
	Repo       string `json:"repo,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Workflow   string `json:"workflow,omitempty"`
	Job        string `json:"job,omitempty"`
	JobID      int64  `json:"job_id,omitempty"`
	Runner     string `json:"runner,omitempty"`
	Container  string `json:"container,omitempty"`
	RunID      int64  `json:"run_id,omitempty"`
	RunAttempt int    `json:"run_attempt,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	ObservedAt string `json:"observed_at,omitempty"`
}

// LifecycleMetrics summarizes autoscaling behavior over the retained event history.
type LifecycleMetrics struct {
	WindowStart               string  `json:"window_start,omitempty"`
	WindowEnd                 string  `json:"window_end,omitempty"`
	QueueWaitSamples          int     `json:"queue_wait_samples"`
	AvgQueueWaitS             float64 `json:"avg_queue_wait_s"`
	P95QueueWaitS             float64 `json:"p95_queue_wait_s"`
	LifecycleSamples          int     `json:"lifecycle_samples"`
	AvgJobsPerLifecycle       float64 `json:"avg_jobs_per_lifecycle"`
	ReusedLifecyclePct        float64 `json:"reused_lifecycle_pct"`
	ScaleDownToScaleUpSamples int     `json:"scale_down_to_scale_up_samples"`
	AvgScaleDownToScaleUpS    float64 `json:"avg_scale_down_to_scale_up_s"`
}

// HostMetrics captures container and storage pool state.
type HostMetrics struct {
	GroupID                 string  `json:"group_id,omitempty"`
	ContainersRunning       int     `json:"containers_running"`
	ContainersStopped       int     `json:"containers_stopped"`
	RunnerContainersRunning *int    `json:"runner_containers_running,omitempty"`
	RunnerContainersStopped *int    `json:"runner_containers_stopped,omitempty"`
	CachePoolUsedGB         float64 `json:"cache_pool_used_gb,omitempty"`
	CachePoolTotalGB        float64 `json:"cache_pool_total_gb,omitempty"`
	CachePoolPct            float64 `json:"cache_pool_pct,omitempty"`
}

// ContainerState tracks scaler-managed state for a single container.
type ContainerState struct {
	Name       string
	LastActive time.Time
}

// LogEntry captures a structured daemon/reconciler log entry persisted for API access.
type LogEntry struct {
	Time       time.Time         `json:"time"`
	Level      string            `json:"level"`
	Message    string            `json:"message"`
	Component  string            `json:"component,omitempty"`
	EventType  string            `json:"event_type,omitempty"`
	Action     string            `json:"action,omitempty"`
	Repo       string            `json:"repo,omitempty"`
	Workflow   string            `json:"workflow,omitempty"`
	Job        string            `json:"job,omitempty"`
	JobID      int64             `json:"job_id,omitempty"`
	Runner     string            `json:"runner,omitempty"`
	Container  string            `json:"container,omitempty"`
	Commit     string            `json:"commit,omitempty"`
	Branch     string            `json:"branch,omitempty"`
	Status     string            `json:"status,omitempty"`
	Conclusion string            `json:"conclusion,omitempty"`
	Detail     string            `json:"detail,omitempty"`
	CachePath  string            `json:"cache_path,omitempty"`
	RunID      int64             `json:"run_id,omitempty"`
	RunAttempt int               `json:"run_attempt,omitempty"`
	Error      string            `json:"error,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

// TrailingIndex returns the numeric suffix of a runner container name
// (gh-runner-3 -> 3, true). Names without one (the management container
// gh-runner, the template) get (0, false).
func TrailingIndex(name string) (int, bool) {
	for i := len(name); i > 0; i-- {
		c := name[i-1]
		if c < '0' || c > '9' {
			if i == len(name) {
				return 0, false
			}
			digits := name[i:]
			if len(digits) > 1 && digits[0] == '0' {
				// Keep leading-zero forms unusable so gh-runner-02 and
				// gh-runner-2 cannot silently alias one address.
				return 0, false
			}
			n, err := strconv.Atoi(digits)
			if err != nil || n <= 0 {
				return 0, false
			}
			return n, true
		}
	}
	return 0, false
}

// StaticIPv4 derives the static address for a clone from the pool subnet
// and the number in the container's name: gh-runner-2 on 192.168.99.0/24
// becomes 192.168.99.2. Index 1 is never assigned: it is the bridge
// gateway on a standard LXD managed bridge, so the permanent baseline
// container keeps its dynamic lease. Index 0 (the network address) and
// the last address (broadcast) are likewise refused, as is any index
// outside the subnet.
func StaticIPv4(subnet string, index int) (string, error) {
	prefix, err := netip.ParsePrefix(strings.TrimSpace(subnet))
	if err != nil {
		return "", fmt.Errorf("parsing subnet %q: %w", subnet, err)
	}
	base := prefix.Masked().Addr()
	if !base.Is4() {
		return "", fmt.Errorf("subnet %q is not IPv4", subnet)
	}
	bits, _ := base.MarshalBinary()
	first := binary.BigEndian.Uint32(bits)
	hostMask := ^uint32(0) >> prefix.Bits()
	last := first | hostMask
	if index < 2 || index > int(last-first)-1 {
		return "", fmt.Errorf("index %d is outside the usable clone range of %s (2..%d)", index, subnet, last-first-1)
	}
	out := make([]byte, 4)
	addr := first + uint32(index)
	binary.BigEndian.PutUint32(out, addr)
	ip, ok := netip.AddrFromSlice(out)
	if !ok {
		return "", fmt.Errorf("index %d does not map into %s", index, subnet)
	}
	return ip.String(), nil
}
