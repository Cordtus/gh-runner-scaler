// Package lxd implements iface.ContainerRuntime and iface.CacheManager
// via the LXD REST API using the canonical/lxd Go client.
package lxd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	lxdclient "github.com/canonical/lxd/client"
	"github.com/canonical/lxd/shared/api"

	"github.com/Cordtus/gh-runner-scaler/internal/domain"
)

// Runtime implements ContainerRuntime via the LXD API.
type Runtime struct {
	server   lxdclient.InstanceServer
	template string
	remote   string // stored for logging; the server connection already targets the remote
	network  string // managed network to attach runner NICs to; empty inherits template NIC
	ipv4     string // pool subnet for name-derived static clone addresses; empty = dynamic DHCP

	templateMACOnce   sync.Once
	cachedTemplateMAC string
}

// New connects to a local or remote LXD daemon and returns a Runtime.
//
// Connection priority:
//  1. If remoteURL is set, connect over HTTPS with TLS client certs.
//  2. If remote is set (e.g. "nodev2"), look up the address from the
//     standard LXD client config at ~/.config/lxc/config.yml.
//  3. Otherwise, connect to the local Unix socket.
//
// TLS certs are read from certPath/keyPath if provided, or from the
// standard LXD client config directory (~/.config/lxc/).
//
// ipv4Subnet is the pool subnet for static clone addresses. When set, a
// clone whose name ends in a number N gets the subnet address N (index 1,
// the bridge gateway, is never assigned). Empty keeps dynamic DHCP.
func New(socket, remote, remoteURL, certPath, keyPath, template, network, ipv4Subnet string) (*Runtime, error) {
	var server lxdclient.InstanceServer
	var err error

	switch {
	case remoteURL != "":
		// Explicit remote URL -- use TLS client certs.
		server, err = connectRemote(remoteURL, certPath, keyPath, serverCertPathForRemote(remote))
		if err != nil {
			return nil, fmt.Errorf("connecting to remote LXD at %s: %w", remoteURL, err)
		}

	case remote != "":
		// Named remote -- resolve from the LXD client config.
		addr, err := resolveRemoteAddr(remote)
		if err != nil {
			return nil, fmt.Errorf("resolving remote %q: %w", remote, err)
		}
		server, err = connectRemote(addr, certPath, keyPath, serverCertPathForRemote(remote))
		if err != nil {
			return nil, fmt.Errorf("connecting to remote %q at %s: %w", remote, addr, err)
		}

	default:
		// Local Unix socket.
		socketPath := socket
		if socketPath == "" {
			socketPath = "/var/snap/lxd/common/lxd/unix.socket"
		}
		server, err = lxdclient.ConnectLXDUnix(socketPath, nil)
		if err != nil {
			return nil, fmt.Errorf("connecting to local LXD at %s: %w", socketPath, err)
		}
	}

	return &Runtime{
		server:   server,
		template: template,
		remote:   remote,
		network:  network,
		ipv4:     ipv4Subnet,
	}, nil
}

// connectRemote connects to a remote LXD daemon over HTTPS using
// TLS client certs from explicit paths or the standard LXD config directory.
func connectRemote(addr, certPath, keyPath, serverCertPath string) (lxdclient.InstanceServer, error) {
	configDir := lxdConfigDir()
	if certPath == "" {
		certPath = filepath.Join(configDir, "client.crt")
	}
	if keyPath == "" {
		keyPath = filepath.Join(configDir, "client.key")
	}

	clientCert, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("reading client cert %s: %w", certPath, err)
	}
	clientKey, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("reading client key %s: %w", keyPath, err)
	}

	serverCert := ""
	if serverCertPath != "" {
		data, err := os.ReadFile(serverCertPath)
		switch {
		case err == nil:
			serverCert = string(data)
		case !os.IsNotExist(err):
			return nil, fmt.Errorf("reading server cert %s: %w", serverCertPath, err)
		}
	}

	return lxdclient.ConnectLXD(addr, &lxdclient.ConnectionArgs{
		TLSClientCert: string(clientCert),
		TLSClientKey:  string(clientKey),
		TLSServerCert: serverCert,
	})
}

func serverCertPathForRemote(remote string) string {
	if remote == "" {
		return ""
	}
	return filepath.Join(lxdConfigDir(), "servercerts", remote+".crt")
}

