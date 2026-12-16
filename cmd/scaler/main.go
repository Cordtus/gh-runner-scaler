// Package main is the composition root for gh-runner-scaler.
// This is the ONLY file that imports concrete provider packages.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Cordtus/gh-runner-scaler/internal/config"
	"github.com/Cordtus/gh-runner-scaler/internal/daemon"
	"github.com/Cordtus/gh-runner-scaler/internal/domain"
	"github.com/Cordtus/gh-runner-scaler/internal/engine"
	"github.com/Cordtus/gh-runner-scaler/internal/iface"
	"github.com/Cordtus/gh-runner-scaler/internal/runnerobs"
	"github.com/Cordtus/gh-runner-scaler/provider/fsstate"
	ghprovider "github.com/Cordtus/gh-runner-scaler/provider/github"
	"github.com/Cordtus/gh-runner-scaler/provider/loki"
	lxdprovider "github.com/Cordtus/gh-runner-scaler/provider/lxd"
)

var version = "dev"

const multiTargetMetricsLabel = "multi-target"

func main() {
	if len(os.Args) < 2 {
		os.Args = append(os.Args, "daemon")
	}

	switch os.Args[1] {
	case "daemon":
		runDaemon(os.Args[2:])
	case "reconcile":
		runReconcile(os.Args[2:])
	case "version":
		fmt.Println("gh-runner-scaler", version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\nUsage: gh-runner-scaler [daemon|reconcile|version]\n", os.Args[1])
		os.Exit(1)
	}
}

func runDaemon(args []string) {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	configPath := fs.String("config", "config.toml", "path to TOML config file")
	fs.Parse(args)

	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	logStore, err := daemon.NewLogStore(cfg.State.Filesystem.Dir)
	if err != nil {
		log.Error("failed to initialize log store", "error", err)
		os.Exit(1)
	}
	log = slog.New(daemon.NewLogHandler(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}), logStore))

	groups, metrics, err := wireRunnerGroups(cfg, log)
	if err != nil {
		log.Error("failed to initialize providers", "error", err)
		os.Exit(1)
	}

	d := daemon.NewWithRunnerGroups(daemonConfigFrom(cfg), groups, metrics, logStore, log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := d.Run(ctx); err != nil {
		log.Error("daemon exited with error", "error", err)
		os.Exit(1)
	}
}

func runReconcile(args []string) {
	fs := flag.NewFlagSet("reconcile", flag.ExitOnError)
	configPath := fs.String("config", "config.toml", "path to TOML config file")
	fs.Parse(args)

	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	logStore, err := daemon.NewLogStore(cfg.State.Filesystem.Dir)
	if err != nil {
		log.Error("failed to initialize log store", "error", err)
		os.Exit(1)
	}
	log = slog.New(daemon.NewLogHandler(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}), logStore))

	groups, _, err := wireRunnerGroups(cfg, log)
	if err != nil {
		log.Error("failed to initialize providers", "error", err)
		os.Exit(1)
	}

	ctx := context.Background()
	for _, group := range groups {
		if err := group.Reconciler.ReconcileDemand(ctx, domain.CapacityDemand{}); err != nil {
			log.Error("reconcile failed", "runner_group", group.ID, "error", err)
			os.Exit(1)
		}
	}
}

func daemonConfigFrom(cfg *config.Config) daemon.Config {
	return daemon.Config{
		Prefix:                  cfg.Scaler.Prefix,
		PollInterval:            cfg.Scaler.PollInterval.Duration,
		QueueAuditInterval:      cfg.Scaler.QueueAuditInterval.Duration,
		WebhookEnabled:          cfg.Webhook.Enabled,
		WebhookPort:             cfg.Webhook.Port,
		WebhookDebounce:         cfg.Webhook.Debounce.Duration,
		LogsToken:               cfg.Webhook.LogsToken,
		MetricsEnabled:          cfg.Metrics.Enabled,
		MetricsInterval:         cfg.Metrics.Interval.Duration,
		CollectWorkflows:        cfg.Metrics.CollectWorkflows,
		CollectHost:             cfg.Metrics.CollectHost,
		CachePool:               cfg.Cache.Pool,
		StateDir:                cfg.State.Filesystem.Dir,
		DemandTTL:               cfg.Scaler.DemandTTL.Duration,
		DistributionVersionFile: cfg.RunnerDistribution.VersionFile,
		SyncRepos:               cfg.Webhook.SyncRepos,
	}
}

