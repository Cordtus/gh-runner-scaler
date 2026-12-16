package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cordtus/gh-runner-scaler/internal/domain"
)

// --- Mock providers ---

type mockRuntime struct {
	mu                      sync.Mutex
	containers              map[string]domain.ContainerStatus
	listed                  map[string]domain.ContainerStatus
	execCalls               [][]string
	listCalls               int
	statusCalls             int
	cloneCalls              int
	startCalls              int
	nicCalls                int
	nicErr                  error
	stopCalls               int
	requireServiceUninstall bool
	serviceInstalled        bool
	cloneHook               func(name string) error
	execHook                func(cmd []string) error
	statusErr               map[string]error
	cloneErr                error
	startErr                error
	execErr                 error
	stopErr                 error
	deleteErr               error
}

func newMockRuntime() *mockRuntime {
	return &mockRuntime{
		containers: make(map[string]domain.ContainerStatus),
		statusErr:  make(map[string]error),
	}
}

func (m *mockRuntime) CloneFromTemplate(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cloneCalls++
	if m.cloneErr != nil {
		return m.cloneErr
	}
	if m.cloneHook != nil {
		if err := m.cloneHook(name); err != nil {
			return err
		}
	}
	m.containers[name] = domain.StatusStopped
	return nil
}

func (m *mockRuntime) EnsureCloneNIC(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nicCalls++
	return m.nicErr
}

func (m *mockRuntime) StartContainer(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startCalls++
	if m.startErr != nil {
		return m.startErr
	}
	m.containers[name] = domain.StatusRunning
	return nil
}

func (m *mockRuntime) StopContainer(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopCalls++
	if m.stopErr != nil {
		return m.stopErr
	}
	m.containers[name] = domain.StatusStopped
	return nil
}

func (m *mockRuntime) DeleteContainer(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.containers, name)
	return nil
}

func (m *mockRuntime) ExecCommand(_ context.Context, _ string, cmd []string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.execCalls = append(m.execCalls, cmd)
	if m.requireServiceUninstall {
		if len(cmd) == 3 && cmd[0] == "bash" && cmd[1] == "-c" && cmd[2] == "cd "+runnerInstallDir+" && ./svc.sh uninstall" {
			m.serviceInstalled = false
		}
		if len(cmd) > 0 && cmd[0] == "su" && m.serviceInstalled {
			return "", errors.New("runner service must be uninstalled before deregistration")
		}
	}
	if m.execHook != nil {
		if err := m.execHook(cmd); err != nil {
			return "", err
		}
	}
	return "", m.execErr
}

func (m *mockRuntime) WaitForReady(_ context.Context, _ string, _ []string, _ time.Duration) error {
	return nil
}

func (m *mockRuntime) ListContainers(_ context.Context, prefix string) ([]domain.Container, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listCalls++
	var result []domain.Container
	source := m.containers
	if m.listed != nil {
		source = m.listed
	}
	for name, status := range source {
		if len(prefix) == 0 || len(name) >= len(prefix) && name[:len(prefix)] == prefix {
			result = append(result, domain.Container{Name: name, Status: status})
		}
	}
	return result, nil
}

func (m *mockRuntime) GetContainerStatus(_ context.Context, name string) (domain.ContainerStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.statusCalls++
	if err := m.statusErr[name]; err != nil {
		return domain.StatusUnknown, err
	}
	s, ok := m.containers[name]
	if !ok {
		return domain.StatusUnknown, fmt.Errorf("not found: %s", name)
	}
	return s, nil
}

type mockCI struct {
	runners     []domain.Runner
	regToken    string
	removeToken string
	deletedIDs  []int64
	prefix      string
	removeCalls int
}

func (m *mockCI) ListRunners(_ context.Context) ([]domain.Runner, error) {
	return m.runners, nil
}

func (m *mockCI) GetRegistrationToken(_ context.Context) (string, error) {
	return m.regToken, nil
}

func (m *mockCI) GetRemoveToken(_ context.Context) (string, error) {
	m.removeCalls++
	return m.removeToken, nil
}

func (m *mockCI) DeleteRunner(_ context.Context, id int64) error {
	m.deletedIDs = append(m.deletedIDs, id)
	return nil
}

func (m *mockCI) RegistrationURL() string { return "https://github.com/test-org" }

func (m *mockCI) ClassifyRunner(name string) bool {
	return len(name) >= len(m.prefix) && name[:len(m.prefix)] == m.prefix
}

func (m *mockCI) ValidateWebhookPayload(_ []byte, _ string) error { return nil }

func (m *mockCI) ParseWebhookEvent(_ string, _ []byte) (*domain.WebhookEvent, error) {
	return nil, nil
}

func (m *mockCI) ListRecentWorkflowRuns(_ context.Context, _ int) ([]domain.WorkflowMetrics, error) {
	return nil, nil
}

func (m *mockCI) EnrichWorkflowMetrics(_ context.Context, runs []domain.WorkflowMetrics) ([]domain.WorkflowMetrics, error) {
	return append([]domain.WorkflowMetrics(nil), runs...), nil
}

type mockCache struct {
	attached []string
	symlinks []string
	pruned   []domain.CachePrunePolicy
}

func (m *mockCache) AttachCache(_ context.Context, name string) error {
	m.attached = append(m.attached, name)
	return nil
}

func (m *mockCache) SetupCacheSymlinks(_ context.Context, name string) error {
	m.symlinks = append(m.symlinks, name)
	return nil
}

func (m *mockCache) PruneCache(_ context.Context, _ string, policy domain.CachePrunePolicy) error {
	m.pruned = append(m.pruned, policy)
	return nil
}

type mockState struct {
	mu        sync.Mutex
	states    map[string]time.Time
	marks     map[string]time.Time
	deleteErr error
}

func newMockState() *mockState {
	return &mockState{states: make(map[string]time.Time), marks: make(map[string]time.Time)}
}

func (m *mockState) GetLastActive(_ context.Context, name string) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.states[name]
	if !ok {
		return time.Time{}, fmt.Errorf("not found: %s", name)
	}
	return t, nil
}

func (m *mockState) SetLastActive(_ context.Context, name string, t time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.states[name] = t
	return nil
}

func (m *mockState) Create(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.states[name] = time.Now()
	return nil
}

func (m *mockState) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.states, name)
	delete(m.marks, name)
	return nil
}

func (m *mockState) MarkMaterializing(_ context.Context, name string, t time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.marks[name] = t
	return nil
}

func (m *mockState) GetMaterializing(_ context.Context, name string) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.marks[name]
	if !ok {
		return time.Time{}, fmt.Errorf("not found: %s", name)
	}
	return t, nil
}

func (m *mockState) ClearMaterializing(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.marks, name)
	return nil
}