// resolveRemoteAddr looks up a named remote's address from the LXD client
// config file at ~/.config/lxc/config.yml. This is a minimal YAML parser
// that avoids pulling in a YAML dependency just for this lookup.
func resolveRemoteAddr(name string) (string, error) {
	configPath := filepath.Join(lxdConfigDir(), "config.yml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		return "", fmt.Errorf("reading LXD config %s: %w", configPath, err)
	}

	// Simple line-by-line parse: find "  <name>:" then next "    addr: <value>"
	lines := strings.Split(string(data), "\n")
	inRemote := false
	needle := "  " + name + ":"
	for _, line := range lines {
		if strings.TrimRight(line, " \t") == needle {
			inRemote = true
			continue
		}
		if inRemote {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "addr:") {
				addr := strings.TrimSpace(strings.TrimPrefix(trimmed, "addr:"))
				if addr == "" || addr == "unix://" {
					return "", fmt.Errorf("remote %q has no HTTPS address", name)
				}
				return addr, nil
			}
			// If we hit another remote definition, stop.
			if !strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "\t\t") && strings.TrimSpace(line) != "" {
				break
			}
		}
	}
	return "", fmt.Errorf("remote %q not found in %s", name, configPath)
}

// lxdConfigDir returns the standard LXD client config directory.
func lxdConfigDir() string {
	if dir := os.Getenv("LXD_CONF"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join("/root", ".config", "lxc")
	}
	return filepath.Join(home, ".config", "lxc")
}

// CloneFromTemplate creates a new container by copying the stopped template.
// On ZFS with the template on the same pool, this is a metadata-only clone (~0.4s).
func (r *Runtime) CloneFromTemplate(ctx context.Context, name string) error {
	// Resolve the pinned address BEFORE creating the instance: a refusal
	// (unusable index) must not leave an orphan clone behind.
	if _, err := resolveStaticIPv4(r.ipv4, name); err != nil {
		return fmt.Errorf("deriving static address for %s on %s: %w", name, r.ipv4, err)
	}

	source, _, err := r.server.GetInstance(r.template)
	if err != nil {
		return fmt.Errorf("getting template %s: %w", r.template, err)
	}

	req := lxdclient.InstanceCopyArgs{
		Name: name,
		// Mode "" lets LXD choose the transport: same-server copies use the
		// storage backend's snapshot clone (seconds), cross-server falls back
		// to migration. Forcing "pull" copied the whole template filesystem
		// byte-by-byte (~10 min for the toolchain image), blowing the 5m
		// clone bound and wedging every scale-up behind materializing-clone
		// retries (pool outage 2026-12-13/14).
	}

	op, err := r.server.CopyInstance(r.server, *source, &req)
	if err != nil {
		return fmt.Errorf("copying template to %s: %w", name, err)
	}

	// Bounded wait: a wedged LXD copy op must not hold the reconcile pass
	// indefinitely (observed 2026-12-10: the second same-pass clone sat in a
	// RUNNING "Creating instance" op for ~10 minutes and froze the whole
	// daemon loop — every other runtime op already bounds its wait). The
	// scale-up fails closed; the next pass retries the clone. RemoteOperation
	// has no cancellable wait, so Wait leaks a goroutine until the op truly
	// finishes — bounded by LXD resolving it.
	//
	// The bound must exceed the worst real copy time, not just the wedged
	// case: with pool9 clones taking ~10 minutes (2026-12-14 disk slowness),
	// a 5m bound converted every slow-but-alive copy into a materializing
	// clone whose adopt attempts then fought the still-running create op
	// ("Instance is busy running a \"create\" operation") for another 5-10
	// minutes. 15m lets the normal path finish in-pass.
	waitErr := make(chan error, 1)
	go func() { waitErr <- op.Wait() }()
	select {
	case err := <-waitErr:
		if err != nil {
			return fmt.Errorf("waiting for copy of %s: %w", name, err)
		}
	case <-time.After(15 * time.Minute):
		_ = op.CancelTarget()
		return fmt.Errorf("waiting for copy of %s: timed out after 15m", name)
	}

	// The copy completed after the bounded wait: apply the NIC fixes the
	// success path would have applied, so a later pass can start the
	// finished copy (issue #25 adoption path).
	return r.ensureCloneNIC(ctx, name)
}

// EnsureCloneNIC exposes the clone NIC fixes to the reconciler so a clone
// adopted before its provisioning ran (daemon restart mid-scale-up, finished
// LXD create op, no provisioning state) starts without the template's
// inherited volatile MAC. Idempotent; see ensureCloneNIC.
func (r *Runtime) EnsureCloneNIC(ctx context.Context, name string) error {
	return r.ensureCloneNIC(ctx, name)
}

