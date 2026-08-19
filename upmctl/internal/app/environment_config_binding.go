package app

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/environmentconfig"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
)

const environmentConfigRelativePath = ".upmctl/environment-config.json"

type environmentConfigBinding struct {
	Path   string
	Config environmentconfig.EnvironmentConfig
	Digest string
}

// environmentConfigPath is intentionally derived from the already-discovered
// workspace. Callers cannot redirect execution to an arbitrary configuration
// file or a path outside the managed workspace.
func environmentConfigPath(workspace string) string {
	return filepath.Join(workspace, filepath.FromSlash(environmentConfigRelativePath))
}

// loadEnvironmentConfigBinding reads the private typed configuration and
// checks it against the legacy config.rb values that still drive the upstream
// Vagrant/Kubespray workspace. The typed document is the product input; the
// Ruby file remains a compatibility witness and is never silently merged.
func loadEnvironmentConfigBinding(deployment upmcontext.Deployment) (environmentConfigBinding, *Error) {
	binding, appErr := loadTypedEnvironmentConfigBinding(deployment)
	if appErr != nil {
		return environmentConfigBinding{}, appErr
	}
	legacy := upmconfig.ParseFile(deployment.ConfigFile)
	if !legacy.Safe || !legacy.Valid || !legacy.Complete {
		return environmentConfigBinding{}, environmentConfigError("UPMCTL_CONFIG_INVALID", "legacy config.rb is not a safe complete compatibility witness", "repair config.rb before binding typed execution configuration", 3)
	}
	if reason := environmentConfigCompatibilityFinding(binding.Config, legacy.Config); reason != "" {
		return environmentConfigBinding{}, environmentConfigError("UPMCTL_ENVIRONMENT_CONFIG_MISMATCH", reason, "make typed EnvironmentConfig and config.rb describe the same fixed workspace, then generate a new Plan", 3)
	}
	return binding, nil
}

// loadTypedEnvironmentConfigBinding reads only the private typed document and
// its environment identity. Topology-changing workflows use this narrow
// boundary immediately after config.rb has been changed, before the typed
// nodeCount is synchronized; the full compatibility witness is restored at
// the next observation boundary.
func loadTypedEnvironmentConfigBinding(deployment upmcontext.Deployment) (environmentConfigBinding, *Error) {
	if deployment.Workspace == "" {
		return environmentConfigBinding{}, environmentConfigError("UPMCTL_ENVIRONMENT_CONFIG_REQUIRED", "a managed workspace is required before the typed configuration can be bound", "adopt the intended workspace and publish .upmctl/environment-config.json", 3)
	}
	path := environmentConfigPath(deployment.Workspace)
	// The safe file boundary deliberately collapses all filesystem failures
	// into ErrSourceUnsafe so it never leaks platform paths.  Classify the
	// ordinary "not published yet" case before loading so operators get a
	// remediation that creates the typed document rather than a misleading
	// permissions/symlink diagnosis.  A missing parent or any other stat
	// failure remains unsafe and is handled by LoadSource below.
	if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
		return environmentConfigBinding{}, environmentConfigError("UPMCTL_ENVIRONMENT_CONFIG_REQUIRED", "the managed workspace has no typed EnvironmentConfig", "publish a validated EnvironmentConfig at .upmctl/environment-config.json, then generate a new Plan", 3)
	}
	config, err := environmentconfig.LoadSource(path)
	if err != nil {
		if environmentconfig.FailureOf(err) != nil {
			return environmentConfigBinding{}, environmentConfigError("UPMCTL_ENVIRONMENT_CONFIG_UNSAFE", "the typed EnvironmentConfig file is not a stable private regular file", "repair the .upmctl/environment-config.json path and permissions, then validate it", 3)
		}
		return environmentConfigBinding{}, environmentConfigError("UPMCTL_ENVIRONMENT_CONFIG_INVALID", "the typed EnvironmentConfig cannot be decoded or validated", "repair the typed configuration and run config validate --file before planning", 3)
	}
	if config.Metadata.EnvironmentID != deployment.EnvironmentID {
		return environmentConfigBinding{}, environmentConfigError("UPMCTL_ENVIRONMENT_CONFIG_MISMATCH", "typed EnvironmentConfig environmentId does not match Managed Environment identity", "use the same environmentId as .upmctl/state.json and generate a new Plan", 3)
	}
	digest, err := config.Digest()
	if err != nil {
		return environmentConfigBinding{}, environmentConfigError("UPMCTL_ENVIRONMENT_CONFIG_INVALID", "typed EnvironmentConfig digest could not be computed", "run config validate --file on the private typed configuration", 3)
	}
	return environmentConfigBinding{Path: path, Config: config, Digest: digest}, nil
}

