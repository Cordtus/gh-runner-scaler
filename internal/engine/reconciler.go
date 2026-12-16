// Package engine contains the scaling logic. It depends only on interfaces
// from iface/ and types from domain/ -- never on concrete providers.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Cordtus/gh-runner-scaler/internal/domain"
	"github.com/Cordtus/gh-runner-scaler/internal/iface"
	"github.com/Cordtus/gh-runner-scaler/internal/runnerobs"
)

const runnerAvailabilityGrace = 2 * time.Minute
const runnerInstallDir = "/home/runner/actions-runner/current"

// materializingGrace bounds how long a materializing clone is protected
// from cleanup after its last demand-interest stamp. It must exceed the
// bounded template-copy wait (15m) plus a pass's provisioning tail: a pass
// blocks inside the clone wait and cannot re-stamp its interest during
// that window.
const materializingGrace = 20 * time.Minute

// errCreateOpBusy marks a clone whose LXD create (template copy) operation is
// still running. Every other operation against the instance fails until the
// copy finishes, so the only correct action is to wait and retry a later pass.
var errCreateOpBusy = errors.New("instance busy running a create operation")

// isCreateOpBusy reports whether err is (or wraps) LXD's rejection of an
// operation against an instance whose create op is still in flight.
func isCreateOpBusy(err error) bool {
	return err != nil && strings.Contains(err.Error(), `busy running a "create" operation`)
}

// ReconcilerConfig holds the tuning parameters for the reconciler.
type ReconcilerConfig struct {
	Prefix         string
	Baseline       bool
	BaselineName   string
	MaxAutoRunners int
	IdleTimeout    time.Duration
	Labels         string
	RunnerWorkDir  string
	CacheEnabled   bool
	CachePrune     domain.CachePrunePolicy
	// Template is the container name clones come from. When the pool uses a
	// generic prefix the template's name shares that prefix; the scaler must
	// never manage it.
	Template string
	// ProtectedContainers names the scaler must never count as overflow or
	// tear down: hand-maintained management containers and the template.
	ProtectedContainers []string
	// ForeignRunners, when set, returns the runner names registered with
	// every OTHER runner class sharing this class's container prefix. The
	// orphan check consults it before any teardown: with a shared generic
	// prefix, a container registered by a sibling class is that class's
	// property, not an orphan. Nil means single-class pool (no check).
	ForeignRunners func(ctx context.Context) (map[string]bool, error)
	// Ephemeral registers overflow runners with --ephemeral (one job per
	// runner, self-deregistration after). False keeps runners registered
	// and idle between jobs so a warm runner serves the next queued job
	// without provisioning. The idle teardown deregisters either way.
	Ephemeral     bool
	ReadyCheck    []string      // command to poll inside container (e.g. ["test", "-f", "/home/runner/config.sh"])
	ReadyTimeout  time.Duration // max wait for container boot
	Observability *runnerobs.Bootstrapper
}

// Reconciler implements the scale-up/scale-down decision loop.
type Reconciler struct {
	cfg     ReconcilerConfig
	runtime iface.ContainerRuntime
	cache   iface.CacheManager // nil if cache is disabled
	ci      iface.CIProvider
	state   iface.StateStore
	log     *slog.Logger
}

type reconcilePass struct {
	removeToken        string
	removeTokenFetched bool
}

type scaleDownResult struct {
	deleted bool
	err     error
}

// NewReconciler creates a Reconciler wired to the given providers.
func NewReconciler(
	cfg ReconcilerConfig,
	runtime iface.ContainerRuntime,
	cache iface.CacheManager,
	ci iface.CIProvider,
	state iface.StateStore,
	log *slog.Logger,
) *Reconciler {
	if log == nil {
		log = slog.Default()
	}
	return &Reconciler{
		cfg:     cfg,
		runtime: runtime,
		cache:   cache,
		ci:      ci,
		state:   state,
		log:     log.With("component", "reconciler"),
	}
}

// Reconcile performs a single scale-up/scale-down pass.
// This is the direct port of the bash scaler's main() function.
func (r *Reconciler) Reconcile(ctx context.Context) error {
	return r.ReconcileDemand(ctx, domain.CapacityDemand{QueuedJobs: 1})
}