func (m *mockState) ListAll(_ context.Context) (map[string]domain.ContainerState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make(map[string]domain.ContainerState)
	for k, v := range m.states {
		result[k] = domain.ContainerState{Name: k, LastActive: v}
	}
	return result, nil
}

// --- Tests ---

func newTestReconciler(runtime *mockRuntime, ci *mockCI, state *mockState, cache *mockCache) *Reconciler {
	return newTestReconcilerWithForeign(runtime, ci, state, cache, nil)
}

func newTestReconcilerWithForeign(runtime *mockRuntime, ci *mockCI, state *mockState, cache *mockCache, foreign func(context.Context) (map[string]bool, error)) *Reconciler {
	return newTestReconcilerFull(runtime, ci, state, cache, foreign, true)
}

func newTestReconcilerFull(runtime *mockRuntime, ci *mockCI, state *mockState, cache *mockCache, foreign func(context.Context) (map[string]bool, error), ephemeral bool) *Reconciler {
	return NewReconciler(
		ReconcilerConfig{
			Prefix:         "auto",
			MaxAutoRunners: 3,
			IdleTimeout:    5 * time.Minute,
			Labels:         "self-hosted",
			RunnerWorkDir:  "_work",
			CacheEnabled:   cache != nil,
			CachePrune: domain.CachePrunePolicy{
				Enabled:    cache != nil,
				Interval:   24 * time.Hour,
				MaxAge:     14 * 24 * time.Hour,
				TempMaxAge: 6 * time.Hour,
				Paths:      []string{"/cache/buildx"},
			},
			Ephemeral:      ephemeral,
			ForeignRunners: foreign,
		},
		runtime, cache, ci, state, nil,
	)
}

func newTestReconcilerWithPersistent(runtime *mockRuntime, ci *mockCI, state *mockState, cache *mockCache) *Reconciler {
	return newTestReconcilerFull(runtime, ci, state, cache, nil, false)
}

func TestReconcileDemand_DoesNotCreateOverflowWithoutQueuedWork(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{regToken: "test-token", prefix: "auto"}
	r := newTestReconciler(runtime, ci, newMockState(), nil)

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	if len(runtime.containers) != 0 {
		t.Fatalf("containers = %#v, want no overflow without queued work", runtime.containers)
	}
}

func TestReconcileDemand_CreatesOnlyRequiredOverflow(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{regToken: "test-token", prefix: "auto"}
	r := newTestReconciler(runtime, ci, newMockState(), nil)

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 2}); err != nil {
		t.Fatal(err)
	}
	if len(runtime.containers) != 2 {
		t.Fatalf("container count = %d, want two overflow runners", len(runtime.containers))
	}
}

func TestReconcileDemand_MaintainsBaselineWithoutCreatingOverflow(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{regToken: "test-token", prefix: "auto"}
	r := newTestReconciler(runtime, ci, newMockState(), nil)
	r.cfg.Baseline = true
	r.cfg.BaselineName = "primary"

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	if len(runtime.containers) != 1 || runtime.containers["primary"] != domain.StatusRunning {
		t.Fatalf("containers = %#v, want one running baseline", runtime.containers)
	}
}

func TestReconcileDemand_ReRegistersBaselineInPlace(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["primary"] = domain.StatusRunning
	ci := &mockCI{regToken: "test-token", removeToken: "remove-token", prefix: "auto"}
	state := newMockState()
	state.states["primary"] = time.Now().Add(-runnerAvailabilityGrace - time.Second)
	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.Baseline = true
	r.cfg.BaselineName = "primary"

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	// The baseline container is never deleted or re-cloned: the runner is
	// re-registered in place with a fresh token and a restarted service.
	if runtime.cloneCalls != 0 {
		t.Fatalf("baseline clone calls = %d, want 0 (in-place re-registration)", runtime.cloneCalls)
	}
	if runtime.containers["primary"] != domain.StatusRunning {
		t.Fatalf("baseline status = %v, want running (never deleted)", runtime.containers["primary"])
	}
	replaced := false
	for _, cmd := range runtime.execCalls {
		if len(cmd) == 3 && cmd[0] == "bash" && cmd[1] == "-c" &&
			cmd[2] == "cd "+runnerInstallDir+" && ./svc.sh install runner && ./svc.sh start" {
			replaced = true
		}
	}
	if !replaced {
		t.Fatalf("exec calls = %#v, want an in-place service reinstall", runtime.execCalls)
	}
}

func TestScaleUp_WhenAllBusy(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{
		runners:  []domain.Runner{{ID: 1, Name: "permanent", Busy: true, Status: "online"}},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	// Should have created a new container.
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Error("expected auto-1 container to be created")
	}
	if runtime.listCalls != 1 {
		t.Fatalf("expected one container listing, got %d", runtime.listCalls)
	}
}

func TestScaleUp_ReusesExistingContainerSnapshotForNextName(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	ci := &mockCI{
		runners: []domain.Runner{
			{ID: 1, Name: "permanent", Busy: true, Status: "online"},
			{ID: 2, Name: "auto-1", Busy: true, Status: "online"},
		},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-2"]; !ok {
		t.Fatal("expected auto-2 container to be created")
	}
	if runtime.listCalls != 1 {
		t.Fatalf("expected one container listing, got %d", runtime.listCalls)
	}
}