func environmentConfigError(code, message, remediation string, exitCode int) *Error {
	return &Error{Code: code, Message: message, Remediation: remediation, ExitCode: exitCode}
}

// bindPlanEnvironmentConfig seals a freshly constructed Plan with the typed
// configuration digest and re-derives its immutable Plan ID. It must run
// before the Plan is saved or exposed to Approval.
func bindPlanEnvironmentConfig(deployment upmcontext.Deployment, plan *upmplan.Plan) *Error {
	if plan == nil {
		return environmentConfigError("UPMCTL_PLAN_FAILED", "cannot bind typed configuration to a nil Plan", "generate a new Plan", 70)
	}
	binding, appErr := loadEnvironmentConfigBinding(deployment)
	if appErr != nil {
		return appErr
	}
	plan.Basis.EnvironmentConfigDigest = binding.Digest
	digest, err := plan.ExpectedDigest()
	if err != nil {
		return environmentConfigError("UPMCTL_PLAN_FAILED", "typed configuration could not be bound to Plan digest", "generate the Plan again and preserve the private configuration for support", 70)
	}
	plan.PlanDigest = digest
	plan.PlanID, err = plan.ExpectedID()
	if err != nil {
		return environmentConfigError("UPMCTL_PLAN_FAILED", "typed configuration could not be bound to Plan identity", "generate the Plan again", 70)
	}
	if err := upmplan.Validate(*plan); err != nil {
		return environmentConfigError("UPMCTL_PLAN_FAILED", "Plan failed validation after typed configuration binding", "discard the candidate Plan and generate it again", 70)
	}
	return nil
}

// validatePlanEnvironmentConfig re-reads and revalidates the typed file at a
// mutation boundary. An empty digest is deliberately rejected so historical
// plans cannot enter a new Apply path without an immutable typed binding.
func validatePlanEnvironmentConfig(deployment upmcontext.Deployment, plan upmplan.Plan) *Error {
	if plan.Basis.EnvironmentConfigDigest == "" {
		return environmentConfigError("UPMCTL_ENVIRONMENT_CONFIG_REQUIRED", "the Plan has no typed EnvironmentConfig digest binding", "generate a new Plan after publishing .upmctl/environment-config.json", 3)
	}
	binding, appErr := loadEnvironmentConfigBinding(deployment)
	if appErr != nil {
		return appErr
	}
	if binding.Digest != plan.Basis.EnvironmentConfigDigest {
		return environmentConfigError("UPMCTL_ENVIRONMENT_CONFIG_DRIFT", "typed EnvironmentConfig changed after Plan generation", "inspect the typed configuration and generate a new Plan", 3)
	}
	return nil
}

// syncEnvironmentConfigNodeCount applies the one topology mutation that the
// fixed node.add/node.remove workflows are allowed to make to the typed
// document. Every other field remains byte-for-byte semantically bound to the
// Plan's pre-mutation digest. The replacement is guarded by the old digest and
// is published before the workflow's next observation boundary.
func syncEnvironmentConfigNodeCount(deployment upmcontext.Deployment, candidate upmplan.Plan, nextCount int) (string, error) {
	prepared, err := prepareEnvironmentConfigNodeCount(deployment, candidate, nextCount)
	if err != nil {
		return "", err
	}
	return environmentconfig.ReplaceCanonical(prepared.Path, candidate.Basis.EnvironmentConfigDigest, prepared.Config)
}

type preparedEnvironmentConfigNodeCount struct {
	Path   string
	Config environmentconfig.EnvironmentConfig
	File   environmentconfig.PreparedReplacement
}