// ensureCloneNIC applies the clone NIC fixes idempotently: clear volatile
// MAC entries inherited from the template, enforce the managed network on
// eth0, and pin a static address derived from the name's sequence number.
// It runs after every template copy and before every start, so a clone
// whose copy finished after the bounded wait expired (or whose
// provisioning never completed) can still boot.
func (r *Runtime) ensureCloneNIC(ctx context.Context, name string) error {
	inst, etag, err := r.server.GetInstance(name)
	if err != nil {
		return fmt.Errorf("getting instance %s: %w", name, err)
	}

	macCleared := false
	deviceChanged := false

	// Clear volatile MAC entries for all NICs -- but only the ones inherited
	// from the template. Without clearing, LXD refuses to start the clone
	// ("MAC address already defined on another NIC"). LXD generates and
	// persists a fresh MAC for the clone's own first boot; clearing that
	// one would churn the address on every subsequent start (the permanent
	// baseline restarts on repair), so it is kept.
	templateMAC := r.templateMAC()
	for key, value := range inst.Config {
		if strings.HasSuffix(key, ".hwaddr") && strings.HasPrefix(key, "volatile.") {
			if templateMAC == "" || value == templateMAC {
				delete(inst.Config, key)
				macCleared = true
			}
		}
	}

	// Also clear hwaddr from device config if present.
	for devName, dev := range inst.Devices {
		if _, ok := dev["hwaddr"]; ok {
			delete(dev, "hwaddr")
			inst.Devices[devName] = dev
			deviceChanged = true
		}
	}

	// MAC clears must land in their own config-only update. LXD validates a
	// combined instance update against the volatile MAC still recorded in
	// the copy's state, and that MAC equals the template's -- the copy and
	// the template share the bridge -- so the update is rejected with
	// "MAC address ... already defined on another NIC" before the clear can
	// take effect (pool outage 2026-12-13). Splitting the updates makes the
	// device update validate against a freshly generated MAC instead.
	if macCleared {
		if err := r.updateInstance(ctx, name, inst, etag, "clearing inherited volatile MAC"); err != nil {
			return err
		}
		// Re-fetch: the volatile key set changed server-side and the device
		// update below must build on the stored state.
		inst, etag, err = r.server.GetInstance(name)
		if err != nil {
			return fmt.Errorf("re-getting instance %s after MAC clear: %w", name, err)
		}
	}

	// Enforce the configured managed network on the clone's NIC so runners
	// stay on the isolated bridge even if the template device drifts.
	if r.network != "" {
		eth0, ok := inst.Devices["eth0"]
		if !ok {
			eth0 = map[string]string{"type": "nic", "nictype": "bridged", "name": "eth0"}
			inst.Devices["eth0"] = eth0
			deviceChanged = true
		}
		if eth0["parent"] != r.network {
			eth0["parent"] = r.network
			eth0["nictype"] = "bridged"
			inst.Devices["eth0"] = eth0
			deviceChanged = true
		}
	}

	// Pin a static address derived from the name's sequence number
	// (gh-runner-3 on 192.168.99.0/24 -> 192.168.99.3). Index 1 is the
	// bridge gateway on a managed LXD bridge, so a clone named gh-runner-1
	// keeps its dynamic DHCP lease; every other overflow clone gets its
	// static address from the sequence number.
	staticIPv4, err := resolveStaticIPv4(r.ipv4, name)
	if err != nil {
		return fmt.Errorf("deriving static address for %s on %s: %w", name, r.ipv4, err)
	}
	if staticIPv4 != "" {
		eth0, ok := inst.Devices["eth0"]
		if !ok {
			eth0 = map[string]string{"type": "nic", "nictype": "bridged", "name": "eth0"}
			inst.Devices["eth0"] = eth0
		}
		if eth0["ipv4.address"] != staticIPv4 {
			eth0["ipv4.address"] = staticIPv4
			inst.Devices["eth0"] = eth0
			deviceChanged = true
		}
	}

	if deviceChanged {
		updateOp, err := r.server.UpdateInstance(name, inst.Writable(), etag)
		if err != nil {
			return fmt.Errorf("updating NIC settings on %s: %w", name, err)
		}
		if err := updateOp.WaitContext(ctx); err != nil {
			return fmt.Errorf("applying NIC settings on %s (network, static address): %w", name, err)
		}
	}

	return nil
}

