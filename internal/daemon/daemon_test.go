package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cordtus/gh-runner-scaler/internal/demand"
	"github.com/Cordtus/gh-runner-scaler/internal/domain"
	"github.com/Cordtus/gh-runner-scaler/internal/engine"
	"github.com/Cordtus/gh-runner-scaler/internal/iface"
)

type daemonTestRuntime struct{}

func (daemonTestRuntime) CloneFromTemplate(context.Context, string) error { return nil }
func (daemonTestRuntime) StartContainer(context.Context, string) error    { return nil }
func (daemonTestRuntime) StopContainer(context.Context, string) error     { return nil }
func (daemonTestRuntime) DeleteContainer(context.Context, string) error   { return nil }
func (daemonTestRuntime) ExecCommand(context.Context, string, []string) (string, error) {
	return "", nil
}
func (daemonTestRuntime) WaitForReady(context.Context, string, []string, time.Duration) error {
	return nil
}
func (daemonTestRuntime) ListContainers(context.Context, string) ([]domain.Container, error) {
	return nil, nil
}
func (daemonTestRuntime) EnsureCloneNIC(context.Context, string) error { return nil }
func (daemonTestRuntime) GetContainerStatus(context.Context, string) (domain.ContainerStatus, error) {
	return domain.StatusUnknown, nil
}

type syncCountingRuntime struct {
	execCalls  atomic.Int32
	containers []domain.Container
}

func (r *syncCountingRuntime) CloneFromTemplate(context.Context, string) error { return nil }
func (r *syncCountingRuntime) StartContainer(context.Context, string) error    { return nil }
func (r *syncCountingRuntime) StopContainer(context.Context, string) error     { return nil }
func (r *syncCountingRuntime) DeleteContainer(context.Context, string) error   { return nil }
func (r *syncCountingRuntime) ExecCommand(context.Context, string, []string) (string, error) {
	r.execCalls.Add(1)
	return "", nil
}
func (r *syncCountingRuntime) WaitForReady(context.Context, string, []string, time.Duration) error {
	return nil
}
func (r *syncCountingRuntime) ListContainers(context.Context, string) ([]domain.Container, error) {
	return r.containers, nil
}
func (r *syncCountingRuntime) EnsureCloneNIC(context.Context, string) error { return nil }
func (r *syncCountingRuntime) GetContainerStatus(context.Context, string) (domain.ContainerStatus, error) {
	return domain.StatusUnknown, nil
}

type daemonTestState struct{}

func (daemonTestState) GetLastActive(context.Context, string) (time.Time, error) {
	return time.Time{}, nil
}
func (daemonTestState) SetLastActive(context.Context, string, time.Time) error { return nil }
func (daemonTestState) Create(context.Context, string) error                   { return nil }
func (daemonTestState) Delete(context.Context, string) error                   { return nil }
func (daemonTestState) ListAll(context.Context) (map[string]domain.ContainerState, error) {
	return nil, nil
}
func (daemonTestState) MarkMaterializing(context.Context, string, time.Time) error { return nil }
func (daemonTestState) GetMaterializing(context.Context, string) (time.Time, error) {
	return time.Time{}, errors.New("no mark")
}
func (daemonTestState) ClearMaterializing(context.Context, string) error { return nil }

type daemonTestCI struct {
	event *domain.WebhookEvent
}

type queuedJobAuditCI struct {
	daemonTestCI
	jobs []domain.QueuedJob
}

func (c *queuedJobAuditCI) ListQueuedJobs(context.Context) ([]domain.QueuedJob, error) {
	return append([]domain.QueuedJob(nil), c.jobs...), nil
}

type blockingQueuedJobAuditCI struct {
	daemonTestCI
	jobs        []domain.QueuedJob
	listStarted chan struct{}
	releaseList chan struct{}
}

func (c *blockingQueuedJobAuditCI) ListQueuedJobs(context.Context) ([]domain.QueuedJob, error) {
	close(c.listStarted)
	<-c.releaseList
	return append([]domain.QueuedJob(nil), c.jobs...), nil
}

