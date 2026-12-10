package main

import (
	"slices"
	"testing"

	"github.com/Cordtus/gh-runner-scaler/internal/config"
	ghprovider "github.com/Cordtus/gh-runner-scaler/provider/github"
)

func TestDaemonMetricsTarget_UsesSingleTarget(t *testing.T) {
	classes := []config.RunnerClass{
		{ID: "cac-main", Org: "cac-group"},
		{ID: "cac-large", Org: "CAC-GROUP"},
	}

	if got := daemonMetricsTarget(classes); got != "cac-group" {
		t.Fatalf("daemonMetricsTarget = %q, want cac-group", got)
	}
}

func TestDaemonMetricsTarget_UsesNeutralLabelForMultipleTargets(t *testing.T) {
	classes := []config.RunnerClass{
		{ID: "cac", Org: "cac-group"},
		{ID: "personal", Repo: "Cordtus/gh-runner-scaler"},
	}

	if got := daemonMetricsTarget(classes); got != multiTargetMetricsLabel {
		t.Fatalf("daemonMetricsTarget = %q, want %q", got, multiTargetMetricsLabel)
	}
}

func TestGitHubTargetCacheKey_SeparatesOrgAndRepoScopes(t *testing.T) {
	orgClass := config.RunnerClass{Org: "Cordtus"}
	repoClass := config.RunnerClass{Repo: "Cordtus/gh-runner-scaler"}

	if got := githubTargetCacheKey(orgClass); got != "org:cordtus" {
		t.Fatalf("org cache key = %q, want org:cordtus", got)
	}
	if got := githubTargetCacheKey(repoClass); got != "repo:cordtus/gh-runner-scaler" {
		t.Fatalf("repo cache key = %q, want repo:cordtus/gh-runner-scaler", got)
	}
}

func TestWireCIProvider_UsesOrgOrRepoRegistrationURL(t *testing.T) {
	cfg := &config.Config{
		CI: config.CIConfig{
			Provider: "github",
			GitHub:   config.GitHubConfig{Token: "token"},
		},
	}
	providers := make(map[string]*ghprovider.Provider)

	orgCI, err := wireCIProvider(cfg, config.RunnerClass{Org: "cac-group", Prefix: "cac-auto"}, providers)
	if err != nil {
		t.Fatalf("wireCIProvider org target failed: %v", err)
	}
	if got := orgCI.RegistrationURL(); got != "https://github.com/cac-group" {
		t.Fatalf("org RegistrationURL = %q, want https://github.com/cac-group", got)
	}

	repoCI, err := wireCIProvider(cfg, config.RunnerClass{Repo: "Cordtus/gh-runner-scaler", Prefix: "personal-auto"}, providers)
	if err != nil {
		t.Fatalf("wireCIProvider repo target failed: %v", err)
	}
	if got := repoCI.RegistrationURL(); got != "https://github.com/Cordtus/gh-runner-scaler" {
		t.Fatalf("repo RegistrationURL = %q, want https://github.com/Cordtus/gh-runner-scaler", got)
	}

	if providers["org:cac-group"] == nil {
		t.Fatal("expected org target provider cached under org:cac-group")
	}
	if providers["repo:cordtus/gh-runner-scaler"] == nil {
		t.Fatal("expected repo target provider cached under repo:cordtus/gh-runner-scaler")
	}
}

// Every baseline is protected for every class, unconditionally: a class
// that merely declares a baseline_name (baseline = false) must still never
// count or tear down another target's permanent runner through a shared
// prefix.
func TestProtectedContainersFor_IncludesAllBaselines(t *testing.T) {
	cfg := &config.Config{}
	cfg.Scaler.ProtectedContainers = []string{"gh-runner"}
	owner := config.RunnerClass{ID: "chartlamp", Prefix: "gh-runner", Baseline: true, BaselineName: "gh-runner-1"}
	sibling := config.RunnerClass{ID: "cac-group", Prefix: "gh-runner"}
	allBaselines := []string{"gh-runner-1"}

	ownerProtected := protectedContainersFor(cfg, owner, allBaselines)
	if !slices.Contains(ownerProtected, "gh-runner-1") || !slices.Contains(ownerProtected, "gh-runner") {
		t.Fatalf("owner protected = %v, want gh-runner and gh-runner-1", ownerProtected)
	}
	siblingProtected := protectedContainersFor(cfg, sibling, allBaselines)
	if !slices.Contains(siblingProtected, "gh-runner-1") {
		t.Fatalf("sibling protected = %v, want the owner's baseline gh-runner-1", siblingProtected)
	}
}

// Classes sharing a prefix must share ONE state store (AGENTS.md:
// per-group state lives under <state>/runner-groups/<prefix>/) so busy
// stamps and provisioning state cross class boundaries. Regression lock
// for the shared-generic-pool design; per-class stores let a sibling
// class age out another target's runner (issue #25).
func TestWireGroupStates_SharesOneStorePerPrefix(t *testing.T) {
	cfg := &config.Config{
		State:         config.StateConfig{Provider: "filesystem", Filesystem: config.FilesystemState{Dir: t.TempDir()}},
		RunnerClasses: []config.RunnerClassConfig{{ID: "chartlamp", Org: "chartlamp", Prefix: "gh-runner"}},
	}
	classes := []config.RunnerClass{
		{ID: "chartlamp", Org: "chartlamp", Prefix: "gh-runner"},
		{ID: "cacminbot", Org: "cac-group", Prefix: "gh-runner"},
		{ID: "other", Org: "other", Prefix: "other-runner"},
	}

	stores, err := wireGroupStates(cfg, classes)
	if err != nil {
		t.Fatalf("wireGroupStates failed: %v", err)
	}

	if len(stores) != 2 {
		t.Fatalf("state stores = %d entries, want 2 (one per prefix)", len(stores))
	}
	shared, ok := stores["gh-runner"]
	if !ok {
		t.Fatal("no state store for the shared gh-runner prefix")
	}
	if stores["gh-runner"] != shared {
		t.Fatal("classes sharing the gh-runner prefix got separate state stores")
	}
	if _, ok := stores["other-runner"]; !ok {
		t.Fatal("no state store for the other-runner prefix")
	}
	if stores["other-runner"] == shared {
		t.Fatal("different prefixes must not share a state store")
	}
}