// updateInstance pushes inst.Writable() and waits for the operation.
func (r *Runtime) updateInstance(ctx context.Context, name string, inst *api.Instance, etag string, what string) error {
	updateOp, err := r.server.UpdateInstance(name, inst.Writable(), etag)
	if err != nil {
		return fmt.Errorf("updating %s (%s): %w", name, what, err)
	}
	if err := updateOp.WaitContext(ctx); err != nil {
		return fmt.Errorf("%s on %s: %w", what, name, err)
	}
	return nil
}

// templateMAC returns the template's volatile NIC MAC address, cached: a
// clone inherits exactly this value at copy time. An empty result (template
// unreachable or no volatile MAC) keeps the clear-unconditionally fallback.
func (r *Runtime) templateMAC() string {
	r.templateMACOnce.Do(func() {
		inst, _, err := r.server.GetInstance(r.template)
		if err != nil {
			return
		}
		for key, value := range inst.Config {
			if strings.HasSuffix(key, ".hwaddr") && strings.HasPrefix(key, "volatile.") && value != "" {
				r.cachedTemplateMAC = value
				return
			}
		}
	})
	return r.cachedTemplateMAC
}

// StartContainer boots a stopped container. Clone NIC fixes are re-applied
// first: a clone whose template copy finished after the bounded clone wait
// expired never got them, and a clone still carrying the template's MAC
// cannot boot while the template defines the same address.
func (r *Runtime) StartContainer(ctx context.Context, name string) error {
	if err := r.ensureCloneNIC(ctx, name); err != nil {
		return fmt.Errorf("preparing NICs on %s before start: %w", name, err)
	}
	reqState := api.InstanceStatePut{
		Action:  "start",
		Timeout: -1,
	}
	op, err := r.server.UpdateInstanceState(name, reqState, "")
	if err != nil {
		return fmt.Errorf("starting %s: %w", name, err)
	}
	return waitOperation(ctx, op)
}

// StopContainer force-stops a running container.
func (r *Runtime) StopContainer(ctx context.Context, name string) error {
	reqState := api.InstanceStatePut{
		Action:  "stop",
		Timeout: -1,
		Force:   true,
	}
	op, err := r.server.UpdateInstanceState(name, reqState, "")
	if err != nil {
		return fmt.Errorf("stopping %s: %w", name, err)
	}
	return waitOperation(ctx, op)
}

// DeleteContainer removes a container entirely.
func (r *Runtime) DeleteContainer(ctx context.Context, name string) error {
	op, err := r.server.DeleteInstance(name, false)
	if err != nil {
		return fmt.Errorf("deleting %s: %w", name, err)
	}
	return waitOperation(ctx, op)
}

// ExecCommand runs a command inside a running container, returning combined stdout/stderr.
func (r *Runtime) ExecCommand(ctx context.Context, name string, cmd []string) (string, error) {
	var stdout, stderr bytes.Buffer

	req := api.InstanceExecPost{
		Command:     cmd,
		WaitForWS:   true,
		Interactive: false,
	}

	args := lxdclient.InstanceExecArgs{
		Stdout: &stdout,
		Stderr: &stderr,
	}

	op, err := r.server.ExecInstance(name, req, &args)
	if err != nil {
		return "", fmt.Errorf("exec in %s: %w", name, err)
	}

	if err := waitOperation(ctx, op); err != nil {
		return "", fmt.Errorf("exec in %s failed: %w (stderr: %s)", name, err, stderr.String())
	}

	opAPI := op.Get()
	exitCode, ok := execExitCode(opAPI.Metadata)
	if !ok {
		return stdout.String(), fmt.Errorf("exec in %s did not report a command exit code (stderr: %s)", name, stderr.String())
	}
	if exitCode != 0 {
		return stdout.String(), fmt.Errorf("exec in %s returned exit code %d (stderr: %s)", name, exitCode, stderr.String())
	}

	return stdout.String(), nil
}

func execExitCode(metadata map[string]any) (int, bool) {
	value, ok := metadata["return"]
	if !ok {
		return 0, false
	}
	switch code := value.(type) {
	case float64:
		return int(code), true
	case int:
		return code, true
	case int64:
		return int(code), true
	default:
		return 0, false
	}
}