func (d daemonTestCI) ListRunners(context.Context) ([]domain.Runner, error) { return nil, nil }
func (d daemonTestCI) GetRegistrationToken(context.Context) (string, error) { return "", nil }
func (d daemonTestCI) GetRemoveToken(context.Context) (string, error)       { return "", nil }
func (d daemonTestCI) DeleteRunner(context.Context, int64) error            { return nil }
func (d daemonTestCI) RegistrationURL() string                              { return "https://github.com/test-org" }
func (d daemonTestCI) ClassifyRunner(string) bool                           { return false }
func (d daemonTestCI) ValidateWebhookPayload([]byte, string) error          { return nil }
func (d daemonTestCI) ParseWebhookEvent(string, []byte) (*domain.WebhookEvent, error) {
	return d.event, nil
}
func (d daemonTestCI) ListRecentWorkflowRuns(context.Context, int) ([]domain.WorkflowMetrics, error) {
	return nil, nil
}
func (d daemonTestCI) EnrichWorkflowMetrics(_ context.Context, runs []domain.WorkflowMetrics) ([]domain.WorkflowMetrics, error) {
	return append([]domain.WorkflowMetrics(nil), runs...), nil
}

type blockingCI struct {
	calls        atomic.Int32
	firstStarted chan struct{}
	releaseFirst chan struct{}
}

func newBlockingCI() *blockingCI {
	return &blockingCI{
		firstStarted: make(chan struct{}),
		releaseFirst: make(chan struct{}),
	}
}

func (b *blockingCI) ListRunners(context.Context) ([]domain.Runner, error) {
	call := b.calls.Add(1)
	if call == 1 {
		close(b.firstStarted)
		<-b.releaseFirst
	}
	return []domain.Runner{{Name: "permanent", Status: "online"}}, nil
}

func (b *blockingCI) GetRegistrationToken(context.Context) (string, error) { return "", nil }
func (b *blockingCI) GetRemoveToken(context.Context) (string, error)       { return "", nil }
func (b *blockingCI) DeleteRunner(context.Context, int64) error            { return nil }
func (b *blockingCI) RegistrationURL() string                              { return "https://github.com/test-org" }
func (b *blockingCI) ClassifyRunner(string) bool                           { return false }
func (b *blockingCI) ValidateWebhookPayload([]byte, string) error          { return nil }
func (b *blockingCI) ParseWebhookEvent(string, []byte) (*domain.WebhookEvent, error) {
	return nil, nil
}
func (b *blockingCI) ListRecentWorkflowRuns(context.Context, int) ([]domain.WorkflowMetrics, error) {
	return nil, nil
}
func (b *blockingCI) EnrichWorkflowMetrics(_ context.Context, runs []domain.WorkflowMetrics) ([]domain.WorkflowMetrics, error) {
	return append([]domain.WorkflowMetrics(nil), runs...), nil
}

type countingCI struct {
	calls atomic.Int32
}

func (c *countingCI) ListRunners(context.Context) ([]domain.Runner, error) {
	c.calls.Add(1)
	return []domain.Runner{{Name: "permanent", Status: "online"}}, nil
}
func (c *countingCI) GetRegistrationToken(context.Context) (string, error) { return "", nil }
func (c *countingCI) GetRemoveToken(context.Context) (string, error)       { return "", nil }
func (c *countingCI) DeleteRunner(context.Context, int64) error            { return nil }
func (c *countingCI) RegistrationURL() string                              { return "https://github.com/test-org" }
func (c *countingCI) ClassifyRunner(string) bool                           { return false }
func (c *countingCI) ValidateWebhookPayload([]byte, string) error          { return nil }
func (c *countingCI) ParseWebhookEvent(string, []byte) (*domain.WebhookEvent, error) {
	return nil, nil
}
func (c *countingCI) ListRecentWorkflowRuns(context.Context, int) ([]domain.WorkflowMetrics, error) {
	return nil, nil
}
func (c *countingCI) EnrichWorkflowMetrics(_ context.Context, runs []domain.WorkflowMetrics) ([]domain.WorkflowMetrics, error) {
	return append([]domain.WorkflowMetrics(nil), runs...), nil
}

type failingCI struct{}