// ReconcileDemand maintains the runner class and provisions overflow only for
// persisted queued work. A zero demand snapshot never creates overflow.
func (r *Reconciler) ReconcileDemand(ctx context.Context, demand domain.CapacityDemand) error {
	// 1. Query runners from CI provider.
	runners, err := r.ci.ListRunners(ctx)
	if err != nil {
		return fmt.Errorf("listing runners: %w", err)
	}

	baselinePending := 0
	if r.cfg.Baseline {
		pending, ensureErr := r.ensureBaseline(ctx, runners)
		if ensureErr != nil {
			r.log.Error("baseline maintenance failed", "event_type", "baseline", "action", "failed", "error", ensureErr)
		} else {
			baselinePending = pending
		}
	}

	// 2. Build snapshot.
	snap := buildSnapshot(runners, r.cfg.Prefix)
	availableOnline := AvailableRunnerCountForLabels(runners, r.cfg.Labels)
	r.log.Debug("runner state",
		"event_type", "runner_state",
		"total", snap.Total, "busy", snap.Busy, "idle", snap.Idle,
		"auto", snap.Auto, "permanent", snap.Permanent, "available_online", availableOnline,
	)

	// 3. List auto-scaled containers from runtime. Protected containers
	// (the permanent baseline, the template, hand-built management
	// containers) are excluded from capacity math and scale-down, but they
	// stay in the occupancy view: overflow names must never collide with
	// them when the pool shares one generic prefix.
	occupancy, err := r.runtime.ListContainers(ctx, r.cfg.Prefix)
	if err != nil {
		return fmt.Errorf("listing containers: %w", err)
	}
	containers := managedContainers(occupancy, r.cfg)
	autoCount := len(containers)
	if availableOnline == 0 {
		containers = r.refreshContainerStatuses(ctx, containers)
	}

	// 4. Scale down: iterate auto containers.
	now := time.Now()
	pass := &reconcilePass{}
	removed := make(map[string]bool)
	var materializing []string
	pendingCapacity := 0
	adopted := 0
	handleScaleDown := func(name string) {
		result := r.scaleDown(ctx, name, runners, pass)
		if result.deleted {
			autoCount--
			removed[name] = true
		}
		if result.err != nil {
			r.log.Warn("scale-down cleanup encountered errors", "container", name, "error", result.err)
		}
	}
	for i, c := range containers {
		status := c.Status
		if status == domain.StatusUnknown || (availableOnline > 0 && status == domain.StatusStopped) {
			status, err = r.refreshContainerStatus(ctx, &containers[i])
			if err != nil {
				r.log.Warn("failed to get container status", "container", c.Name, "error", err)
				continue
			}
			c.Status = status
		}

		runner, runnerFound := findRunner(c.Name, runners)
		switch {
		case status == domain.StatusStopped:
			if !runnerFound {
				// Not registered with this class's target. Provisioning
				// state decides: a container the pool provisioned and
				// that has since deregistered is a finished ephemeral
				// runner (job complete). Without state the container was
				// never provisioned: a template copy still running or
				// expired past the bounded clone wait. Tearing that down
				// as "job complete" lets every class sharing the prefix
				// race to delete a clone that never started (issue #25).
				if _, stateErr := r.state.GetLastActive(ctx, c.Name); stateErr != nil {
					materializing = append(materializing, c.Name)
					r.log.Info("materializing clone (no provisioning state)",
						"event_type", "materializing", "action", "detected",
						"container", c.Name, "runner", c.Name,
						"detail", "template copy incomplete or expired",
					)
					continue
				}
			}
			// Grounded in this class's GitHub state: the container is
			// registered here (idle or stale-busy flag) and stopped, or
			// it was provisioned by the pool and has since deregistered.
			// An ephemeral runner finished its job and stopped.
			r.log.Info("container stopped (job complete)", "event_type", "scale_down", "action", "eligible", "container", c.Name, "runner", c.Name, "detail", "job complete")
			handleScaleDown(c.Name)

		case runnerFound && runner.Busy:
			r.state.SetLastActive(ctx, c.Name, now)

		case !runnerFound:
			// The baseline is never an orphan: the baseline-repair path in
			// the scale-up step owns its registration (and must register it
			// non-ephemeral even when the class runs ephemeral). The orphan
			// branch would otherwise adopt it under the class's ephemeral
			// mode and make the permanent runner deregister after one job.
			if r.cfg.Baseline && c.Name == r.cfg.BaselineName {
				continue
			}
			// Container is running but has no registered runner in this
			// class's target. Three legitimate states reach this branch:
			// the normal ephemeral post-job window (the runner deregisters
			// itself before the container stops), a container owned by
			// another class sharing the generic prefix, and a genuinely
			// dead registration. The orphan fallback waits the full idle
			// timeout before cleaning up; earlier teardown could delete a
			// container whose job was just starting on a foreign target.
			lastActive, err := r.state.GetLastActive(ctx, c.Name)
			if err != nil {
				r.state.SetLastActive(ctx, c.Name, now)
				lastActive = now
			}
			if now.Sub(lastActive) < r.cfg.IdleTimeout {
				continue
			}
			// Central-pool rule 1: a container registered with a sibling
			// class is that class's property. Never orphan-teardown it.
			if foreign, err := r.foreignRunners(ctx); err != nil {
				r.log.Warn("foreign runner lookup failed; skipping orphan teardown this pass",
					"container", c.Name, "error", err)
				continue
			} else if foreign[c.Name] {
				r.log.Info("container owned by a sibling class",
					"event_type", "scale_down", "action", "skipped",
					"container", c.Name, "runner", c.Name,
					"detail", "registered with another runner class",
				)
				continue
			}
			// Central-pool rule 2: never destroy capacity while this class
			// still needs runners. An idle orphan with queued demand is
			// adopted in place (re-registered) — a ~20 s registration
			// instead of a teardown plus a fresh clone.
			if needNow := demand.QueuedJobs - availableOnline - pendingCapacity - baselinePending; needNow > 0 {
				r.log.Info("adopting orphaned container (queued demand)",
					"event_type", "scale_up", "action", "adopting",
					"container", c.Name, "runner", c.Name,
					"queued_jobs", demand.QueuedJobs, "need", needNow,
				)
				if err := r.state.MarkMaterializing(ctx, c.Name, now); err != nil {
					r.log.Warn("failed to mark orphan for adoption", "container", c.Name, "error", err)
				}
				if r.adoptMaterializing(ctx, c.Name) {
					adopted++
					continue
				}
				// Adoption failed (e.g. a broken container): fall through
				// to the teardown below on the next pass — do not spin.
				r.log.Info("orphan adoption failed; deferring teardown to the next pass",
					"container", c.Name)
				continue
			}
			r.log.Info("orphaned container (no registered runner)", "event_type", "scale_down", "action", "eligible", "container", c.Name, "runner", c.Name, "detail", "orphaned container")
			handleScaleDown(c.Name)

		default:
			// Container is running with a registered idle runner.
			lastActive, err := r.state.GetLastActive(ctx, c.Name)
			if err != nil {
				// No state file -- initialize it.
				r.state.SetLastActive(ctx, c.Name, now)
				lastActive = now
			}
			idleDur := now.Sub(lastActive)
			if pendingRunnerCapacity(status, runner, r.cfg.Labels, idleDur, r.pendingAvailabilityGrace()) {
				pendingCapacity++
			}
			if idleDur >= r.cfg.IdleTimeout {
				r.log.Info("container idle past timeout",
					"event_type", "scale_down", "action", "eligible", "container", c.Name, "runner", c.Name, "idle", idleDur.Round(time.Second),
				)
				handleScaleDown(c.Name)
			}
		}
	}

	// 5. Scale up only when persisted queued demand exceeds idle and
	// provisioning capacity. Name picking uses the full occupancy view
	// (protected names are real containers) while the cap counts managed
	// overflow only. Orphans adopted in place during the scale-down pass
	// count as provisioned capacity.
	needed := demand.QueuedJobs - availableOnline - pendingCapacity - baselinePending - adopted

	// Materializing clones: adopt them when overflow demand persists --
	// start and register the finished copy instead of cloning a fresh
	// container on top of it -- and delete them cleanly once no create op
	// is running and no class needs them. While a class still needs the
	// clone it re-stamps the materializing mark, which keeps sibling
	// classes sharing the prefix from deleting it underneath the adopter.
	// An adopt/delete attempt against a copy op that is still running
	// fails harmlessly and is retried next pass; no fresh clone ever
	// starts on top of an unresolved one, so the churn from issue #25
	// (clone -> expired wait -> delete -> clone under a new index) cannot
	// loop.
	if len(materializing) > 0 {
		for _, name := range materializing {
			if needed > 0 {
				if err := r.state.MarkMaterializing(ctx, name, now); err != nil {
					r.log.Warn("failed to re-stamp materializing clone", "container", name, "error", err)
				}
				if r.adoptMaterializing(ctx, name) {
					needed--
				}
				continue
			}
			markedAt, matErr := r.state.GetMaterializing(ctx, name)
			if matErr == nil && now.Sub(markedAt) < materializingGrace {
				r.log.Info("deferring materializing clone cleanup (recent demand interest)",
					"event_type", "materializing", "action", "deferred",
					"container", name, "runner", name,
				)
				continue
			}
			handleScaleDown(name)
		}
		if needed > 0 {
			r.log.Info("deferring fresh clones until materializing clones resolve",
				"event_type", "scale_up", "action", "deferred",
				"materializing", len(materializing), "needed", needed,
			)
			return nil
		}
	}

	for needed > 0 && autoCount < r.cfg.MaxAutoRunners {
		r.log.Info("queued demand requires overflow", "event_type", "scale_up", "action", "requested", "queued_jobs", demand.QueuedJobs, "needed", needed)
		name, err := r.scaleUp(ctx, filterRemovedContainers(occupancy, removed))
		if err != nil {
			r.log.Error("scale-up failed", "event_type", "scale_up", "action", "failed", "error", err)
			break
		}
		occupancy = append(occupancy, domain.Container{Name: name, Status: domain.StatusRunning})
		// The clone may have reused a name freed by a scale-down earlier in
		// this pass. Un-remove it so later scale-ups in the same pass see it
		// in `existing` and pick the next free name instead of colliding.
		delete(removed, name)
		autoCount++
		needed--
	}

	return nil
}