func prepareEnvironmentConfigNodeCount(deployment upmcontext.Deployment, candidate upmplan.Plan, nextCount int) (preparedEnvironmentConfigNodeCount, error) {
	if nextCount < 3 || nextCount > 8 {
		return preparedEnvironmentConfigNodeCount{}, fmt.Errorf("typed topology nodeCount %d is outside the supported range", nextCount)
	}
	binding, appErr := loadTypedEnvironmentConfigBinding(deployment)
	if appErr != nil {
		return preparedEnvironmentConfigNodeCount{}, errors.New(appErr.Message)
	}
	if candidate.Basis.EnvironmentConfigDigest == "" || binding.Digest != candidate.Basis.EnvironmentConfigDigest {
		return preparedEnvironmentConfigNodeCount{}, fmt.Errorf("typed EnvironmentConfig changed since Plan admission")
	}
	updated := binding.Config
	updated.Spec.Topology.NodeCount = nextCount
	normalized, err := environmentconfig.Normalize(updated)
	if err != nil {
		return preparedEnvironmentConfigNodeCount{}, fmt.Errorf("updated typed topology is invalid: %w", err)
	}
	file, err := environmentconfig.PrepareCanonicalReplacement(binding.Path, binding.Digest, normalized)
	if err != nil {
		return preparedEnvironmentConfigNodeCount{}, err
	}
	return preparedEnvironmentConfigNodeCount{Path: binding.Path, Config: normalized, File: file}, nil
}

// environmentConfigFromLegacy is used by tests and migration tooling to
// create an explicit typed document. It is intentionally not called by
// adoption or execution: a compatibility conversion must be reviewed and
// published as a separate immutable file by an administrator.
func environmentConfigFromLegacy(environmentID string, legacy upmconfig.Config) (environmentconfig.EnvironmentConfig, error) {
	if legacy.Network.Mode != "nat" && legacy.Network.Mode != "bridge" {
		return environmentconfig.EnvironmentConfig{}, fmt.Errorf("unsupported legacy network mode")
	}
	dataDisks := environmentconfig.DataDisks{Enabled: legacy.Storage.Enabled, CountPerWorker: legacy.Storage.DisksPerNode, CreateVolumeGroup: legacy.Storage.CreateVG}
	if legacy.Storage.Enabled {
		size, ok := legacyDiskSizeGiB(legacy.Storage.DiskSize)
		if !ok {
			return environmentconfig.EnvironmentConfig{}, fmt.Errorf("unsupported legacy disk size")
		}
		dataDisks.SizeGiB = &size
		volumeGroup := legacy.Storage.VolumeGroup
		dataDisks.VolumeGroup = &volumeGroup
	}
	features := &environmentconfig.Features{CertManager: legacy.CertManagerEnabled, LocalPathProvisioner: legacy.LocalPathEnabled}
	result := environmentconfig.EnvironmentConfig{
		APIVersion: environmentconfig.APIVersion,
		Kind:       environmentconfig.Kind,
		Metadata:   environmentconfig.Metadata{EnvironmentID: environmentID},
		Spec: environmentconfig.Spec{
			Provider: "libvirt",
			Topology: environmentconfig.Topology{Prefix: legacy.Prefix, NodeCount: legacy.NodeCount, ControlPlaneCount: legacy.ControlPlaneCount, EtcdCount: legacy.EtcdCount, UPMServiceWorkerCount: legacy.UPMCount},
			Virtualization: environmentconfig.Virtualization{
				GuestOS: legacy.GuestOS, TimeZone: legacy.TimeZone,
				Resources: environmentconfig.Resources{
					ControlPlane:     environmentconfig.ResourceProfile{CPU: legacy.Resources.ControlPlaneCPU, MemoryMiB: legacy.Resources.ControlPlaneMiB},
					UPMServiceWorker: environmentconfig.ResourceProfile{CPU: legacy.Resources.UPMCPU, MemoryMiB: legacy.Resources.UPMMemoryMiB},
					Worker:           environmentconfig.ResourceProfile{CPU: legacy.Resources.WorkerCPU, MemoryMiB: legacy.Resources.WorkerMemoryMiB},
				},
				DataDisks: dataDisks,
			},
			Network:    networkFromLegacy(legacy.Network),
			Kubernetes: environmentconfig.Kubernetes{Version: legacy.KubernetesVersion, CNI: cniFromLegacy(legacy), Features: features},
		},
	}
	if legacy.ProxyConfigured {
		// The legacy parser intentionally redacts proxy values. A conversion
		// cannot safely invent secret references; require an administrator to
		// publish the typed proxy refs explicitly instead.
		return environmentconfig.EnvironmentConfig{}, fmt.Errorf("legacy proxy settings require explicit typed secret references")
	}
	return environmentconfig.Normalize(result)
}