func TestNoScaleUp_WhenIdleRunnerExists(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{
		runners: []domain.Runner{
			{ID: 1, Name: "permanent", Busy: false, Status: "online", Labels: []string{"self-hosted"}},
		},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if len(runtime.containers) > 0 {
		t.Error("should not have created any containers when idle runner exists")
	}
}

func TestScaleUp_WhenOnlyOtherClassHasIdleRunner(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{
		runners: []domain.Runner{
			{
				ID:     1,
				Name:   "other-1",
				Busy:   false,
				Status: "online",
				Labels: []string{"self-hosted", "linux", "x64", "runner-class-other"},
			},
		},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.Labels = "self-hosted,linux,x64,runner-class-target"

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Fatal("expected scale-up when only a different runner class is idle")
	}
}

func TestScaleUp_WhenOnlyOfflineRunnerExists(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{
		runners: []domain.Runner{
			{ID: 1, Name: "permanent", Busy: false, Status: "offline"},
		},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Error("expected auto-1 container to be created when only offline runners exist")
	}
}

func TestNoScaleUp_WhenRecentAutoRunnerIsWaitingForGitHubAvailability(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	ci := &mockCI{
		runners: []domain.Runner{
			{
				ID:     1,
				Name:   "auto-1",
				Busy:   false,
				Status: "offline",
				Labels: []string{"self-hosted"},
			},
		},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now()
	r := newTestReconciler(runtime, ci, state, nil)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-2"]; ok {
		t.Fatal("should not scale up while a recent running auto runner is still becoming available")
	}
}

func TestScaleUp_WhenAutoRunnerStillUnavailableAfterGracePeriod(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	ci := &mockCI{
		runners: []domain.Runner{
			{
				ID:     1,
				Name:   "auto-1",
				Busy:   false,
				Status: "offline",
				Labels: []string{"self-hosted"},
			},
		},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now().Add(-(runnerAvailabilityGrace + time.Second))
	r := newTestReconciler(runtime, ci, state, nil)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-2"]; !ok {
		t.Fatal("expected scale-up after an auto runner stayed unavailable beyond the grace period")
	}
}

func TestNoScaleUp_WhenAtMax(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning
	runtime.containers["auto-2"] = domain.StatusRunning
	runtime.containers["auto-3"] = domain.StatusRunning

	ci := &mockCI{
		runners: []domain.Runner{
			{ID: 1, Name: "auto-1", Busy: true, Status: "online"},
			{ID: 2, Name: "auto-2", Busy: true, Status: "online"},
			{ID: 3, Name: "auto-3", Busy: true, Status: "online"},
		},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if len(runtime.containers) != 3 {
		t.Errorf("expected 3 containers, got %d", len(runtime.containers))
	}
}

func TestScaleDown_StoppedContainer(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusStopped

	ci := &mockCI{
		runners: []domain.Runner{
			{ID: 1, Name: "auto-1", Busy: false, Status: "offline"},
			{ID: 2, Name: "permanent", Busy: false, Status: "online", Labels: []string{"self-hosted"}},
		},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now()

	r := newTestReconciler(runtime, ci, state, nil)

	err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; ok {
		t.Error("stopped container should have been deleted")
	}

	state.mu.Lock()
	defer state.mu.Unlock()
	if _, ok := state.states["auto-1"]; ok {
		t.Error("state should have been cleaned up")
	}
	// Two lookups: the reconcile's status refresh plus the scale-down's own
	// re-check before skipping in-container cleanup.
	if runtime.statusCalls != 2 {
		t.Fatalf("expected listed stopped status to be refreshed before deletion, got %d lookups", runtime.statusCalls)
	}
}

func TestReconcile_RefreshesContainerStatusesBeforeScaleUpCapacityDecision(t *testing.T) {
	runtime := newMockRuntime()
	runtime.listed = map[string]domain.ContainerStatus{"auto-1": domain.StatusRunning}
	runtime.containers["auto-1"] = domain.StatusStopped

	ci := &mockCI{
		runners:     []domain.Runner{{ID: 1, Name: "auto-1", Busy: true, Status: "online"}},
		regToken:    "test-token",
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now()

	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.MaxAutoRunners = 1

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.statusCalls == 0 {
		t.Fatal("expected live status refresh when no idle runners are available")
	}
	if status := runtime.containers["auto-1"]; status != domain.StatusRunning {
		t.Fatalf("auto-1 status = %v, want running after replacement scale-up", status)
	}
	if len(ci.deletedIDs) != 0 {
		t.Fatalf("deleted runner IDs = %v, want none while runner is busy", ci.deletedIDs)
	}
}

func TestReconcile_ReplacesDeletedContainerDespiteBestEffortScaleDownErrors(t *testing.T) {
	runtime := newMockRuntime()
	// Best-effort exec errors only occur while the container is running (a
	// self-stopped container skips in-container cleanup entirely), so the
	// failure is simulated on a running, idle-past-timeout runner.
	runtime.containers["auto-1"] = domain.StatusRunning
	failedFirstCleanupCommand := false
	runtime.execHook = func(cmd []string) error {
		if !failedFirstCleanupCommand {
			failedFirstCleanupCommand = true
			return errors.New("svc stop failed")
		}
		return nil
	}

	ci := &mockCI{
		// The runner stays "offline" so AvailableRunnerCountForLabels keeps
		// reporting zero and the deleted container is replaced by demand.
		runners:     []domain.Runner{{ID: 1, Name: "auto-1", Busy: false, Status: "offline", Labels: []string{"self-hosted"}}},
		regToken:    "test-token",
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	// Idle far past the timeout so the reconcile scales the idle runner down.
	state.states["auto-1"] = time.Now().Add(-10 * time.Minute)

	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.MaxAutoRunners = 1

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if status := runtime.containers["auto-1"]; status != domain.StatusRunning {
		t.Fatalf("auto-1 status = %v, want running replacement after delete-with-warning", status)
	}
	if len(ci.deletedIDs) != 1 || ci.deletedIDs[0] != 1 {
		t.Fatalf("deleted runner IDs = %v, want [1]", ci.deletedIDs)
	}
}

func TestReconcile_DoesNotDeleteStoppedSnapshotWhenLiveRefreshFails(t *testing.T) {
	runtime := newMockRuntime()
	runtime.listed = map[string]domain.ContainerStatus{"auto-1": domain.StatusStopped}
	runtime.containers["auto-1"] = domain.StatusRunning
	runtime.statusErr["auto-1"] = errors.New("status lookup failed")

	ci := &mockCI{
		runners: []domain.Runner{
			{ID: 1, Name: "auto-1", Busy: true, Status: "online"},
		},
		regToken:    "test-token",
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now()

	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.MaxAutoRunners = 1

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Fatal("expected container to remain when live status refresh fails")
	}
	if len(ci.deletedIDs) != 0 {
		t.Fatalf("deleted runner IDs = %v, want none", ci.deletedIDs)
	}
}

func TestReconcile_RefreshesListedStoppedContainerBeforeDeletingIt(t *testing.T) {
	runtime := newMockRuntime()
	runtime.listed = map[string]domain.ContainerStatus{"auto-1": domain.StatusStopped}
	runtime.containers["auto-1"] = domain.StatusRunning

	ci := &mockCI{
		runners: []domain.Runner{
			{ID: 1, Name: "auto-1", Busy: false, Status: "online", Labels: []string{"self-hosted"}},
			{ID: 2, Name: "permanent", Busy: false, Status: "online", Labels: []string{"self-hosted"}},
		},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now()

	r := newTestReconciler(runtime, ci, state, nil)
	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Fatal("expected running container to survive stale listed stopped status")
	}
	if len(ci.deletedIDs) != 0 {
		t.Fatalf("deleted runner IDs = %v, want none", ci.deletedIDs)
	}
}

func TestScaleDown_IdleTimeout(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	ci := &mockCI{
		runners:     []domain.Runner{{ID: 1, Name: "auto-1", Busy: false, Status: "online", Labels: []string{"self-hosted"}}},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now().Add(-10 * time.Minute) // idle for 10 min

	r := newTestReconciler(runtime, ci, state, nil)

	err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; ok {
		t.Error("idle container should have been scaled down")
	}
}

func TestNoScaleDown_BusyRunner(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	ci := &mockCI{
		runners: []domain.Runner{{ID: 1, Name: "auto-1", Busy: true, Status: "online"}},
		prefix:  "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now().Add(-10 * time.Minute) // old timestamp

	r := newTestReconciler(runtime, ci, state, nil)

	err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Error("busy container should NOT have been scaled down")
	}

	// Last-active should have been updated.
	state.mu.Lock()
	defer state.mu.Unlock()
	if time.Since(state.states["auto-1"]) > 5*time.Second {
		t.Error("last-active should have been refreshed")
	}
}

func TestScaleDown_SkipsAPIDeleteWhenRunnerStillBusy(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusStopped

	ci := &mockCI{
		runners:     []domain.Runner{{ID: 1, Name: "auto-1", Busy: true, Status: "online"}},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now()

	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.MaxAutoRunners = 0

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; ok {
		t.Fatal("stopped busy runner container should still be deleted")
	}
	if len(ci.deletedIDs) != 0 {
		t.Fatalf("deleted runner IDs = %v, want none", ci.deletedIDs)
	}
}

func TestScaleDown_UninstallsServiceBeforeDeregisteringRunner(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning
	runtime.requireServiceUninstall = true
	runtime.serviceInstalled = true
	ci := &mockCI{
		runners:     []domain.Runner{{ID: 1, Name: "auto-1", Status: "offline"}},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now()
	r := newTestReconciler(runtime, ci, state, nil)

	result := r.scaleDown(context.Background(), "auto-1", ci.runners, &reconcilePass{})
	if result.err != nil {
		t.Fatalf("scaleDown returned error: %v", result.err)
	}
	if runtime.serviceInstalled {
		t.Fatal("runner service remained installed after scale-down")
	}
}

func TestScaleUp_WithCache(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{
		runners:  []domain.Runner{{ID: 1, Name: "permanent", Busy: true, Status: "online"}},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	cache := &mockCache{}
	r := newTestReconciler(runtime, ci, state, cache)

	err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	if len(cache.attached) != 1 || cache.attached[0] != "auto-1" {
		t.Errorf("expected cache attached to auto-1, got %v", cache.attached)
	}
	if len(cache.symlinks) != 1 || cache.symlinks[0] != "auto-1" {
		t.Errorf("expected symlinks set up for auto-1, got %v", cache.symlinks)
	}
	if len(cache.pruned) != 1 || !cache.pruned[0].Enabled {
		t.Errorf("expected cache prune policy to run once, got %v", cache.pruned)
	}
}

func TestScaleDown_OrphanedContainer(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	ci := &mockCI{
		// No runners match auto-1 -- it's orphaned.
		runners:     []domain.Runner{{ID: 1, Name: "permanent", Busy: false, Status: "online", Labels: []string{"self-hosted"}}},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	// Orphan has been inactive longer than the grace period, so it must be cleaned up.
	state.states["auto-1"] = time.Now().Add(-10 * time.Minute)

	r := newTestReconciler(runtime, ci, state, nil)

	err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; ok {
		t.Error("orphaned container should have been cleaned up")
	}
}

func TestScaleDown_OrphanedGracePeriod(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	ci := &mockCI{
		// No runners match auto-1, but it was recently active (just deregistered).
		runners:     []domain.Runner{{ID: 1, Name: "permanent", Busy: false, Status: "online", Labels: []string{"self-hosted"}}},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	// Recently active: within the grace period, so it must NOT be torn down yet
	// (gives GitHub time to record the completed job instead of cancelling it).
	state.states["auto-1"] = time.Now().Add(-30 * time.Second)

	r := newTestReconciler(runtime, ci, state, nil)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Error("recently-active orphaned container should be kept during the grace period")
	}
}

func TestScaleDown_ReturnsCleanupErrors(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning
	runtime.stopErr = errors.New("stop failed")
	runtime.deleteErr = errors.New("delete failed")

	ci := &mockCI{
		runners:     []domain.Runner{{ID: 1, Name: "auto-1", Busy: false, Status: "offline"}},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.deleteErr = errors.New("state delete failed")

	r := newTestReconciler(runtime, ci, state, nil)

	result := r.scaleDown(context.Background(), "auto-1", ci.runners, &reconcilePass{removeToken: ci.removeToken, removeTokenFetched: true})
	err := result.err
	if err == nil {
		t.Fatal("expected scaleDown to return cleanup errors")
	}
	if result.deleted {
		t.Fatal("delete-container failure should not mark the scale-down as deleted")
	}
}

func TestReconcile_CachesRemoveTokenAcrossScaleDownsInOnePass(t *testing.T) {
	runtime := newMockRuntime()
	// The remove token is only fetched on the in-container cleanup path, so
	// both containers must be running idle runners past the idle timeout.
	runtime.containers["auto-1"] = domain.StatusRunning
	runtime.containers["auto-2"] = domain.StatusRunning

	ci := &mockCI{
		runners: []domain.Runner{
			{ID: 1, Name: "auto-1", Busy: false, Status: "online", Labels: []string{"self-hosted"}},
			{ID: 2, Name: "auto-2", Busy: false, Status: "online", Labels: []string{"self-hosted"}},
		},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now().Add(-10 * time.Minute)
	state.states["auto-2"] = time.Now().Add(-10 * time.Minute)

	r := newTestReconciler(runtime, ci, state, nil)
	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if ci.removeCalls != 1 {
		t.Fatalf("GetRemoveToken calls = %d, want 1", ci.removeCalls)
	}
}

func TestReconcile_FallsBackToStatusLookupWhenListedStatusUnknown(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusUnknown

	ci := &mockCI{
		runners:     []domain.Runner{{ID: 1, Name: "auto-1", Busy: false, Status: "offline"}},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now()

	r := newTestReconciler(runtime, ci, state, nil)
	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if runtime.statusCalls == 0 {
		t.Fatal("expected unknown listed status to trigger a direct status lookup")
	}
}

func TestScaleUp_RetriesAfterContainerNameConflict(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning
	collided := false
	runtime.cloneHook = func(name string) error {
		if name == "auto-2" && !collided {
			collided = true
			runtime.containers["auto-2"] = domain.StatusRunning
			return errors.New("instance already exists")
		}
		return nil
	}

	ci := &mockCI{
		runners: []domain.Runner{
			{ID: 1, Name: "permanent", Busy: true, Status: "online"},
			{ID: 2, Name: "auto-1", Busy: true, Status: "online"},
		},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-3"]; !ok {
		t.Fatalf("expected retry to create auto-3 after conflict, containers = %#v", runtime.containers)
	}
	if runtime.listCalls != 2 {
		t.Fatalf("expected conflict retry to refresh container list, got %d list calls", runtime.listCalls)
	}
}

func TestReconcile_ScaleUpDoesNotReuseNameDeletedEarlierInSamePass(t *testing.T) {
	runtime := newMockRuntime()
	// A post-job stopped container is deleted in the scale-down half of the
	// pass; the freed name must not be re-picked by a later scale-up in the
	// same pass (it would collide with the just-cloned instance).
	runtime.containers["auto-1"] = domain.StatusStopped
	conflicts := 0
	runtime.cloneHook = func(name string) error {
		if _, exists := runtime.containers[name]; exists {
			conflicts++
			return errors.New("Failed creating instance record: Instance already exists")
		}
		return nil
	}

	ci := &mockCI{regToken: "test-token", removeToken: "remove-token", prefix: "auto"}
	state := newMockState()
	state.states["auto-1"] = time.Now()

	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.MaxAutoRunners = 2

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 2}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if conflicts != 0 {
		t.Fatalf("got %d clone name conflicts within one pass, want 0", conflicts)
	}
	if runtime.cloneCalls != 2 {
		t.Fatalf("clone calls = %d, want 2 (one per scaled-up runner)", runtime.cloneCalls)
	}
	if runtime.containers["auto-1"] != domain.StatusRunning || runtime.containers["auto-2"] != domain.StatusRunning {
		t.Fatalf("containers = %#v, want auto-1 and auto-2 running", runtime.containers)
	}
}

// A stopped container with no provisioning state was never provisioned by
// this pool: it is a template copy that is still running or expired past
// its bounded wait. A class that did not create it must not tear it down
// as "job complete" based on its own bookkeeping (issue #25): with overflow
// demand it is adopted -- started and registered -- instead.
func TestReconcileDemand_MaterializingCloneIsAdoptedWhenDemandPersists(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-2"] = domain.StatusStopped
	ci := &mockCI{regToken: "test-token", prefix: "auto"}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.cloneCalls != 0 {
		t.Errorf("clone calls = %d, want 0: adopt the finished copy instead of cloning on top of it", runtime.cloneCalls)
	}
	if runtime.containers["auto-2"] != domain.StatusRunning {
		t.Errorf("materializing clone status = %v, want running (adopted)", runtime.containers["auto-2"])
	}
	if runtime.startCalls < 1 {
		t.Error("materializing clone was never started")
	}
	// The adopt path must apply the clone NIC fixes before the start: an
	// adopted clone can carry the template's inherited volatile MAC (daemon
	// restart mid-scale-up), and LXD start validation rejects it.
	if runtime.nicCalls < 1 {
		t.Error("EnsureCloneNIC was never called before adopting the clone")
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if _, ok := state.states["auto-2"]; !ok {
		t.Error("adopted clone must be tracked in the (shared) state store")
	}
}

// Without overflow demand the materializing clone is deleted cleanly -- not
// re-cloned and not left behind as "job complete" churn.
func TestReconcileDemand_MaterializingCloneIsDeletedCleanlyWithoutDemand(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-2"] = domain.StatusStopped
	ci := &mockCI{regToken: "test-token", removeToken: "remove-token", prefix: "auto"}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, exists := runtime.containers["auto-2"]; exists {
		t.Error("materializing clone should be deleted when no overflow is needed")
	}
	if runtime.cloneCalls != 0 {
		t.Errorf("clone calls = %d, want 0: a clean delete must not be followed by a fresh clone", runtime.cloneCalls)
	}
}

// The bounded clone wait expires fail-closed (PR #18): the scale-up leaves
// the half-materialized clone behind. A later pass with persistent demand
// adopts that finished copy instead of stacking another slow template copy
// on top of it.
func TestReconcileDemand_ExpiredCloneWaitLeavesMaterializingCloneForAdoption(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{regToken: "test-token", prefix: "auto"}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	// Pass 1: the template copy outlives the 5-minute clone wait.
	runtime.cloneHook = func(name string) error {
		// Invoked with the mock's lock held: record the half-materialized
		// clone and fail closed like the bounded wait does.
		runtime.containers[name] = domain.StatusStopped
		return errors.New("waiting for copy of " + name + ": timed out after 5m")
	}
	_ = r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 1})

	runtime.mu.Lock()
	_, exists := runtime.containers["auto-1"]
	cloneCalls := runtime.cloneCalls
	runtime.mu.Unlock()
	if !exists {
		t.Fatal("expired clone wait must leave the clone behind for a later pass")
	}
	if cloneCalls != 1 {
		t.Fatalf("clone calls after pass 1 = %d, want 1", cloneCalls)
	}
	state.mu.Lock()
	_, tracked := state.states["auto-1"]
	state.mu.Unlock()
	if tracked {
		t.Fatal("an unprovisioned clone must not carry provisioned state")
	}

	// Pass 2: demand persists, so the finished copy is adopted.
	runtime.cloneHook = nil
	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 1}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.cloneCalls != 1 {
		t.Errorf("clone calls = %d, want 1: no fresh clone on top of a materializing one", runtime.cloneCalls)
	}
	if runtime.containers["auto-1"] != domain.StatusRunning {
		t.Errorf("materializing clone status = %v, want running (adopted)", runtime.containers["auto-1"])
	}
}

// Classes sharing one generic prefix share one state store: a sibling class
// must not tear down a container the pool provisioned for another target
// based on its own bookkeeping alone (issue #25: five classes each ran
// scale_down on the same stopped overflow clone within seconds).
func TestReconcileDemand_SiblingClassCannotScaleDownForeignClone(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["gh-runner-2"] = domain.StatusStopped
	sharedState := newMockState()
	ci := &mockCI{regToken: "test-token", prefix: "gh-runner"}

	owner := newTestReconciler(runtime, ci, sharedState, nil)
	owner.cfg.Prefix = "gh-runner"
	sibling := newTestReconciler(runtime, ci, sharedState, nil)
	sibling.cfg.Prefix = "gh-runner"
	sibling.cfg.Labels = "sibling"

	// The owner class has queued demand: it adopts the materializing clone.
	if err := owner.Reconcile(context.Background()); err != nil {
		t.Fatalf("owner reconcile failed: %v", err)
	}

	// The sibling class has no demand for its own target: it must leave the
	// pool-provisioned container alone.
	if err := sibling.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatalf("sibling reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	status, exists := runtime.containers["gh-runner-2"]
	if !exists {
		t.Fatal("sibling class deleted a container the owner class provisioned")
	}
	if status != domain.StatusRunning {
		t.Fatalf("gh-runner-2 status = %v, want running", status)
	}
}

// A provisioned container that deregistered and stopped (the normal
// ephemeral post-job window) is still deleted on the fast path: no
// materializing mark, provisioning state present.
func TestReconcileDemand_StoppedPostJobEphemeralIsDeletedFast(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-2"] = domain.StatusStopped
	ci := &mockCI{regToken: "test-token", removeToken: "remove-token", prefix: "auto"}
	state := newMockState()
	state.states["auto-2"] = time.Now().Add(-time.Minute)
	r := newTestReconciler(runtime, ci, state, nil)

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, exists := runtime.containers["auto-2"]; exists {
		t.Fatal("post-job ephemeral container should be deleted immediately")
	}
}

// The materializing mark (in the shared per-prefix store) is what stands
// between a finished copy and a demand-less sibling's cleanup: while the
// mark is fresh -- re-stamped by a class whose demand persists -- the
// sibling defers; once nobody re-stamps it, the mark ages out and any
// class deletes the clone cleanly.
func TestReconcileDemand_MaterializingCloneSurvivesFreshMarkAgesOutStaleMark(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["gh-runner-2"] = domain.StatusStopped
	ci := &mockCI{regToken: "test-token", removeToken: "remove-token", prefix: "gh-runner"}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.Prefix = "gh-runner"

	// Fresh mark: a demanding sibling is interested; no demand here, so
	// the clone must be left alone.
	if err := state.MarkMaterializing(context.Background(), "gh-runner-2", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if _, exists := runtime.containers["gh-runner-2"]; !exists {
		t.Fatal("a freshly marked materializing clone was deleted despite recent demand interest")
	}
	if runtime.cloneCalls != 0 {
		t.Errorf("clone calls = %d, want 0", runtime.cloneCalls)
	}

	// Stale mark: nobody needs the clone anymore; delete it cleanly.
	if err := state.MarkMaterializing(context.Background(), "gh-runner-2", time.Now().Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if _, exists := runtime.containers["gh-runner-2"]; exists {
		t.Fatal("a stale materializing clone should be deleted when no overflow is needed")
	}
}

func TestBuildSnapshot(t *testing.T) {
	runners := []domain.Runner{
		{ID: 1, Name: "permanent", Busy: true, Status: "online"},
		{ID: 2, Name: "auto-1", Busy: false, Status: "online"},
		{ID: 3, Name: "auto-2", Busy: true, Status: "offline"},
	}

	snap := buildSnapshot(runners, "auto")

	if snap.Total != 3 {
		t.Errorf("total: got %d, want 3", snap.Total)
	}
	if snap.Busy != 2 {
		t.Errorf("busy: got %d, want 2", snap.Busy)
	}
	if snap.Idle != 1 {
		t.Errorf("idle: got %d, want 1", snap.Idle)
	}
	if snap.Online != 2 {
		t.Errorf("online: got %d, want 2", snap.Online)
	}
	if snap.Auto != 2 {
		t.Errorf("auto: got %d, want 2", snap.Auto)
	}
	if snap.Permanent != 1 {
		t.Errorf("permanent: got %d, want 1", snap.Permanent)
	}
}

func TestAvailableRunnerCountForLabels(t *testing.T) {
	runners := []domain.Runner{
		{Name: "target", Status: "online", Busy: false, Labels: []string{"self-hosted", "linux", "runner-class-target"}},
		{Name: "other", Status: "online", Busy: false, Labels: []string{"self-hosted", "linux", "runner-class-other"}},
		{Name: "unlabeled", Status: "online", Busy: false},
		{Name: "busy-target", Status: "online", Busy: true, Labels: []string{"self-hosted", "linux", "runner-class-target"}},
		{Name: "offline-target", Status: "offline", Busy: false, Labels: []string{"self-hosted", "linux", "runner-class-target"}},
	}

	got := AvailableRunnerCountForLabels(runners, "self-hosted,linux,runner-class-target")
	if got != 1 {
		t.Fatalf("AvailableRunnerCountForLabels = %d, want 1", got)
	}
}

// A generic pool names every overflow runner from one sequence
// (gh-runner-2, gh-runner-3, ...). Protected names that share the prefix
// (the management container gh-runner, the template, the baseline) must
// never be counted as overflow or torn down.
func TestReconcileDemand_GenericPoolProtectsBaselineTemplateAndManagement(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["gh-runner"] = domain.StatusRunning
	runtime.containers["gh-runner-template"] = domain.StatusStopped
	runtime.containers["gh-runner-1"] = domain.StatusRunning
	ci := &mockCI{regToken: "test-token", removeToken: "remove-token", prefix: "gh-runner"}
	state := newMockState()
	state.states["gh-runner"] = time.Now().Add(-24 * time.Hour)
	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.Prefix = "gh-runner"
	r.cfg.Template = "gh-runner-template"
	r.cfg.ProtectedContainers = []string{"gh-runner"}
	r.cfg.Baseline = true
	r.cfg.BaselineName = "gh-runner-1"
	r.cfg.MaxAutoRunners = 3

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	if _, exists := runtime.containers["gh-runner"]; !exists {
		t.Fatal("the management container gh-runner was deleted by scale-down")
	}
	if _, exists := runtime.containers["gh-runner-template"]; !exists {
		t.Fatal("the template container was deleted by scale-down")
	}
	if _, exists := runtime.containers["gh-runner-1"]; !exists {
		t.Fatal("the baseline container was deleted by scale-down")
	}

	// Two queued jobs spawn overflow from the next free name, counting
	// neither the protected containers nor the baseline toward the cap.
	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 2}); err != nil {
		t.Fatal(err)
	}
	if _, exists := runtime.containers["gh-runner-2"]; !exists {
		t.Fatalf("containers = %#v, want overflow starting at gh-runner-2", runtime.containers)
	}
}

// The baseline runner going offline re-registers it in place, never via a
// delete + re-clone, even when it lives inside the shared prefix.
func TestReconcileDemand_NeverDeletesBaselineContainer(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["gh-runner-1"] = domain.StatusStopped
	ci := &mockCI{regToken: "test-token", prefix: "gh-runner"}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.Baseline = true
	r.cfg.BaselineName = "gh-runner-1"

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	if runtime.cloneCalls != 0 {
		t.Fatalf("clone calls = %d, want 0 (baseline started, not re-cloned)", runtime.cloneCalls)
	}
	if runtime.containers["gh-runner-1"] != domain.StatusRunning {
		t.Fatalf("baseline status = %v, want running", runtime.containers["gh-runner-1"])
	}
}

// Overflow names pick the first free slot after the baseline: with
// gh-runner-1 present the first overflow clone is gh-runner-2.
func TestNextName_SkipsBaselineNumbering(t *testing.T) {
	r := newTestReconciler(newMockRuntime(), &mockCI{prefix: "gh-runner"}, newMockState(), nil)
	r.cfg.Prefix = "gh-runner"
	existing := []domain.Container{
		{Name: "gh-runner"},
		{Name: "gh-runner-template"},
		{Name: "gh-runner-1"},
	}
	if got := r.nextName(existing); got != "gh-runner-2" {
		t.Fatalf("nextName = %q, want gh-runner-2", got)
	}
	existing = append(existing, domain.Container{Name: "gh-runner-2"})
	if got := r.nextName(existing); got != "gh-runner-3" {
		t.Fatalf("nextName = %q, want gh-runner-3", got)
	}
}

// A shared-prefix pool: two classes, separate GitHub targets, one state
// store (as wireRunnerGroups builds it). The sibling never sees the
// runner in its own target's inventory, so the ONLY thing standing
// between the container and the orphan fallback is the last-active stamp
// the owner class refreshes while the runner is busy. With the shared
// store the sibling reads that fresh stamp and skips; with per-class
// stores (the old wiring) the sibling writes its own stamp once, nobody
// refreshes it, and every overflow runner dies at idle_timeout.
//
// The test asserts the observable contract: a stamp the owner refreshed
// inside the idle window survives the sibling's pass.
func TestReconcileDemand_SharedPrefixBusyRunnerSurvivesSiblingPass(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["gh-runner-2"] = domain.StatusRunning
	classA := &mockCI{
		runners:  []domain.Runner{{ID: 1, Name: "gh-runner-2", Busy: true, Status: "online", Labels: []string{"self-hosted"}}},
		regToken: "test-token",
		prefix:   "gh-runner",
	}
	classB := &mockCI{
		runners:     []domain.Runner{{ID: 2, Name: "other-target-runner", Busy: false, Status: "online", Labels: []string{"self-hosted"}}},
		regToken:    "test-token",
		removeToken: "remove-token",
		prefix:      "gh-runner",
	}
	// One shared state store for both classes (same prefix), the shape
	// wireRunnerGroups builds for shared prefixes.
	state := newMockState()
	rA := newTestReconciler(runtime, classA, state, nil)
	rA.cfg.Prefix = "gh-runner"
	rB := newTestReconciler(runtime, classB, state, nil)
	rB.cfg.Prefix = "gh-runner"

	// The owner's pass refreshes the stamp while the runner is busy.
	if err := rA.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	// The sibling's pass runs right after (30 s poll cadence): the stamp
	// the owner just refreshed is well inside the idle window.
	if err := rB.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	if _, exists := runtime.containers["gh-runner-2"]; !exists {
		t.Fatal("class B deleted class A's busy runner: the owner's stamp did not survive the sibling pass")
	}

	// Negative control: the SAME sibling deletes the container when the
	// shared stamp is stale (nothing refreshed it inside the idle window)
	// — proving the survival above comes from the owner's refreshed stamp,
	// not from the sibling being unable to delete.
	state.states["gh-runner-2"] = time.Now().Add(-10 * time.Minute)
	if err := rB.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	if _, exists := runtime.containers["gh-runner-2"]; exists {
		t.Fatal("the sibling did not tear down a container with a stale shared stamp")
	}

	// The owner refreshes the stale stamp again; the sibling then keeps
	// the runner — the owner's stamp is what stands between a busy runner
	// and the sibling's orphan fallback.
	runtime.containers["gh-runner-2"] = domain.StatusRunning
	state.states["gh-runner-2"] = time.Now().Add(-10 * time.Minute)
	if err := rA.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	if err := rB.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	if _, exists := runtime.containers["gh-runner-2"]; !exists {
		t.Fatal("the owner's refreshed stamp did not survive the sibling pass")
	}
}

// The baseline repair path must tolerate an already-running container and
// must keep the baseline alive when any provisioning step fails.
func TestReconcileDemand_BaselineRepairKeepsRunningContainer(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["primary"] = domain.StatusRunning
	runtime.startErr = errors.New("The instance is already running")
	ci := &mockCI{regToken: "test-token", prefix: "auto"}
	state := newMockState()
	state.states["primary"] = time.Now().Add(-time.Hour)
	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.Baseline = true
	r.cfg.BaselineName = "primary"

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatalf("repair failed on a running baseline: %v", err)
	}
	if _, exists := runtime.containers["primary"]; !exists {
		t.Fatal("baseline deleted during repair")
	}
	// The repair must not attempt the (refused) start on a running
	// container, and must reinstall the service.
	if runtime.startCalls != 0 {
		t.Fatalf("start calls during repair = %d, want 0 (container already running)", runtime.startCalls)
	}
	reinstalled := false
	for _, cmd := range runtime.execCalls {
		if len(cmd) == 3 && cmd[0] == "bash" && cmd[1] == "-c" &&
			cmd[2] == "cd "+runnerInstallDir+" && ./svc.sh install runner && ./svc.sh start" {
			reinstalled = true
		}
	}
	if !reinstalled {
		t.Fatalf("exec calls = %#v, want an in-place service reinstall", runtime.execCalls)
	}
}

// A failed provisioning step on a FRESH overflow clone must clean it up:
// the failed clone is deleted (unlike the baseline, which survives).
func TestScaleUp_FailedFreshCloneIsDeleted(t *testing.T) {
	runtime := newMockRuntime()
	runtime.execErr = errors.New("config.sh failed")
	ci := &mockCI{regToken: "test-token", prefix: "auto"}
	r := newTestReconciler(runtime, ci, newMockState(), nil)

	// ReconcileDemand logs and swallows scale-up failures (the demand is
	// retried on the next pass); the clone must still be gone.
	_ = r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 1})
	if _, exists := runtime.containers["auto-1"]; exists {
		t.Fatal("the failed fresh clone was not cleaned up")
	}
}

// A failed config step during the in-place baseline repair must never
// delete or stop the baseline container.
func TestReconcileDemand_BaselineRepairFailureKeepsBaseline(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["primary"] = domain.StatusRunning
	runtime.execErr = errors.New("config.sh failed")
	ci := &mockCI{regToken: "test-token", prefix: "auto"}
	state := newMockState()
	state.states["primary"] = time.Now().Add(-time.Hour)
	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.Baseline = true
	r.cfg.BaselineName = "primary"

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatalf("repair error must surface, got: %v", err)
	}
	if _, exists := runtime.containers["primary"]; !exists {
		t.Fatal("baseline deleted after a failed repair step")
	}
	if runtime.stopCalls > 0 {
		t.Fatalf("baseline was stopped %d times during repair", runtime.stopCalls)
	}
}

// Unnumbered containers inside the shared prefix namespace are
// operator-built; the scaler never manages them even without an explicit
// protected_containers entry.
func TestReconcileDemand_UnnumberedContainersAreNeverManaged(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["gh-runner"] = domain.StatusRunning
	ci := &mockCI{regToken: "test-token", removeToken: "remove-token", prefix: "gh-runner"}
	state := newMockState()
	state.states["gh-runner"] = time.Now().Add(-24 * time.Hour)
	r := newTestReconciler(runtime, ci, state, nil)
	r.cfg.Prefix = "gh-runner"

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{}); err != nil {
		t.Fatal(err)
	}
	if _, exists := runtime.containers["gh-runner"]; !exists {
		t.Fatal("unnumbered container was managed by the scaler")
	}
}

func TestIsCreateOpBusy(t *testing.T) {
	// Oracle: the LXD error observed 2026-12-16 when an adopt raced a still-running
	// template copy — the scaler must defer instead of error-cleaning the clone.
	lxd := errors.New(`starting container: preparing NICs on gh-runner-1 before start: clearing inherited volatile MAC on gh-runner-1: Failed to create instance update operation: Instance is busy running a "create" operation`)
	if !isCreateOpBusy(lxd) {
		t.Fatal("expected the live busy-create LXD error to be recognized")
	}
	if !isCreateOpBusy(fmt.Errorf("wrapped: %w", lxd)) {
		t.Fatal("expected wrapped busy-create errors to be recognized")
	}
	for _, other := range []error{nil, errors.New("Instance is not running"), errors.New("Failed creating instance delete operation")} {
		if isCreateOpBusy(other) {
			t.Fatalf("expected %v to not be a busy-create error", other)
		}
	}
}

func TestOrphan_KeptWhenDemandExceedsCapacity(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	// One idle registered runner; the orphan (auto-1) is unregistered.
	ci := &mockCI{
		runners:     []domain.Runner{{ID: 1, Name: "permanent", Busy: false, Status: "online", Labels: []string{"self-hosted"}}},
		removeToken: "remove-token",
		regToken:    "test-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now().Add(-10 * time.Minute)

	r := newTestReconciler(runtime, ci, state, nil)
	// Two queued jobs against one available runner: the orphan is the
	// cheapest capacity — adopt it in place, never tear it down.
	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 2}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Fatal("orphan must be adopted, not torn down, while demand exceeds capacity")
	}
	// The adopt path re-registered the runner inside the container
	// (config.sh --ephemeral, then svc.sh install+start) instead of
	// deleting it.
	hasConfig, hasService := false, false
	for _, cmd := range runtime.execCalls {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "config.sh") {
			hasConfig = true
		}
		if strings.Contains(joined, "svc.sh install") {
			hasService = true
		}
	}
	if !hasConfig || !hasService {
		t.Fatalf("expected the orphan to be re-registered in place; exec calls = %v", runtime.execCalls)
	}
	// An adopted container still carries its previous service unit; the
	// uninstall must precede the install or svc.sh install fails "exists".
	uninstalled := false
	for _, cmd := range runtime.execCalls {
		if strings.Contains(strings.Join(cmd, " "), "svc.sh uninstall") {
			uninstalled = true
			break
		}
	}
	if !uninstalled {
		t.Fatalf("expected a service uninstall before the install; exec calls = %v", runtime.execCalls)
	}
}

func TestOrphan_ForeignOwnedIsNeverTornDown(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	// No queued demand and no local runner for the name: the orphan
	// fallback WOULD fire — except a sibling class owns the container.
	ci := &mockCI{
		runners:     []domain.Runner{{ID: 1, Name: "permanent", Busy: false, Status: "online", Labels: []string{"self-hosted"}}},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now().Add(-30 * time.Minute)

	foreign := func(context.Context) (map[string]bool, error) {
		return map[string]bool{"auto-1": true}, nil
	}
	r := newTestReconcilerWithForeign(runtime, ci, state, nil, foreign)

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 1}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Fatal("a sibling class's container must never be orphan-torn down")
	}
}

func TestOrphan_TeardownStillFiresWithoutDemandOrOwnership(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	ci := &mockCI{
		runners:     []domain.Runner{{ID: 1, Name: "permanent", Busy: false, Status: "online", Labels: []string{"self-hosted"}}},
		removeToken: "remove-token",
		prefix:      "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now().Add(-30 * time.Minute)

	// The foreign hook knows nothing about the name, and no demand exists:
	// the plain orphan teardown must still work (no behavior regression).
	foreign := func(context.Context) (map[string]bool, error) {
		return map[string]bool{}, nil
	}
	r := newTestReconcilerWithForeign(runtime, ci, state, nil, foreign)

	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; ok {
		t.Error("a true orphan with no demand and no foreign owner must be cleaned up")
	}
}

func TestScaleUp_PersistentModeOmitsEphemeralFlag(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{
		runners:  []domain.Runner{{ID: 1, Name: "permanent", Busy: true, Status: "online"}},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	r := newTestReconcilerWithPersistent(runtime, ci, state, nil)

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 1}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	var configCmd string
	for _, cmd := range runtime.execCalls {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "config.sh --url") {
			configCmd = joined
		}
	}
	if configCmd == "" {
		t.Fatalf("expected a registration command; exec calls = %v", runtime.execCalls)
	}
	if strings.Contains(configCmd, "--ephemeral") {
		t.Errorf("persistent runner must not register with --ephemeral: %s", configCmd)
	}
}

func TestScaleUp_EphemeralModeKeepsFlag(t *testing.T) {
	runtime := newMockRuntime()
	ci := &mockCI{
		runners:  []domain.Runner{{ID: 1, Name: "permanent", Busy: true, Status: "online"}},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	r := newTestReconciler(runtime, ci, state, nil)

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 1}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	found := false
	for _, cmd := range runtime.execCalls {
		if strings.Contains(strings.Join(cmd, " "), "config.sh --url") && strings.Contains(strings.Join(cmd, " "), "--ephemeral") {
			found = true
		}
	}
	if !found {
		t.Errorf("ephemeral runner must register with --ephemeral; exec calls = %v", runtime.execCalls)
	}
}

func TestOrphan_BaselineNeverAdoptedOrTornDown(t *testing.T) {
	runtime := newMockRuntime()
	runtime.containers["auto-1"] = domain.StatusRunning

	// The baseline container has no registered runner and the class has
	// queued demand: the orphan branch must skip it entirely — the
	// baseline-repair path owns its registration.
	ci := &mockCI{
		runners:  []domain.Runner{{ID: 1, Name: "other", Busy: true, Status: "online", Labels: []string{"self-hosted"}}},
		regToken: "test-token",
		prefix:   "auto",
	}
	state := newMockState()
	state.states["auto-1"] = time.Now().Add(-30 * time.Minute)

	r := newTestReconcilerFull(runtime, ci, state, nil, nil, false)
	r.cfg.Baseline = true
	r.cfg.BaselineName = "auto-1"

	if err := r.ReconcileDemand(context.Background(), domain.CapacityDemand{QueuedJobs: 2}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, ok := runtime.containers["auto-1"]; !ok {
		t.Fatal("the baseline container must never be deleted by the orphan branch")
	}
	// The baseline-repair path (not the orphan branch) may service the
	// baseline — its registration must be NON-ephemeral even when the
	// class runs persistent, and it must register exactly once.
	repairs := 0
	for _, cmd := range runtime.execCalls {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "config.sh --url") && strings.Contains(joined, "name 'auto-1'") {
			repairs++
			if strings.Contains(joined, "--ephemeral") {
				t.Fatalf("the baseline must never register ephemeral: %s", joined)
			}
		}
	}
	if repairs != 1 {
		t.Fatalf("expected exactly one baseline repair registration, got %d; exec calls = %v", repairs, runtime.execCalls)
	}
}