// foreignRunners returns the runner names registered with every OTHER
// runner class sharing this class's container prefix. Nil config hook =
// single-class pool: no foreign names.
func (r *Reconciler) foreignRunners(ctx context.Context) (map[string]bool, error) {
	if r.cfg.ForeignRunners == nil {
		return nil, nil
	}
	return r.cfg.ForeignRunners(ctx)
}

// scaleUp provisions a new ephemeral runner container.
// Preserves the full bash scaler sequence: clone -> cache attach -> start ->
// wait ready -> symlinks -> config.sh --ephemeral -> svc.sh install+start -> track state.
func (r *Reconciler) scaleUp(ctx context.Context, existing []domain.Container) (string, error) {
	r.suspendRunnerInventoryCache()
	token, err := r.ci.GetRegistrationToken(ctx)
	if err != nil {
		r.resumeRunnerInventoryCache()
		return "", fmt.Errorf("getting registration token: %w", err)
	}
	defer r.resumeRunnerInventoryCache()

	name, err := r.cloneWithFreshName(ctx, existing)
	if err != nil {
		return "", err
	}
	if err := r.configureClonedRunner(ctx, name, token, true); err != nil {
		return "", err
	}
	return name, nil
}

// adoptMaterializing starts and registers a stopped clone the pool never
// provisioned: a template copy that finished after the bounded clone wait
// expired. It reports whether the clone came online. A failed attempt is
// cleaned up by configureClonedRunner; a copy op that is still running
// fails the attempt harmlessly and is retried on the next pass.
func (r *Reconciler) adoptMaterializing(ctx context.Context, name string) bool {
	r.log.Info("adopting materializing clone", "event_type", "scale_up", "action", "adopting", "container", name, "runner", name)
	token, err := r.ci.GetRegistrationToken(ctx)
	if err != nil {
		r.log.Error("materializing clone adoption failed", "event_type", "scale_up", "action", "failed", "container", name, "runner", name, "error", err)
		return false
	}
	if err := r.configureClonedRunner(ctx, name, token, true); err != nil {
		if errors.Is(err, errCreateOpBusy) {
			// Still copying: leave the stamp, retry on a later pass.
			r.log.Info("materializing clone still copying; deferring", "event_type", "scale_up", "action", "deferred", "container", name, "runner", name)
			return false
		}
		r.log.Error("materializing clone adoption failed", "event_type", "scale_up", "action", "failed", "container", name, "runner", name, "error", err)
		return false
	}
	return true
}