func networkFromLegacy(network upmconfig.Network) environmentconfig.Network {
	result := environmentconfig.Network{Mode: network.Mode, NodeAddressStart: network.SubnetSplit4 + 1, DNSServers: []string{network.DNS}}
	if network.Mode == "bridge" {
		result.Bridge = &environmentconfig.Bridge{Name: network.BridgeNIC, HostInterface: network.BridgeHostInterface, SubnetCIDR: legacyCIDR(network.SubnetPrefix, network.Netmask), Gateway: network.Gateway}
	}
	return result
}

func cniFromLegacy(legacy upmconfig.Config) environmentconfig.CNI {
	if legacy.NetworkPlugin != "cilium" {
		return environmentconfig.CNI{Name: legacy.NetworkPlugin}
	}
	loadBalancer := environmentconfig.CiliumLoadBalancer{Enabled: legacy.Cilium.LoadBalancerEnabled}
	if legacy.Cilium.LoadBalancerEnabled {
		pool, start, stop, iface := legacy.Cilium.PoolName, legacy.Cilium.Start, legacy.Cilium.Stop, legacy.Cilium.L2Interface
		loadBalancer.PoolName, loadBalancer.Start, loadBalancer.Stop, loadBalancer.L2AnnouncementInterface = &pool, &start, &stop, &iface
	}
	return environmentconfig.CNI{Name: "cilium", Cilium: &environmentconfig.CiliumConfig{KubeProxyReplacement: legacy.Cilium.KubeProxyReplacement, LoadBalancer: loadBalancer}}
}

func legacyCIDR(prefix, netmask string) string {
	ip := net.ParseIP(prefix + ".0").To4()
	maskIP := net.ParseIP(netmask).To4()
	if ip == nil || maskIP == nil {
		return ""
	}
	ones, bits := net.IPMask(maskIP).Size()
	if bits != 32 || ones == 0 {
		return ""
	}
	// config.rb stores the first host address (for example 192.168.25)
	// rather than the canonical network address.  Normalize it through the
	// mask before comparing with the typed EnvironmentConfig; otherwise a
	// valid 192.168.16.0/20 bridge is incorrectly rejected as 192.168.25.0/20.
	mask := net.CIDRMask(ones, bits)
	return ip.Mask(mask).String() + "/" + strconv.Itoa(ones)
}

func legacyDiskSizeGiB(value string) (int, bool) {
	value = strings.TrimSpace(value)
	if len(value) < 2 {
		return 0, false
	}
	suffix := value[len(value)-1]
	amount, err := strconv.Atoi(value[:len(value)-1])
	if err != nil || amount < 1 {
		return 0, false
	}
	switch suffix {
	case 'G':
		return amount, true
	case 'T':
		return amount * 1024, true
	default:
		return 0, false
	}
}