func wireRunnerGroups(cfg *config.Config, log *slog.Logger) ([]daemon.RunnerGroup, iface.MetricsBackend, error) {
	classes, err := cfg.RunnerClassConfigs()
	if err != nil {
		return nil, nil, err
	}

	// Shared-prefix classes form ONE generic pool; they also share one
	// state store so the busy stamp of a container is refreshed no matter
	// which class's reconcile sees it. Per-class stores would let a sibling
	// class age out another target's busy runner and tear it down mid-job.
	statesByPrefix, err := wireGroupStates(cfg, classes)
	if err != nil {
		return nil, nil, err
	}

	// Every class protects every baseline: a sibling reconciling the shared
	// prefix must never count another target's permanent runner as overflow.
	baselineNames := make([]string, 0, len(classes))
	for _, class := range classes {
		if class.Baseline && class.BaselineName != "" {
			baselineNames = append(baselineNames, class.BaselineName)
		}
	}

	groups := make([]daemon.RunnerGroup, 0, len(classes))
	githubProvidersByOrg := make(map[string]*ghprovider.Provider)
	for _, class := range classes {
		runtime, cache, err := wireRuntimeAndCache(cfg, class)
		if err != nil {
			return nil, nil, fmt.Errorf("runner class %s: %w", class.ID, err)
		}

		ci, err := wireCIProvider(cfg, class, githubProvidersByOrg)
		if err != nil {
			return nil, nil, fmt.Errorf("runner class %s: %w", class.ID, err)
		}

		state := statesByPrefix[class.Prefix]

		classMetrics := wireMetricsBackendForTarget(cfg, class.TargetName())
		var observability *runnerobs.Bootstrapper
		if cfg.RunnerObservability.Enabled {
			observability = &runnerobs.Bootstrapper{Executor: runtime, Config: runnerobs.Config{PushURL: cfg.RunnerObservability.PushURL, MaxRetries: cfg.RunnerObservability.MaxRetries}, HealthURL: cfg.RunnerObservability.HealthURL, GroupID: class.ID, Target: class.TargetName()}
		}
		// Central-pool ownership: the reconciler must never orphan-teardown
		// a container registered with a sibling class sharing the same
		// generic prefix. The hook queries every sibling CI provider's
		// runner list; a name known to any of them belongs to that class.
		// The closure captures `groups` by pointer-free copy of the slice
		// variable: groups are appended after each reconciler is built, so
		// the closure reads the finished slice at call time (declared
		// before the loop, assigned by the outer function).
		foreignRunners := func(ctx context.Context) (map[string]bool, error) {
			foreign := make(map[string]bool)
			for _, sibling := range groups {
				if sibling.ID == class.ID || sibling.Prefix != class.Prefix {
					continue
				}
				siblingRunners, err := sibling.CI.ListRunners(ctx)
				if err != nil {
					return nil, fmt.Errorf("sibling class %s: %w", sibling.ID, err)
				}
				for _, runner := range siblingRunners {
					foreign[runner.Name] = true
				}
			}
			return foreign, nil
		}
		reconciler := engine.NewReconciler(
			engine.ReconcilerConfig{
				Prefix:         class.Prefix,
				Baseline:       class.Baseline,
				BaselineName:   class.BaselineName,
				MaxAutoRunners: class.MaxAutoRunners,
				IdleTimeout:    class.IdleTimeout,
				Labels:         class.Labels,
				RunnerWorkDir:  class.RunnerWorkDir,
				CacheEnabled:   class.Cache.Enabled,
				CachePrune:     config.CachePrunePolicyFor(class.Cache),
				Template:       class.Template,
				// The baseline joins the protected set automatically: it is
				// never torn down, even when another class sharing the same
				// generic prefix reconciles the pool.
				ProtectedContainers: protectedContainersFor(cfg, class, baselineNames),
				ForeignRunners:      foreignRunners,
				Ephemeral:           class.Ephemeral,
				Observability:       observability,
			},
			runtime, cache, ci, state, log.With("runner_group", class.ID),
		)

		groups = append(groups, daemon.RunnerGroup{
			ID:           class.ID,
			Target:       class.TargetName(),
			RepoScoped:   class.RepoScoped(),
			Prefix:       class.Prefix,
			MatchLabels:  class.MatchLabels,
			BaselineName: class.BaselineName,
			CachePool:    class.Cache.Pool,
			Reconciler:   reconciler,
			CI:           ci,
			Runtime:      runtime,
			Metrics:      classMetrics,
		})
	}

	return groups, wireMetricsBackendForTarget(cfg, daemonMetricsTarget(classes)), nil
}

// protectedContainersFor merges the configured protected containers with the
// class's own baseline and every other class's baseline. Protected names are
// never counted as overflow and never torn down by any class that sees them
// through a shared prefix.
func protectedContainersFor(cfg *config.Config, class config.RunnerClass, allBaselines []string) []string {
	protected := append([]string(nil), cfg.Scaler.ProtectedContainers...)
	// Every baseline is protected for every class unconditionally: a class
	// that declared a baseline_name without enabling `baseline` must still
	// never count or tear down another class's permanent runner.
	return append(protected, allBaselines...)
}