func (r *Reconciler) configureClonedRunner(ctx context.Context, name, token string, _ bool) error {
	// The class-level mode governs every registration. The baseline repair
	// path overrides explicitly (it is always non-ephemeral).
	return r.configureRunner(ctx, name, token, r.cfg.Ephemeral)
}

func (r *Reconciler) configureRunner(ctx context.Context, name, token string, ephemeral bool) error {
	r.log.Info("scaling up", "event_type", "scale_up", "action", "started", "container", name, "runner", name)

	// The permanent baseline is repaired in place and must survive any
	// failed provisioning step: never delete or stop it on the failure
	// paths below. Fresh clones keep the cleanup.
	cleanup := func(attemptStop bool) error {
		if r.cfg.Baseline && name == r.cfg.BaselineName {
			return nil
		}
		return r.cleanupFailedScaleUp(ctx, name, attemptStop)
	}

	// Attach cache volume (optional).
	if r.cache != nil && r.cfg.CacheEnabled {
		if err := r.cache.AttachCache(ctx, name); err != nil {
			r.log.Warn("cache attach failed", "container", name, "error", err)
			// Non-fatal: continue without cache.
		}
	}

	// A clone adopted before its provisioning ran (daemon restart mid-scale-up,
	// finished LXD create op) still carries the template's inherited volatile
	// MAC; starting it fails LXD validation with a MAC collision. Apply the
	// clone NIC fixes before every start — idempotent, and the baseline's own
	// fresh MAC is kept by the clear rule. A still-running create op rejects
	// config updates with the busy error: defer the attempt like the start
	// path does, no cleanup.
	if err := r.runtime.EnsureCloneNIC(ctx, name); err != nil {
		if isCreateOpBusy(err) {
			return fmt.Errorf("%w: %v", errCreateOpBusy, err)
		}
		return r.scaleUpFailure(name, "preparing clone NIC", err, cleanup(false))
	}

	// Start container. A running instance (the in-place baseline repair)
	// is already booted — starting it again is a LXD error. An unknown
	// status (lookup failure) still attempts the start, exactly like the
	// pre-repair behavior; a failed lookup on a running baseline costs one
	// failed repair attempt and the closure keeps the container.
	status, statusErr := r.runtime.GetContainerStatus(ctx, name)
	if statusErr != nil || status != domain.StatusRunning {
		if err := r.runtime.StartContainer(ctx, name); err != nil {
			if isCreateOpBusy(err) {
				// The clone's template copy is still running (its bounded wait
				// expired but LXD's create op did not). Nothing may touch the
				// instance while that op runs — not start, not delete. Report
				// it retryable: the materializing stamp and the next pass
				// handle it; no cleanup, no error spam.
				return fmt.Errorf("%w: %v", errCreateOpBusy, err)
			}
			return r.scaleUpFailure(name, "starting container", err, cleanup(false))
		}
	}

	// Wait for boot.
	readyCheck := r.cfg.ReadyCheck
	if len(readyCheck) == 0 {
		readyCheck = []string{"test", "-x", runnerInstallDir + "/config.sh"}
	}
	timeout := r.cfg.ReadyTimeout
	if timeout == 0 {
		timeout = 90 * time.Second
	}
	if err := r.runtime.WaitForReady(ctx, name, readyCheck, timeout); err != nil {
		return r.scaleUpFailure(name, "container not ready", err, cleanup(true))
	}

	// Setup cache symlinks (optional).
	if r.cache != nil && r.cfg.CacheEnabled {
		if err := r.cache.SetupCacheSymlinks(ctx, name); err != nil {
			r.log.Warn("cache symlink setup failed", "container", name, "error", err)
		} else if err := r.cache.PruneCache(ctx, name, r.cfg.CachePrune); err != nil {
			r.log.Warn("cache prune failed", "container", name, "error", err)
		}
	}

	lifecycleFlag := ""
	if ephemeral {
		lifecycleFlag = " --ephemeral"
	}
	configCmd := []string{
		"su", "-", "runner", "-c",
		fmt.Sprintf(
			"cd %s && ./config.sh --url %s --token '%s' --name '%s' --labels '%s' --work %s --unattended%s --disableupdate --replace",
			runnerInstallDir, r.ci.RegistrationURL(), token, name, r.cfg.Labels, r.cfg.RunnerWorkDir, lifecycleFlag,
		),
	}
	if out, err := r.runtime.ExecCommand(ctx, name, configCmd); err != nil {
		r.log.Error("runner config failed", "event_type", "scale_up", "action", "config_failed", "container", name, "runner", name, "detail", strings.TrimSpace(out), "error", err)
		return r.scaleUpFailure(name, "runner config failed", err, cleanup(true))
	} else if strings.TrimSpace(out) != "" {
		r.log.Info("runner config output", "event_type", "scale_up", "action", "config_output", "container", name, "runner", name, "detail", strings.TrimSpace(out))
	}
	if r.cfg.Observability != nil {
		if err := r.cfg.Observability.Prepare(ctx, name); err != nil {
			r.log.Warn("runner log delivery disabled", "event_type", "runner_log_delivery", "action", "disabled", "container", name, "runner", name, "error", err)
		}
	}

	// Install and start the runner service. An adopted container still
	// carries its previous service unit; uninstall it first (harmless on
	// fresh clones, where the unit does not exist).
	uninstallCmd := []string{"bash", "-c", "cd " + runnerInstallDir + " && ./svc.sh uninstall || true"}
	r.runtime.ExecCommand(ctx, name, uninstallCmd)
	svcCmd := []string{"bash", "-c", "cd " + runnerInstallDir + " && ./svc.sh install runner && ./svc.sh start"}
	if _, err := r.runtime.ExecCommand(ctx, name, svcCmd); err != nil {
		return r.scaleUpFailure(name, "runner service start failed", err, cleanup(true))
	}

	// Track state.
	if err := r.state.Create(ctx, name); err != nil {
		r.log.Warn("failed to create state", "container", name, "error", err)
	}
	// Provisioning completed: the container is a normal pool member, not a
	// materializing clone anymore. Best-effort; a leftover mark on a
	// provisioned container is ignored by the materializing rules because
	// provisioning state takes precedence.
	if err := r.state.ClearMaterializing(ctx, name); err != nil {
		r.log.Warn("failed to clear materializing stamp", "container", name, "error", err)
	}

	r.log.Info("scaled up", "event_type", "scale_up", "action", "completed", "container", name, "runner", name)
	return nil
}