func waitOperation(ctx context.Context, op lxdclient.Operation) error {
	if ctx == nil {
		ctx = context.Background()
	}

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = op.Cancel()
		case <-done:
		}
	}()
	defer close(done)

	return op.WaitContext(ctx)
}

// WaitForReady polls until the check command succeeds or the timeout expires.
func (r *Runtime) WaitForReady(ctx context.Context, name string, check []string, timeout time.Duration) error {
	deadline := time.After(timeout)
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return fmt.Errorf("%s did not become ready within %s", name, timeout)
		case <-ticker.C:
			_, err := r.ExecCommand(ctx, name, check)
			if err == nil {
				return nil
			}
		}
	}
}

// ListContainers returns all containers whose names start with prefix.
func (r *Runtime) ListContainers(_ context.Context, prefix string) ([]domain.Container, error) {
	instances, err := r.server.GetInstances(lxdclient.GetInstancesArgs{InstanceType: api.InstanceTypeContainer})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}

	var result []domain.Container
	for _, inst := range instances {
		if !strings.HasPrefix(inst.Name, prefix) {
			continue
		}
		result = append(result, domain.Container{
			Name:   inst.Name,
			Status: mapStatus(inst.Status),
		})
	}
	return result, nil
}

// GetContainerStatus returns the current status of a single container.
func (r *Runtime) GetContainerStatus(_ context.Context, name string) (domain.ContainerStatus, error) {
	state, _, err := r.server.GetInstanceState(name)
	if err != nil {
		return domain.StatusUnknown, fmt.Errorf("getting status of %s: %w", name, err)
	}
	return mapStatus(state.Status), nil
}

// HostMetrics collects host-wide container counts and storage pool usage for metrics.
func (r *Runtime) HostMetrics(cachePool string) (domain.HostMetrics, error) {
	return r.hostMetrics(cachePool, nil)
}

// HostMetricsFromContainers collects host-wide metrics using a caller-provided container snapshot
// to avoid a second full instance listing when the caller already has one.
func (r *Runtime) HostMetricsFromContainers(cachePool string, containers []domain.Container) (domain.HostMetrics, error) {
	return r.hostMetrics(cachePool, containers)
}

func (r *Runtime) hostMetrics(cachePool string, containers []domain.Container) (domain.HostMetrics, error) {
	var m domain.HostMetrics
	if containers == nil {
		instances, err := r.server.GetInstances(lxdclient.GetInstancesArgs{InstanceType: api.InstanceTypeContainer})
		if err != nil {
			return domain.HostMetrics{}, fmt.Errorf("listing containers: %w", err)
		}
		containers = make([]domain.Container, 0, len(instances))
		for _, inst := range instances {
			containers = append(containers, domain.Container{
				Name:   inst.Name,
				Status: mapStatus(inst.Status),
			})
		}
	}

	for _, container := range containers {
		switch container.Status {
		case domain.StatusRunning:
			m.ContainersRunning++
		case domain.StatusStopped:
			m.ContainersStopped++
		}
	}

	if cachePool != "" {
		resources, err := r.server.GetStoragePoolResources(cachePool)
		if err == nil && resources.Space.Total > 0 {
			m.CachePoolUsedGB = float64(resources.Space.Used) / (1024 * 1024 * 1024)
			m.CachePoolTotalGB = float64(resources.Space.Total) / (1024 * 1024 * 1024)
			m.CachePoolPct = float64(resources.Space.Used) / float64(resources.Space.Total) * 100
		}
	}

	return m, nil
}

func mapStatus(s string) domain.ContainerStatus {
	switch strings.ToLower(s) {
	case "running":
		return domain.StatusRunning
	case "stopped":
		return domain.StatusStopped
	default:
		return domain.StatusUnknown
	}
}

// Ensure stdout/stderr satisfy io.Writer at compile time.
var _ io.Writer = (*bytes.Buffer)(nil)

// resolveStaticIPv4 decides the pinned address for a clone name before the
// instance is created: unnumbered names and gateway index 1 keep DHCP (empty
// result), any other trailing index must resolve inside the subnet.
func resolveStaticIPv4(subnet, name string) (string, error) {
	if subnet == "" {
		return "", nil
	}
	index, ok := domain.TrailingIndex(name)
	if !ok {
		return "", nil
	}
	if index == 1 {
		// Index 1 is the bridge gateway on a managed LXD bridge: the -1
		// container (the permanent baseline) keeps its dynamic DHCP lease.
		return "", nil
	}
	return domain.StaticIPv4(subnet, index)
}
