package lxd

import (
	"testing"

	"github.com/Cordtus/gh-runner-scaler/internal/domain"
)

func TestExecExitCodeReadsCompletedCommandStatus(t *testing.T) {
	exitCode, ok := execExitCode(map[string]any{"return": float64(127)})
	if !ok {
		t.Fatal("command return code was not recognized")
	}
	if exitCode != 127 {
		t.Fatalf("exit code = %d, want 127", exitCode)
	}
}

func TestHostMetricsFromContainers_UsesProvidedSnapshot(t *testing.T) {
	runtime := &Runtime{}

	metrics, err := runtime.HostMetricsFromContainers("", []domain.Container{
		{Name: "auto-1", Status: domain.StatusRunning},
		{Name: "auto-2", Status: domain.StatusStopped},
		{Name: "auto-3", Status: domain.StatusUnknown},
	})
	if err != nil {
		t.Fatalf("HostMetricsFromContainers returned error: %v", err)
	}
	if metrics.ContainersRunning != 1 {
		t.Fatalf("ContainersRunning = %d, want 1", metrics.ContainersRunning)
	}
	if metrics.ContainersStopped != 1 {
		t.Fatalf("ContainersStopped = %d, want 1", metrics.ContainersStopped)
	}
}

// resolveStaticIPv4 decides the pinned address for a clone before the
// instance exists: unnumbered names and the gateway index (1) keep DHCP;
// any other trailing index must resolve inside the subnet or the clone is
// refused before CopyInstance can leave an orphan.
func TestResolveStaticIPv4(t *testing.T) {
	cases := []struct {
		subnet string
		name   string
		want   string
		err    bool
	}{
		{"192.168.99.0/24", "gh-runner-2", "192.168.99.2", false},
		{"192.168.99.0/24", "gh-runner-3", "192.168.99.3", false},
		{"192.168.99.0/24", "gh-runner-254", "192.168.99.254", false},
		{"192.168.99.0/24", "gh-runner-1", "", false}, // gateway index: DHCP
		{"192.168.99.0/24", "gh-runner", "", false},   // unnumbered: DHCP
		{"192.168.99.0/24", "gh-runner-template", "", false},
		{"192.168.99.0/24", "gh-runner-255", "", true}, // broadcast
		{"192.168.99.0/24", "gh-runner-256", "", true}, // outside subnet
		{"", "gh-runner-2", "", false},                 // feature off
	}
	for _, tc := range cases {
		got, err := resolveStaticIPv4(tc.subnet, tc.name)
		if tc.err {
			if err == nil {
				t.Errorf("resolveStaticIPv4(%q, %q) = %q, want error", tc.subnet, tc.name, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("resolveStaticIPv4(%q, %q) = %q, %v; want %q", tc.subnet, tc.name, got, err, tc.want)
		}
	}
}