// ensureBaseline keeps the permanent runner alive. The baseline container is
// NEVER deleted: it is re-registered in place when its runner goes offline,
// started when it is stopped, and cloned from the template only when no
// container exists. Cache garbage on the baseline is pruned on the same
// 24-hour stamp the overflow clones use, but only while the runner is idle.
func (r *Reconciler) ensureBaseline(ctx context.Context, runners []domain.Runner) (int, error) {
	if strings.TrimSpace(r.cfg.BaselineName) == "" {
		return 0, errors.New("baseline name is required")
	}
	for _, runner := range runners {
		if runner.Name != r.cfg.BaselineName {
			continue
		}
		if runner.Status == "online" {
			// Keep the baseline's stamp fresh so the availability grace in
			// the offline path never reasons from a stale timestamp.
			if err := r.state.SetLastActive(ctx, r.cfg.BaselineName, time.Now()); err != nil {
				r.log.Warn("failed to refresh baseline state", "container", r.cfg.BaselineName, "error", err)
			}
			if !runner.Busy && r.cache != nil && r.cfg.CacheEnabled {
				// Opportunistic garbage cleanup on the permanent runner.
				// The prune keeps its own interval stamp inside /cache, so
				// this only does real work at most once per interval.
				if err := r.cache.PruneCache(ctx, r.cfg.BaselineName, r.cfg.CachePrune); err != nil {
					r.log.Warn("baseline cache prune failed", "container", r.cfg.BaselineName, "error", err)
				}
			}
			return 0, nil
		}
	}

	status, err := r.runtime.GetContainerStatus(ctx, r.cfg.BaselineName)
	if err != nil {
		if !isInstanceNotFound(err) {
			return 0, fmt.Errorf("checking baseline container: %w", err)
		}
		// No container yet: clone one from the template. This is the only
		// path that ever creates the baseline.
		r.suspendRunnerInventoryCache()
		token, err := r.ci.GetRegistrationToken(ctx)
		if err != nil {
			r.resumeRunnerInventoryCache()
			return 0, fmt.Errorf("getting baseline registration token: %w", err)
		}
		defer r.resumeRunnerInventoryCache()
		if err := r.runtime.CloneFromTemplate(ctx, r.cfg.BaselineName); err != nil {
			return 0, fmt.Errorf("cloning baseline template: %w", err)
		}
		if err := r.configureRunner(ctx, r.cfg.BaselineName, token, false); err != nil {
			return 0, err
		}
		r.log.Info("baseline ready", "event_type", "baseline", "action", "completed", "container", r.cfg.BaselineName)
		return 1, nil
	}

	if status == domain.StatusRunning {
		// A running baseline whose runner is offline may still be finishing
		// lifecycle work (deregistration after a job). Give it the same
		// grace the overflow path uses before touching the registration.
		lastActive, stateErr := r.state.GetLastActive(ctx, r.cfg.BaselineName)
		if stateErr != nil {
			if err := r.state.SetLastActive(ctx, r.cfg.BaselineName, time.Now()); err != nil {
				r.log.Warn("failed to initialize baseline state", "container", r.cfg.BaselineName, "error", err)
			}
			return 1, nil
		}
		if time.Since(lastActive) < r.pendingAvailabilityGrace() {
			return 1, nil
		}
	} else if err := r.runtime.StartContainer(ctx, r.cfg.BaselineName); err != nil {
		return 0, fmt.Errorf("starting baseline container: %w", err)
	}

	// Re-register the runner INSIDE the existing container. The baseline is
	// never deleted, so this is an in-place repair: a fresh registration
	// token plus config.sh --replace (non-ephemeral), then the service.
	r.suspendRunnerInventoryCache()
	token, err := r.ci.GetRegistrationToken(ctx)
	if err != nil {
		r.resumeRunnerInventoryCache()
		return 0, fmt.Errorf("getting baseline registration token: %w", err)
	}
	defer r.resumeRunnerInventoryCache()
	if err := r.configureRunner(ctx, r.cfg.BaselineName, token, false); err != nil {
		return 0, err
	}
	r.log.Info("baseline re-registered in place", "event_type", "baseline", "action", "completed", "container", r.cfg.BaselineName)
	return 1, nil
}