func (failingCI) ListRunners(context.Context) ([]domain.Runner, error) {
	return nil, context.DeadlineExceeded
}
func (failingCI) GetRegistrationToken(context.Context) (string, error) { return "", nil }
func (failingCI) GetRemoveToken(context.Context) (string, error)       { return "", nil }
func (failingCI) DeleteRunner(context.Context, int64) error            { return nil }
func (failingCI) RegistrationURL() string                              { return "https://github.com/test-org" }
func (failingCI) ClassifyRunner(string) bool                           { return false }
func (failingCI) ValidateWebhookPayload([]byte, string) error          { return nil }
func (failingCI) ParseWebhookEvent(string, []byte) (*domain.WebhookEvent, error) {
	return nil, nil
}
func (failingCI) ListRecentWorkflowRuns(context.Context, int) ([]domain.WorkflowMetrics, error) {
	return nil, nil
}
func (failingCI) EnrichWorkflowMetrics(_ context.Context, runs []domain.WorkflowMetrics) ([]domain.WorkflowMetrics, error) {
	return append([]domain.WorkflowMetrics(nil), runs...), nil
}

func newTestDaemon(t *testing.T, ci any) *Daemon {
	t.Helper()
	return newTestDaemonWithRuntime(t, ci, daemonTestRuntime{})
}

func newTestDaemonWithRuntime(t *testing.T, ci any, runtime iface.ContainerRuntime) *Daemon {
	t.Helper()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	var provider interface {
		ListRunners(context.Context) ([]domain.Runner, error)
		GetRegistrationToken(context.Context) (string, error)
		GetRemoveToken(context.Context) (string, error)
		DeleteRunner(context.Context, int64) error
		RegistrationURL() string
		ClassifyRunner(string) bool
		ValidateWebhookPayload([]byte, string) error
		ParseWebhookEvent(string, []byte) (*domain.WebhookEvent, error)
		ListRecentWorkflowRuns(context.Context, int) ([]domain.WorkflowMetrics, error)
		EnrichWorkflowMetrics(context.Context, []domain.WorkflowMetrics) ([]domain.WorkflowMetrics, error)
	}

	switch v := ci.(type) {
	case daemonTestCI:
		provider = v
	case *blockingCI:
		provider = v
	case failingCI:
		provider = v
	default:
		t.Fatalf("unsupported test CI type %T", ci)
	}

	reconciler := engine.NewReconciler(
		engine.ReconcilerConfig{
			Prefix:         "auto",
			MaxAutoRunners: 0,
			IdleTimeout:    time.Minute,
			Labels:         "self-hosted",
			RunnerWorkDir:  "_work",
		},
		runtime,
		nil,
		provider,
		daemonTestState{},
		log,
	)

	return New(
		Config{
			PollInterval:    time.Second,
			WebhookEnabled:  true,
			WebhookPort:     9876,
			WebhookDebounce: 0,
		},
		reconciler,
		provider,
		nil,
		runtime,
		nil,
		log,
	)
}

func TestGroupsForEvent_RoutesToMatchingRunnerClass(t *testing.T) {
	d := &Daemon{groups: []RunnerGroup{
		{ID: "typescript", MatchLabels: []string{"self-hosted", "typescript"}},
		{ID: "rust", MatchLabels: []string{"self-hosted", "rust"}},
	}}
	event := &domain.WebhookEvent{Labels: []string{"self-hosted", "linux", "x64", "rust"}}

	groups := d.groupsForEvent(event)
	if len(groups) != 1 || groups[0].ID != "rust" {
		t.Fatalf("expected rust group, got %+v", groups)
	}
}

func TestGroupsForEvent_FallsBackToAllGroupsWhenNoLabelsMatch(t *testing.T) {
	d := &Daemon{groups: []RunnerGroup{
		{ID: "typescript", MatchLabels: []string{"typescript"}},
		{ID: "rust", MatchLabels: []string{"rust"}},
	}}
	event := &domain.WebhookEvent{Labels: []string{"self-hosted", "linux", "x64"}}

	groups := d.groupsForEvent(event)
	if len(groups) != 2 {
		t.Fatalf("expected fallback to both groups, got %+v", groups)
	}
}