func environmentConfigCompatibilityFinding(value environmentconfig.EnvironmentConfig, legacy upmconfig.Config) string {
	if value.Spec.Provider != "libvirt" || value.Spec.Topology.Prefix != legacy.Prefix || value.Spec.Topology.NodeCount != legacy.NodeCount || value.Spec.Topology.ControlPlaneCount != legacy.ControlPlaneCount || value.Spec.Topology.EtcdCount != legacy.EtcdCount || value.Spec.Topology.UPMServiceWorkerCount != legacy.UPMCount {
		return "typed topology or provider does not match config.rb"
	}
	resources := value.Spec.Virtualization.Resources
	if value.Spec.Virtualization.GuestOS != legacy.GuestOS || value.Spec.Virtualization.TimeZone != legacy.TimeZone || resources.Worker.CPU != legacy.Resources.WorkerCPU || resources.Worker.MemoryMiB != legacy.Resources.WorkerMemoryMiB || resources.ControlPlane.CPU != legacy.Resources.ControlPlaneCPU || resources.ControlPlane.MemoryMiB != legacy.Resources.ControlPlaneMiB || resources.UPMServiceWorker.CPU != legacy.Resources.UPMCPU || resources.UPMServiceWorker.MemoryMiB != legacy.Resources.UPMMemoryMiB {
		return "typed virtualization resources do not match config.rb"
	}
	if value.Spec.Network.Mode != legacy.Network.Mode || value.Spec.Network.NodeAddressStart != legacy.Network.SubnetSplit4+1 || len(value.Spec.Network.DNSServers) != 1 || value.Spec.Network.DNSServers[0] != legacy.Network.DNS {
		return "typed network settings do not match config.rb"
	}
	if legacy.Network.Mode == "bridge" {
		bridge := value.Spec.Network.Bridge
		if bridge == nil || bridge.Name != legacy.Network.BridgeNIC || bridge.HostInterface != legacy.Network.BridgeHostInterface || bridge.SubnetCIDR != legacyCIDR(legacy.Network.SubnetPrefix, legacy.Network.Netmask) || bridge.Gateway != legacy.Network.Gateway {
			return "typed bridge settings do not match config.rb"
		}
	}
	if legacy.Network.Mode == "nat" && value.Spec.Network.Bridge != nil {
		return "typed NAT configuration must not contain bridge settings"
	}
	if value.Spec.Kubernetes.Version != legacy.KubernetesVersion || value.Spec.Kubernetes.CNI.Name != legacy.NetworkPlugin || value.Spec.Kubernetes.Features == nil || value.Spec.Kubernetes.Features.CertManager != legacy.CertManagerEnabled || value.Spec.Kubernetes.Features.LocalPathProvisioner != legacy.LocalPathEnabled {
		return "typed Kubernetes settings do not match config.rb"
	}
	if legacy.NetworkPlugin == "cilium" {
		cilium := value.Spec.Kubernetes.CNI.Cilium
		if cilium == nil || cilium.KubeProxyReplacement != legacy.Cilium.KubeProxyReplacement || cilium.LoadBalancer.Enabled != legacy.Cilium.LoadBalancerEnabled {
			return "typed Cilium settings do not match config.rb"
		}
		if legacy.Cilium.LoadBalancerEnabled {
			lb := cilium.LoadBalancer
			if lb.PoolName == nil || lb.Start == nil || lb.Stop == nil || lb.L2AnnouncementInterface == nil || *lb.PoolName != legacy.Cilium.PoolName || *lb.Start != legacy.Cilium.Start || *lb.Stop != legacy.Cilium.Stop || *lb.L2AnnouncementInterface != legacy.Cilium.L2Interface {
				return "typed Cilium LoadBalancer settings do not match config.rb"
			}
		}
	}
	legacyDisks, typedDisks := legacy.Storage, value.Spec.Virtualization.DataDisks
	if typedDisks.Enabled != legacyDisks.Enabled || typedDisks.CountPerWorker != legacyDisks.DisksPerNode || typedDisks.CreateVolumeGroup != legacyDisks.CreateVG {
		return "typed data-disk settings do not match config.rb"
	}
	if legacyDisks.Enabled {
		want, ok := legacyDiskSizeGiB(legacyDisks.DiskSize)
		if !ok || typedDisks.SizeGiB == nil || *typedDisks.SizeGiB != want || typedDisks.VolumeGroup == nil || *typedDisks.VolumeGroup != legacyDisks.VolumeGroup {
			return "typed data-disk size or volume-group settings do not match config.rb"
		}
	}
	if legacy.ProxyConfigured != (value.Spec.Proxy != nil) {
		return "legacy proxy presence does not match typed proxy references"
	}
	return ""
}