func (r *Reconciler) cloneWithFreshName(ctx context.Context, existing []domain.Container) (string, error) {
	snapshot := append([]domain.Container(nil), existing...)
	for attempt := 0; attempt < 3; attempt++ {
		name := r.nextName(snapshot)
		// Mark the clone materializing before the copy starts: the mark
		// (in the shared per-prefix store) stops sibling classes from
		// tearing the in-flight copy down, and it carries the timestamp
		// the cleanup grace is measured from. Fail closed: an unmarked
		// clone would look like a job-complete stopped container.
		if err := r.state.MarkMaterializing(ctx, name, time.Now()); err != nil {
			return "", fmt.Errorf("marking clone %s materializing: %w", name, err)
		}
		if err := r.runtime.CloneFromTemplate(ctx, name); err != nil {
			if !isContainerNameConflict(err) {
				return "", fmt.Errorf("cloning template: %w", err)
			}

			latest, listErr := r.runtime.ListContainers(ctx, r.cfg.Prefix)
			if listErr != nil {
				return "", fmt.Errorf("cloning template: %w (refreshing names: %v)", err, listErr)
			}
			// The cap counts managed overflow only, but the name snapshot
			// keeps the full occupancy: nextName must still see protected
			// containers or it re-offers their names.
			if len(managedContainers(latest, r.cfg)) >= r.cfg.MaxAutoRunners {
				return "", fmt.Errorf("cloning template: max auto runners reached during concurrent scale-up")
			}

			snapshot = latest
			r.log.Warn("container name conflict during clone, retrying", "event_type", "scale_up", "action", "retry", "attempt", attempt+1, "error", err)
			continue
		}
		return name, nil
	}
	return "", fmt.Errorf("cloning template: exhausted unique name retries")
}

// managedContainers filters a prefix listing down to the containers the
// reconciler manages: the baseline container, the template, configured
// protected containers, and any name without a numeric suffix (the scaler
// only ever creates <prefix>-N; unnumbered containers inside the prefix's
// namespace are operator-built and are never capacity nor teardown targets).
func managedContainers(containers []domain.Container, cfg ReconcilerConfig) []domain.Container {
	managed := make([]domain.Container, 0, len(containers))
	for _, c := range containers {
		if isProtectedName(c.Name, cfg) {
			continue
		}
		if _, ok := domain.TrailingIndex(c.Name); !ok {
			continue
		}
		managed = append(managed, c)
	}
	return managed
}

// isProtectedName reports whether a container is out of the scaler's
// lifecycle: the permanent baseline, the template, and configured
// protected containers (hand-maintained management containers).
func isProtectedName(name string, cfg ReconcilerConfig) bool {
	if cfg.Template != "" && name == cfg.Template {
		return true
	}
	if cfg.Baseline && name == cfg.BaselineName {
		return true
	}
	for _, protected := range cfg.ProtectedContainers {
		if name == protected {
			return true
		}
	}
	return false
}