func TestGroupsForEvent_FiltersByOrgTargetBeforeLabelFallback(t *testing.T) {
	d := &Daemon{groups: []RunnerGroup{
		{ID: "old-customer", Target: "OldCustomer", MatchLabels: []string{"self-hosted", "linux"}},
		{ID: "cac", Target: "cac-group", MatchLabels: []string{"runner-class-cac"}},
	}}
	event := &domain.WebhookEvent{
		Repo:   "cac-group/cacmin-bot",
		Labels: []string{"self-hosted", "linux", "runner-class-other"},
	}

	groups := d.groupsForEvent(event)
	if len(groups) != 1 || groups[0].ID != "cac" {
		t.Fatalf("expected cac group only, got %+v", groups)
	}
}

func TestGroupsForEvent_FiltersByRepositoryTarget(t *testing.T) {
	d := &Daemon{groups: []RunnerGroup{
		{ID: "personal", Target: "Cordtus/gh-runner-scaler", RepoScoped: true, MatchLabels: []string{"self-hosted"}},
		{ID: "cac", Target: "cac-group", MatchLabels: []string{"self-hosted"}},
	}}
	event := &domain.WebhookEvent{
		Repo:   "Cordtus/gh-runner-scaler",
		Labels: []string{"self-hosted", "linux"},
	}

	groups := d.groupsForEvent(event)
	if len(groups) != 1 || groups[0].ID != "personal" {
		t.Fatalf("expected personal repo group only, got %+v", groups)
	}
}