func wireRuntimeAndCache(cfg *config.Config, class config.RunnerClass) (iface.ContainerRuntime, iface.CacheManager, error) {
	var runtime iface.ContainerRuntime
	switch cfg.Container.Provider {
	case "lxd":
		r, err := lxdprovider.New(
			cfg.Container.LXD.Socket,
			cfg.Container.LXD.Remote,
			cfg.Container.LXD.RemoteURL,
			cfg.Container.LXD.RemoteCert,
			cfg.Container.LXD.RemoteKey,
			class.Template,
			cfg.Container.LXD.Network,
			cfg.Container.LXD.IPv4Subnet,
		)
		if err != nil {
			return nil, nil, fmt.Errorf("lxd runtime: %w", err)
		}
		runtime = r
	default:
		return nil, nil, fmt.Errorf("unsupported container provider: %s", cfg.Container.Provider)
	}

	var cache iface.CacheManager
	if class.Cache.Enabled {
		switch cfg.Container.Provider {
		case "lxd":
			lxdRT, ok := runtime.(*lxdprovider.Runtime)
			if !ok {
				return nil, nil, fmt.Errorf("cache requires lxd runtime")
			}
			cache = lxdprovider.NewCacheManager(lxdRT, class.Cache.Pool, class.Cache.Volume, class.Cache.Symlinks)
		}
	}
	return runtime, cache, nil
}

func wireCIProvider(cfg *config.Config, class config.RunnerClass, githubProvidersByOrg map[string]*ghprovider.Provider) (iface.CIProvider, error) {
	switch cfg.CI.Provider {
	case "github":
		var p *ghprovider.Provider
		var err error
		if class.RepoScoped() {
			p, err = ghprovider.NewForRepo(cfg.CI.GitHub.Token, class.Repo, class.Prefix)
		} else {
			p = ghprovider.New(cfg.CI.GitHub.Token, class.Org, class.Prefix)
		}
		if err != nil {
			return nil, err
		}
		targetCacheKey := githubTargetCacheKey(class)
		if shared := githubProvidersByOrg[targetCacheKey]; shared != nil {
			p.ShareRunnerCacheWith(shared)
		} else {
			githubProvidersByOrg[targetCacheKey] = p
		}
		p.SetValidator(cfg.CI.GitHub.WebhookSecret)
		p.SetWorkflowRepoBatchSize(cfg.Metrics.WorkflowRepoBatchSize)
		return p, nil
	default:
		return nil, fmt.Errorf("unsupported CI provider: %s", cfg.CI.Provider)
	}
}

func githubTargetCacheKey(class config.RunnerClass) string {
	if class.RepoScoped() {
		return strings.ToLower("repo:" + class.Repo)
	}
	return strings.ToLower("org:" + class.Org)
}

func wireMetricsBackendForTarget(cfg *config.Config, target string) iface.MetricsBackend {
	if !cfg.Metrics.Enabled {
		return nil
	}
	return loki.New(
		cfg.Metrics.Loki.PushURL,
		cfg.Metrics.Loki.Username,
		cfg.Metrics.Loki.APIKey,
		target,
	)
}

func daemonMetricsTarget(classes []config.RunnerClass) string {
	if len(classes) == 0 {
		return ""
	}
	target := classes[0].TargetName()
	for _, class := range classes[1:] {
		if !strings.EqualFold(class.TargetName(), target) {
			return multiTargetMetricsLabel
		}
	}
	return target
}

// wireGroupStates creates one state store per runner-class prefix: classes
// sharing a prefix share ONE store so busy stamps and provisioning state
// cross class boundaries (per-class stores let a sibling age out another
// target's runner). With no [[runner_classes]] the legacy single pool keeps
// using the base state dir directly.
func wireGroupStates(cfg *config.Config, classes []config.RunnerClass) (map[string]iface.StateStore, error) {
	statesByPrefix := make(map[string]iface.StateStore, len(classes))
	legacyStateDir := len(cfg.RunnerClasses) == 0
	for _, class := range classes {
		if _, ok := statesByPrefix[class.Prefix]; ok {
			continue
		}
		dir := cfg.State.Filesystem.Dir
		if !legacyStateDir {
			dir = filepath.Join(dir, "runner-groups", class.Prefix)
		}
		state, err := wireState(cfg, dir)
		if err != nil {
			return nil, fmt.Errorf("runner class %s state: %w", class.ID, err)
		}
		statesByPrefix[class.Prefix] = state
	}
	return statesByPrefix, nil
}

func wireState(cfg *config.Config, stateDir string) (iface.StateStore, error) {
	switch cfg.State.Provider {
	case "filesystem":
		s, err := fsstate.New(stateDir)
		if err != nil {
			return nil, fmt.Errorf("filesystem state: %w", err)
		}
		return s, nil
	default:
		return nil, fmt.Errorf("unsupported state provider: %s", cfg.State.Provider)
	}
}