// scaleDown tears down a container with belt-and-suspenders deregistration.
func (r *Reconciler) scaleDown(ctx context.Context, name string, runners []domain.Runner, pass *reconcilePass) scaleDownResult {
	r.suspendRunnerInventoryCache()
	defer r.resumeRunnerInventoryCache()

	r.log.Info("scaling down", "event_type", "scale_down", "action", "started", "container", name, "runner", name)
	var errs []error
	result := scaleDownResult{}

	// An ephemeral runner that finished its job may have stopped the
	// container itself (or the container died); the in-container service
	// steps cannot run against a stopped instance, and the registration is
	// gone with it. Skip straight to container cleanup in that case.
	status, statusErr := r.runtime.GetContainerStatus(ctx, name)
	running := statusErr == nil && status == domain.StatusRunning
	if statusErr != nil {
		r.log.Warn("container status check failed; assuming running", "container", name, "error", statusErr)
		running = true
	}

	if running {
		// Stop and uninstall the service before config.sh removes the registration.
		// A container whose provisioning never completed (materializing copy,
		// failed config.sh) has no svc.sh at all: skip the service steps and
		// let the deregistration + container cleanup finish the teardown.
		serviceStopped := true
		if _, err := r.runtime.ExecCommand(ctx, name, []string{"bash", "-c", "cd " + runnerInstallDir + " 2>/dev/null && [ -f ./svc.sh ]"}); err != nil {
			r.log.Info("runner service not installed; skipping service teardown", "event_type", "scale_down", "action", "svc_skip", "container", name, "runner", name)
		} else if _, err := r.runtime.ExecCommand(ctx, name, []string{"bash", "-c", "cd " + runnerInstallDir + " && ./svc.sh stop"}); err != nil {
			serviceStopped = false
			errs = append(errs, fmt.Errorf("stop runner service: %w", err))
		}
		if serviceStopped {
			if _, err := r.runtime.ExecCommand(ctx, name, []string{"bash", "-c", "cd " + runnerInstallDir + " && ./svc.sh uninstall"}); err != nil {
				errs = append(errs, fmt.Errorf("uninstall runner service: %w", err))
			}
		}

		// Deregister via config.sh remove (best-effort).
		removeToken, err := r.getRemoveToken(ctx, pass)
		if err != nil {
			errs = append(errs, fmt.Errorf("get remove token: %w", err))
		} else if removeToken != "" {
			cmd := []string{"su", "-", "runner", "-c", fmt.Sprintf("cd %s && ./config.sh remove --token '%s'", runnerInstallDir, removeToken)}
			if _, err := r.runtime.ExecCommand(ctx, name, cmd); err != nil {
				errs = append(errs, fmt.Errorf("runner config remove: %w", err))
			}
		}
	} else {
		r.log.Info("container already stopped; skipping in-container cleanup", "event_type", "scale_down", "container", name)
	}

	// Belt-and-suspenders: delete via API.
	for _, runner := range runners {
		if runner.Name == name {
			if runner.Busy {
				r.log.Info("skipping API runner delete because runner is busy", "container", name, "id", runner.ID)
				break
			}
			if err := r.ci.DeleteRunner(ctx, runner.ID); err != nil {
				r.log.Warn("API runner delete failed", "container", name, "error", err)
			} else {
				r.log.Info("deleted runner from CI platform", "container", name, "id", runner.ID)
			}
			break
		}
	}

	// Stop and delete container. An already-stopped instance is a no-op, not
	// an error — the goal is a deleted container, not a stopped one.
	if running {
		if err := r.runtime.StopContainer(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("stop container: %w", err))
		}
	}
	if err := r.runtime.DeleteContainer(ctx, name); err != nil {
		errs = append(errs, fmt.Errorf("delete container: %w", err))
	} else {
		result.deleted = true
	}

	// Clean up state.
	if err := r.state.Delete(ctx, name); err != nil {
		errs = append(errs, fmt.Errorf("delete state: %w", err))
	}

	if len(errs) > 0 {
		r.log.Warn("scaled down with cleanup errors", "event_type", "scale_down", "action", "failed", "container", name, "runner", name, "error", errors.Join(errs...))
		result.err = fmt.Errorf("scale-down %s: %w", name, errors.Join(errs...))
		return result
	}
	r.log.Info("scaled down", "event_type", "scale_down", "action", "completed", "container", name, "runner", name)
	return result
}

// nextName finds the next available container name (e.g. gh-runner-2, -3, ...).
// The template and the configured protected names are reserved even when no
// container with that name exists yet: a fresh baseline clone named
// gh-runner-1 must never race an overflow clone onto the same name.
func (r *Reconciler) nextName(existing []domain.Container) string {
	used := make(map[string]bool, len(existing))
	for _, c := range existing {
		used[c.Name] = true
	}
	if r.cfg.Template != "" {
		used[r.cfg.Template] = true
	}
	for _, protected := range r.cfg.ProtectedContainers {
		used[protected] = true
	}

	for i := 1; ; i++ {
		name := fmt.Sprintf("%s-%d", r.cfg.Prefix, i)
		if !used[name] {
			return name
		}
	}
}

func (r *Reconciler) refreshContainerStatuses(ctx context.Context, containers []domain.Container) []domain.Container {
	refreshed := append([]domain.Container(nil), containers...)
	for i := range refreshed {
		status, err := r.refreshContainerStatus(ctx, &refreshed[i])
		if err != nil {
			refreshed[i].Status = domain.StatusUnknown
			r.log.Warn("failed to refresh container status", "container", refreshed[i].Name, "error", err)
			continue
		}
		refreshed[i].Status = status
	}
	return refreshed
}

func (r *Reconciler) refreshContainerStatus(ctx context.Context, container *domain.Container) (domain.ContainerStatus, error) {
	status, err := r.runtime.GetContainerStatus(ctx, container.Name)
	if err != nil {
		return domain.StatusUnknown, err
	}
	container.Status = status
	return status, nil
}

func filterRemovedContainers(containers []domain.Container, removed map[string]bool) []domain.Container {
	if len(removed) == 0 {
		return append([]domain.Container(nil), containers...)
	}

	filtered := make([]domain.Container, 0, len(containers)-len(removed))
	for _, container := range containers {
		if removed[container.Name] {
			continue
		}
		filtered = append(filtered, container)
	}
	return filtered
}

func isContainerNameConflict(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already exists") || strings.Contains(msg, "conflict")
}