func TestAuditQueuedJobs_ReplacesFormerQueuedDemandWhenLaterAuditIsEmpty(t *testing.T) {
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	statePath := filepath.Join(t.TempDir(), "demand.json")
	tracker, err := demand.NewTracker(statePath, time.Hour, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	auditor := &queuedJobAuditCI{jobs: []domain.QueuedJob{{
		ID:       42,
		Repo:     "Cordtus/the-clearooor",
		Labels:   []string{"self-hosted", "x64"},
		QueuedAt: now,
	}}}
	d := &Daemon{
		groups: []RunnerGroup{{
			ID:          "the-clearooor",
			Target:      "Cordtus/the-clearooor",
			RepoScoped:  true,
			MatchLabels: []string{"self-hosted", "x64"},
			CI:          auditor,
		}},
		demand:    tracker,
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		triggerCh: make(chan string, 1),
	}

	d.auditQueuedJobs(context.Background())
	if got := tracker.Snapshot("the-clearooor").QueuedJobs; got != 1 {
		t.Fatalf("queued jobs after non-empty audit = %d, want 1", got)
	}
	<-d.triggerCh

	auditor.jobs = nil
	d.auditQueuedJobs(context.Background())
	if got := tracker.Snapshot("the-clearooor").QueuedJobs; got != 0 {
		t.Fatalf("queued jobs after later empty audit = %d, want 0", got)
	}
	reloaded, err := demand.NewTracker(statePath, time.Hour, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Snapshot("the-clearooor").QueuedJobs; got != 0 {
		t.Fatalf("persisted queued jobs after later empty audit = %d, want 0", got)
	}
	if got := len(d.triggerCh); got != 0 {
		t.Fatalf("triggers after empty audit = %d, want 0", got)
	}
}

func TestAuditQueuedJobs_RetainsWebhookDemandQueuedWhileAuditSnapshotIsInFlight(t *testing.T) {
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	tracker, err := demand.NewTracker(filepath.Join(t.TempDir(), "demand.json"), time.Hour, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.Queue("the-clearooor", domain.QueuedJob{ID: 1, QueuedAt: now}); err != nil {
		t.Fatal(err)
	}
	auditor := &blockingQueuedJobAuditCI{
		daemonTestCI: daemonTestCI{event: &domain.WebhookEvent{
			Type:   domain.EventJobQueued,
			JobID:  2,
			Repo:   "Cordtus/the-clearooor",
			Labels: []string{"self-hosted", "x64"},
		}},
		listStarted: make(chan struct{}),
		releaseList: make(chan struct{}),
	}
	d := &Daemon{
		ci: auditor,
		groups: []RunnerGroup{{
			ID:          "the-clearooor",
			Target:      "Cordtus/the-clearooor",
			RepoScoped:  true,
			MatchLabels: []string{"self-hosted", "x64"},
			CI:          auditor,
		}},
		demand:    tracker,
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		triggerCh: make(chan string, 2),
		debouncer: newDebouncer(),
	}

	auditDone := make(chan struct{})
	go func() {
		d.auditQueuedJobs(context.Background())
		close(auditDone)
	}()
	<-auditor.listStarted

	webhookDone := make(chan struct{})
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`))
		req.Header.Set("X-Hub-Signature-256", "sha256=test")
		req.Header.Set("X-GitHub-Event", "workflow_job")
		d.handleWebhook(httptest.NewRecorder(), req)
		close(webhookDone)
	}()

	select {
	case <-webhookDone:
		// The old implementation allows the webhook write to race ahead of Replace.
	case <-time.After(100 * time.Millisecond):
		// A serialized audit keeps the webhook write pending until its replacement completes.
	}
	close(auditor.releaseList)
	<-auditDone
	<-webhookDone

	if got := tracker.Snapshot("the-clearooor").QueuedJobs; got != 1 {
		t.Fatalf("queued jobs after audit and concurrent webhook = %d, want 1", got)
	}
}

func waitForTriggerCount(t *testing.T, d *Daemon, want int) {
	t.Helper()

	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := len(d.triggerCh); got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for %d queued triggers, got %d", want, len(d.triggerCh))
}

func waitForCondition(t *testing.T, fn func() bool) {
	t.Helper()

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}

	t.Fatal("timed out waiting for condition")
}

func TestHandleWebhook_TriggersForWorkflowJobs(t *testing.T) {
	t.Run("queued", func(t *testing.T) {
		d := newTestDaemon(t, daemonTestCI{
			event: &domain.WebhookEvent{
				Type:   domain.EventJobQueued,
				Repo:   "Acme/repo",
				Detail: "queued: Acme/repo / quality",
			},
		})

		req := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
		req.Header.Set("X-Hub-Signature-256", "sha256=test")
		req.Header.Set("X-GitHub-Event", "workflow_job")
		rr := httptest.NewRecorder()

		d.handleWebhook(rr, req)

		if rr.Code != 200 {
			t.Fatalf("expected 200 response, got %d", rr.Code)
		}
		waitForTriggerCount(t, d, 1)
	})

	t.Run("completed", func(t *testing.T) {
		d := newTestDaemon(t, daemonTestCI{
			event: &domain.WebhookEvent{
				Type:   domain.EventJobCompleted,
				Repo:   "Acme/repo",
				Detail: "completed: Acme/repo / quality",
			},
		})

		req := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
		req.Header.Set("X-Hub-Signature-256", "sha256=test")
		req.Header.Set("X-GitHub-Event", "workflow_job")
		rr := httptest.NewRecorder()

		d.handleWebhook(rr, req)

		if rr.Code != 200 {
			t.Fatalf("expected 200 response, got %d", rr.Code)
		}
		waitForTriggerCount(t, d, 1)
	})
}

func TestHandleWebhook_DebounceIsScopedPerDaemonInstance(t *testing.T) {
	makeRequest := func() *http.Request {
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
		req.Header.Set("X-Hub-Signature-256", "sha256=test")
		req.Header.Set("X-GitHub-Event", "workflow_job")
		return req
	}

	event := daemonTestCI{
		event: &domain.WebhookEvent{
			Type:   domain.EventJobQueued,
			Repo:   "Acme/repo",
			Detail: "queued: Acme/repo / quality",
		},
	}

	d1 := newTestDaemon(t, event)
	d1.cfg.WebhookDebounce = 20 * time.Millisecond
	d2 := newTestDaemon(t, event)
	d2.cfg.WebhookDebounce = 20 * time.Millisecond

	d1.handleWebhook(httptest.NewRecorder(), makeRequest())
	d2.handleWebhook(httptest.NewRecorder(), makeRequest())

	time.Sleep(50 * time.Millisecond)

	if got := len(d1.triggerCh); got != 1 {
		t.Fatalf("expected first daemon to receive its own debounced trigger, got %d", got)
	}
	if got := len(d2.triggerCh); got != 1 {
		t.Fatalf("expected second daemon to receive its own debounced trigger, got %d", got)
	}
}

func TestHandleWebhook_DebounceHonorsLifecycleCancellation(t *testing.T) {
	d := newTestDaemon(t, daemonTestCI{
		event: &domain.WebhookEvent{
			Type:   domain.EventJobQueued,
			Repo:   "Acme/repo",
			Detail: "queued: Acme/repo / quality",
		},
	})
	d.cfg.WebhookDebounce = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	d.lifecycleCtx = ctx
	cancel()

	req := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
	req.Header.Set("X-Hub-Signature-256", "sha256=test")
	req.Header.Set("X-GitHub-Event", "workflow_job")

	d.handleWebhook(httptest.NewRecorder(), req)
	time.Sleep(50 * time.Millisecond)

	if got := len(d.triggerCh); got != 0 {
		t.Fatalf("expected canceled daemon lifecycle to suppress debounced trigger, got %d", got)
	}
}

func TestHandleStatus_ReturnsDaemonSnapshot(t *testing.T) {
	d := newTestDaemon(t, daemonTestCI{})
	d.recordWebhook("workflow_job", &domain.WebhookEvent{Detail: "queued: Acme/repo / quality"})

	req := httptest.NewRequest("GET", "/statusz", nil)
	rr := httptest.NewRecorder()

	d.handleStatus(rr, req)

	if rr.Code != 200 {
		t.Fatalf("expected 200 response, got %d", rr.Code)
	}
	var status statusSnapshot
	if err := json.Unmarshal(rr.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if !status.WebhookEnabled {
		t.Fatal("WebhookEnabled = false, want true")
	}
	if status.LastWebhookType != "workflow_job" {
		t.Fatalf("LastWebhookType = %q, want workflow_job", status.LastWebhookType)
	}
}

func TestHandleHealth_RestrictsMethods(t *testing.T) {
	d := newTestDaemon(t, daemonTestCI{})

	getReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	getRR := httptest.NewRecorder()
	d.handleHealth(getRR, getReq)

	if getRR.Code != http.StatusOK {
		t.Fatalf("expected GET health to return 200, got %d", getRR.Code)
	}
	if body := getRR.Body.String(); body != "ok" {
		t.Fatalf("expected health body ok, got %q", body)
	}

	postReq := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	postRR := httptest.NewRecorder()
	d.handleHealth(postRR, postReq)

	if postRR.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected POST health to return 405, got %d", postRR.Code)
	}
}

func TestHandleStatus_RestrictsMethods(t *testing.T) {
	d := newTestDaemon(t, daemonTestCI{})

	req := httptest.NewRequest(http.MethodPost, "/statusz", nil)
	rr := httptest.NewRecorder()
	d.handleStatus(rr, req)

	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected POST status to return 405, got %d", rr.Code)
	}
}

func TestDoReconcile_RerunsWhenTriggeredDuringAnActivePass(t *testing.T) {
	ci := newBlockingCI()
	d := newTestDaemon(t, ci)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.doReconcile(ctx)
	}()

	select {
	case <-ci.firstStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for first reconcile pass to start")
	}

	d.Trigger()
	close(ci.releaseFirst)
	wg.Wait()

	if got := ci.calls.Load(); got != 2 {
		t.Fatalf("expected reconcile to rerun after a trigger during the first pass, got %d calls", got)
	}

	status := d.snapshotStatus()
	if status.ReconcileRuns != 2 {
		t.Fatalf("expected reconcile run count 2, got %d", status.ReconcileRuns)
	}
	if status.TriggerSequence != 1 {
		t.Fatalf("expected trigger sequence 1, got %d", status.TriggerSequence)
	}
	if status.LastReconcileStartedAt == "" || status.LastReconcileFinishedAt == "" || status.LastSuccessfulReconcileAt == "" {
		t.Fatalf("expected reconcile timestamps to be recorded, got %+v", status)
	}
}

func TestDoReconcile_RerunAfterTargetedTriggerReconcilesAllGroups(t *testing.T) {
	rustCI := newBlockingCI()
	typeScriptCI := &countingCI{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rustReconciler := engine.NewReconciler(
		engine.ReconcilerConfig{
			Prefix:         "rust-auto",
			MaxAutoRunners: 0,
			IdleTimeout:    time.Minute,
			Labels:         "self-hosted,rust",
			RunnerWorkDir:  "_work",
		},
		daemonTestRuntime{},
		nil,
		rustCI,
		daemonTestState{},
		log,
	)
	typeScriptReconciler := engine.NewReconciler(
		engine.ReconcilerConfig{
			Prefix:         "ts-auto",
			MaxAutoRunners: 0,
			IdleTimeout:    time.Minute,
			Labels:         "self-hosted,typescript",
			RunnerWorkDir:  "_work",
		},
		daemonTestRuntime{},
		nil,
		typeScriptCI,
		daemonTestState{},
		log,
	)
	d := NewWithRunnerGroups(
		Config{PollInterval: time.Second},
		[]RunnerGroup{
			{ID: "rust", Prefix: "rust-auto", Reconciler: rustReconciler, CI: rustCI, Runtime: daemonTestRuntime{}},
			{ID: "typescript", Prefix: "ts-auto", Reconciler: typeScriptReconciler, CI: typeScriptCI, Runtime: daemonTestRuntime{}},
		},
		nil,
		nil,
		log,
	)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.doReconcileGroups(ctx, []string{"rust"})
	}()

	select {
	case <-rustCI.firstStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for first rust reconcile pass to start")
	}

	d.TriggerGroup("typescript")
	close(rustCI.releaseFirst)
	wg.Wait()

	if got := rustCI.calls.Load(); got != 2 {
		t.Fatalf("rust reconcile calls = %d, want 2", got)
	}
	if got := typeScriptCI.calls.Load(); got != 1 {
		t.Fatalf("typescript reconcile calls = %d, want 1", got)
	}
}

func TestDoReconcile_MergesBufferedTargetedTriggers(t *testing.T) {
	rustCI := &countingCI{}
	typeScriptCI := &countingCI{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rustReconciler := engine.NewReconciler(
		engine.ReconcilerConfig{
			Prefix:         "rust-auto",
			MaxAutoRunners: 0,
			IdleTimeout:    time.Minute,
			Labels:         "self-hosted,rust",
			RunnerWorkDir:  "_work",
		},
		daemonTestRuntime{},
		nil,
		rustCI,
		daemonTestState{},
		log,
	)
	typeScriptReconciler := engine.NewReconciler(
		engine.ReconcilerConfig{
			Prefix:         "ts-auto",
			MaxAutoRunners: 0,
			IdleTimeout:    time.Minute,
			Labels:         "self-hosted,typescript",
			RunnerWorkDir:  "_work",
		},
		daemonTestRuntime{},
		nil,
		typeScriptCI,
		daemonTestState{},
		log,
	)
	d := NewWithRunnerGroups(
		Config{PollInterval: time.Second},
		[]RunnerGroup{
			{ID: "rust", Prefix: "rust-auto", Reconciler: rustReconciler, CI: rustCI, Runtime: daemonTestRuntime{}},
			{ID: "typescript", Prefix: "ts-auto", Reconciler: typeScriptReconciler, CI: typeScriptCI, Runtime: daemonTestRuntime{}},
		},
		nil,
		nil,
		log,
	)
	d.triggerCh <- "typescript"

	d.doReconcileGroups(context.Background(), []string{"rust"})

	if got := rustCI.calls.Load(); got != 1 {
		t.Fatalf("rust reconcile calls = %d, want 1", got)
	}
	if got := typeScriptCI.calls.Load(); got != 1 {
		t.Fatalf("typescript reconcile calls = %d, want 1", got)
	}
	if got := len(d.triggerCh); got != 0 {
		t.Fatalf("expected buffered trigger to be drained, got %d buffered signals", got)
	}
}

func TestDoReconcile_DrainsRedundantQueuedTriggerBeforeReturn(t *testing.T) {
	ci := newBlockingCI()
	d := newTestDaemon(t, ci)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.doReconcile(ctx)
	}()

	select {
	case <-ci.firstStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for first reconcile pass to start")
	}

	d.Trigger()
	d.triggerCh <- ""
	close(ci.releaseFirst)
	wg.Wait()

	if got := ci.calls.Load(); got != 2 {
		t.Fatalf("expected exactly one rerun, got %d calls", got)
	}
	if got := len(d.triggerCh); got != 0 {
		t.Fatalf("expected redundant queued trigger to be drained, got %d buffered signals", got)
	}
}

func TestDoReconcile_DrainsBufferedTriggerCoveredByCurrentPass(t *testing.T) {
	ci := newBlockingCI()
	d := newTestDaemon(t, ci)
	d.Trigger()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.doReconcile(ctx)
	}()

	select {
	case <-ci.firstStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for reconcile pass to start")
	}

	close(ci.releaseFirst)
	wg.Wait()

	if got := ci.calls.Load(); got != 1 {
		t.Fatalf("expected buffered trigger to be covered by the current pass, got %d calls", got)
	}
	if got := len(d.triggerCh); got != 0 {
		t.Fatalf("expected buffered trigger to be drained, got %d queued signals", got)
	}

	status := d.snapshotStatus()
	if status.TriggerSequence != 1 {
		t.Fatalf("expected trigger sequence 1, got %d", status.TriggerSequence)
	}
	if status.ReconcileRuns != 1 {
		t.Fatalf("expected reconcile runs 1, got %d", status.ReconcileRuns)
	}
}

func TestDoReconcile_TracksFailureInStatus(t *testing.T) {
	d := newTestDaemon(t, failingCI{})

	d.doReconcile(context.Background())

	status := d.snapshotStatus()
	if status.ReconcileRuns != 1 {
		t.Fatalf("expected reconcile run count 1, got %d", status.ReconcileRuns)
	}
	if status.ReconcileFailures != 1 {
		t.Fatalf("expected reconcile failure count 1, got %d", status.ReconcileFailures)
	}
	if status.LastReconcileError == "" {
		t.Fatal("expected reconcile error to be recorded")
	}
	if status.LastSuccessfulReconcileAt != "" {
		t.Fatalf("expected no successful reconcile timestamp, got %q", status.LastSuccessfulReconcileAt)
	}
}

func TestHandlePushEvent_CollapsesSameRepoBurst(t *testing.T) {
	runtime := &syncCountingRuntime{
		containers: []domain.Container{{Name: "gh-runner", Status: domain.StatusRunning}},
	}
	d := newTestDaemonWithRuntime(t, daemonTestCI{}, runtime)
	d.cfg.WebhookDebounce = 20 * time.Millisecond
	d.cfg.SyncRepos = map[string]string{"Acme/repo": "/cache/repo"}

	event := &domain.WebhookEvent{
		Type:          domain.EventPush,
		Repo:          "Acme/repo",
		Ref:           "refs/heads/main",
		DefaultBranch: "main",
		Detail:        "push refs/heads/main to Acme/repo (0123456)",
	}

	d.handlePushEvent(event)
	time.Sleep(10 * time.Millisecond)
	d.handlePushEvent(event)

	waitForCondition(t, func() bool {
		return runtime.execCalls.Load() == 1
	})
}

func TestHandlePushEvent_HonorsLifecycleCancellation(t *testing.T) {
	runtime := &syncCountingRuntime{
		containers: []domain.Container{{Name: "gh-runner", Status: domain.StatusRunning}},
	}
	d := newTestDaemonWithRuntime(t, daemonTestCI{}, runtime)
	d.cfg.WebhookDebounce = 20 * time.Millisecond
	d.cfg.SyncRepos = map[string]string{"Acme/repo": "/cache/repo"}

	ctx, cancel := context.WithCancel(context.Background())
	d.lifecycleCtx = ctx
	cancel()

	d.handlePushEvent(&domain.WebhookEvent{
		Type:          domain.EventPush,
		Repo:          "Acme/repo",
		Ref:           "refs/heads/main",
		DefaultBranch: "main",
		Detail:        "push refs/heads/main to Acme/repo (0123456)",
	})

	time.Sleep(50 * time.Millisecond)

	if got := runtime.execCalls.Load(); got != 0 {
		t.Fatalf("expected canceled lifecycle to suppress cache sync, got %d exec calls", got)
	}
}