// isInstanceNotFound reports whether a runtime lookup failed because the
// container does not exist (LXD returns 404-shaped errors here).
func isInstanceNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "does not exist")
}

// buildSnapshot computes aggregate runner statistics.
func buildSnapshot(runners []domain.Runner, prefix string) domain.RunnerSnapshot {
	snap := domain.RunnerSnapshot{
		Total:   len(runners),
		Runners: runners,
	}
	for _, r := range runners {
		if r.Busy {
			snap.Busy++
		}
		if r.Status == "online" {
			snap.Online++
		}
		if strings.HasPrefix(r.Name, prefix) {
			snap.Auto++
		}
	}
	snap.Idle = snap.Total - snap.Busy
	snap.Offline = snap.Total - snap.Online
	snap.Permanent = snap.Total - snap.Auto
	return snap
}

func findRunner(containerName string, runners []domain.Runner) (domain.Runner, bool) {
	for _, r := range runners {
		if r.Name == containerName {
			return r, true
		}
	}
	return domain.Runner{}, false
}

func (r *Reconciler) pendingAvailabilityGrace() time.Duration {
	if r.cfg.IdleTimeout > 0 && r.cfg.IdleTimeout < runnerAvailabilityGrace {
		return r.cfg.IdleTimeout
	}
	return runnerAvailabilityGrace
}

func pendingRunnerCapacity(status domain.ContainerStatus, runner domain.Runner, labels string, idleDur, grace time.Duration) bool {
	if status != domain.StatusRunning || runner.Busy || runner.Status == "online" {
		return false
	}
	if grace <= 0 || idleDur > grace {
		return false
	}
	return runnerHasLabels(runner, labelsSet(labels))
}

// AvailableRunnerCount returns the number of runners that are both online and idle.
func AvailableRunnerCount(runners []domain.Runner) int {
	count := 0
	for _, r := range runners {
		if r.Status == "online" && !r.Busy {
			count++
		}
	}
	return count
}

// AvailableRunnerCountForLabels returns online idle runners matching all configured labels.
func AvailableRunnerCountForLabels(runners []domain.Runner, labels string) int {
	required := labelsSet(labels)
	count := 0
	for _, r := range runners {
		if r.Status == "online" && !r.Busy && runnerHasLabels(r, required) {
			count++
		}
	}
	return count
}

func runnerHasLabels(runner domain.Runner, required map[string]struct{}) bool {
	if len(required) == 0 {
		return true
	}
	if len(runner.Labels) == 0 {
		return false
	}

	available := make(map[string]struct{}, len(runner.Labels))
	for _, label := range runner.Labels {
		label = strings.ToLower(strings.TrimSpace(label))
		if label != "" {
			available[label] = struct{}{}
		}
	}
	for label := range required {
		if _, ok := available[label]; !ok {
			return false
		}
	}
	return true
}

func labelsSet(labels string) map[string]struct{} {
	parts := strings.Split(labels, ",")
	result := make(map[string]struct{}, len(parts))
	for _, label := range parts {
		label = strings.ToLower(strings.TrimSpace(label))
		if label != "" {
			result[label] = struct{}{}
		}
	}
	return result
}

func (r *Reconciler) suspendRunnerInventoryCache() {
	type runnerInventoryCacheSuspender interface {
		SuspendRunnerInventoryCache()
	}
	if cache, ok := r.ci.(runnerInventoryCacheSuspender); ok {
		cache.SuspendRunnerInventoryCache()
	}
}

func (r *Reconciler) resumeRunnerInventoryCache() {
	type runnerInventoryCacheResumer interface {
		ResumeRunnerInventoryCache()
	}
	if cache, ok := r.ci.(runnerInventoryCacheResumer); ok {
		cache.ResumeRunnerInventoryCache()
	}
}

func (r *Reconciler) getRemoveToken(ctx context.Context, pass *reconcilePass) (string, error) {
	if pass == nil {
		return r.ci.GetRemoveToken(ctx)
	}
	if pass.removeTokenFetched {
		return pass.removeToken, nil
	}

	removeToken, err := r.ci.GetRemoveToken(ctx)
	if err != nil {
		return "", err
	}
	pass.removeToken = removeToken
	pass.removeTokenFetched = true
	return pass.removeToken, nil
}

func (r *Reconciler) cleanupFailedScaleUp(ctx context.Context, name string, attemptStop bool) error {
	var errs []error
	if attemptStop {
		if err := r.runtime.StopContainer(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("stop container: %w", err))
		}
	}
	if err := r.runtime.DeleteContainer(ctx, name); err != nil {
		errs = append(errs, fmt.Errorf("delete container: %w", err))
	}
	if len(errs) == 0 {
		return nil
	}
	return errors.Join(errs...)
}

func (r *Reconciler) scaleUpFailure(name, action string, err, cleanupErr error) error {
	combined := scaleUpFailure(action, err, cleanupErr)
	r.log.Error("scale-up stage failed", "event_type", "scale_up", "action", "failed", "container", name, "runner", name, "detail", action, "error", combined)
	return combined
}

func scaleUpFailure(action string, err, cleanupErr error) error {
	if cleanupErr == nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	return errors.Join(
		fmt.Errorf("%s: %w", action, err),
		fmt.Errorf("cleanup after %s: %w", action, cleanupErr),
	)
}
