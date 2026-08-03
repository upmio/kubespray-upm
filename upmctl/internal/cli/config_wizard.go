package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/upmio/kubespray-upm/upmctl/internal/app"
	"github.com/upmio/kubespray-upm/upmctl/internal/environmentconfig"
	"github.com/upmio/kubespray-upm/upmctl/internal/terminal"
)

// runInteractiveConfigInit is deliberately a small, deterministic wizard. It
// collects only declarative values, never reads process environment or the
// workspace, and hands the typed result to the same application publication
// boundary used by --non-interactive. A blank response accepts the displayed
// default; typing "cancel" at any prompt leaves the target untouched.
func (c *CLI) runInteractiveConfigInit(ctx context.Context, opts options, path string) int {
	humanTTY, err := c.openTTY()
	if err != nil {
		return c.writeError(opts, &app.Error{Code: "UPMCTL_INTERACTIVE_REQUIRED", Message: err.Error(), Remediation: "run config init from a local controlling terminal, or use --from SOURCE --non-interactive", ExitCode: 2})
	}
	defer humanTTY.Close()
	reader, ok := humanTTY.(terminal.ValueReader)
	if !ok {
		return c.writeError(opts, &app.Error{Code: "UPMCTL_INTERACTIVE_REQUIRED", Message: "the controlling terminal does not support typed wizard input", Remediation: "use a local terminal implementation or config init --from SOURCE --non-interactive", ExitCode: 2})
	}

	read := func(prompt, fallback string) (string, *app.Error) {
		value, err := reader.ReadValue(prompt)
		if err != nil {
			return "", wizardInputError(err)
		}
		if strings.EqualFold(strings.TrimSpace(value), "cancel") {
			return "", &app.Error{Code: "UPMCTL_INTERRUPTED", Message: "configuration wizard was cancelled", Remediation: "rerun config init interactively or use --from SOURCE --non-interactive", ExitCode: 6}
		}
		value = strings.TrimSpace(value)
		if value == "" {
			value = fallback
		}
		return value, nil
	}
	readRequired := func(prompt string) (string, *app.Error) {
		value, err := read(prompt, "")
		if err != nil {
			return "", err
		}
		if value == "" {
			return "", wizardConfigError("a value is required")
		}
		return value, nil
	}
	readInt := func(prompt string, fallback, minimum, maximum int) (int, *app.Error) {
		value, err := read(prompt, strconv.Itoa(fallback))
		if err != nil {
			return 0, err
		}
		parsed, parseErr := strconv.Atoi(value)
		if parseErr != nil || parsed < minimum || parsed > maximum {
			return 0, wizardConfigError(fmt.Sprintf("%s must be an integer between %d and %d", promptName(prompt), minimum, maximum))
		}
		return parsed, nil
	}
	readBool := func(prompt string, fallback bool) (bool, *app.Error) {
		defaultValue := "no"
		if fallback {
			defaultValue = "yes"
		}
		value, err := read(prompt+" (yes/no): ", defaultValue)
		if err != nil {
			return false, err
		}
		switch strings.ToLower(value) {
		case "yes", "y", "true", "1":
			return true, nil
		case "no", "n", "false", "0":
			return false, nil
		default:
			return false, wizardConfigError(fmt.Sprintf("%s must be yes or no", promptName(prompt)))
		}
	}
	readEnum := func(prompt string, fallback string, allowed ...string) (string, *app.Error) {
		value, err := read(prompt, fallback)
		if err != nil {
			return "", err
		}
		for _, candidate := range allowed {
			if value == candidate {
				return value, nil
			}
		}
		return "", wizardConfigError(fmt.Sprintf("%s must be one of %s", promptName(prompt), strings.Join(allowed, ", ")))
	}
	readList := func(prompt, fallback string) ([]string, *app.Error) {
		value, err := read(prompt, fallback)
		if err != nil {
			return nil, err
		}
		items := make([]string, 0, 3)
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item != "" {
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			return nil, wizardConfigError(fmt.Sprintf("%s must contain at least one value", promptName(prompt)))
		}
		return items, nil
	}

	environmentID, appErr := readRequired("Environment ID (env-...): ")
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	nodeCount, appErr := readInt("Node count [5]: ", 5, 3, 8)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	controlCPU, appErr := readInt("Control-plane CPU [4]: ", 4, 1, 64)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	controlMemory, appErr := readInt("Control-plane memory MiB [4096]: ", 4096, 2048, 262144)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	serviceCPU, appErr := readInt("UPM service-worker CPU [4]: ", 4, 1, 64)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	serviceMemory, appErr := readInt("UPM service-worker memory MiB [4096]: ", 4096, 2048, 262144)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	workerCPU, appErr := readInt("Worker CPU [6]: ", 6, 1, 64)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	workerMemory, appErr := readInt("Worker memory MiB [8192]: ", 8192, 2048, 262144)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}

	dataDisks, appErr := readBool("Enable data disks", false)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	diskCount, diskSize := 0, 0
	if dataDisks {
		diskCount, appErr = readInt("Data disks per worker [1]: ", 1, 1, 8)
		if appErr != nil {
			return c.writeError(opts, appErr)
		}
		diskSize, appErr = readInt("Data disk size GiB [100]: ", 100, 1, 16384)
		if appErr != nil {
			return c.writeError(opts, appErr)
		}
	}
	var diskSizeValue *int
	if dataDisks {
		diskSizeValue = &diskSize
	}

	networkMode, appErr := readEnum("Network mode (nat/bridge) [nat]: ", "nat", "nat", "bridge")
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	nodeAddressStart, appErr := readInt("Node address start [101]: ", 101, 2, 254)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	dnsServers, appErr := readList("DNS servers, comma separated [8.8.8.8]: ", "8.8.8.8")
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	var bridge *environmentconfig.Bridge
	if networkMode == "bridge" {
		bridge = &environmentconfig.Bridge{Name: "br0"}
		bridge.HostInterface, appErr = readRequired("Bridge host interface: ")
		if appErr != nil {
			return c.writeError(opts, appErr)
		}
		bridge.SubnetCIDR, appErr = readRequired("Bridge subnet CIDR: ")
		if appErr != nil {
			return c.writeError(opts, appErr)
		}
		bridge.Gateway, appErr = readRequired("Bridge gateway: ")
		if appErr != nil {
			return c.writeError(opts, appErr)
		}
	}

	cniName, appErr := readEnum("CNI (calico/cilium) [calico]: ", "calico", "calico", "cilium")
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	var cilium *environmentconfig.CiliumConfig
	if cniName == "cilium" {
		cilium = &environmentconfig.CiliumConfig{}
		cilium.KubeProxyReplacement, appErr = readBool("Enable Cilium kube-proxy replacement", true)
		if appErr != nil {
			return c.writeError(opts, appErr)
		}
		cilium.LoadBalancer.Enabled, appErr = readBool("Enable Cilium LoadBalancer IPAM", false)
		if appErr != nil {
			return c.writeError(opts, appErr)
		}
		if cilium.LoadBalancer.Enabled {
			poolName, err := readRequired("Cilium LoadBalancer pool name: ")
			if err != nil {
				return c.writeError(opts, err)
			}
			start, err := readRequired("Cilium LoadBalancer start IPv4: ")
			if err != nil {
				return c.writeError(opts, err)
			}
			stop, err := readRequired("Cilium LoadBalancer stop IPv4: ")
			if err != nil {
				return c.writeError(opts, err)
			}
			iface, err := readRequired("Cilium L2 announcement interface: ")
			if err != nil {
				return c.writeError(opts, err)
			}
			cilium.LoadBalancer.PoolName, cilium.LoadBalancer.Start, cilium.LoadBalancer.Stop, cilium.LoadBalancer.L2AnnouncementInterface = &poolName, &start, &stop, &iface
		}
	}
	kubernetesVersion, appErr := read("Kubernetes version [1.36.1]: ", "1.36.1")
	if appErr != nil {
		return c.writeError(opts, appErr)
	}

	config := environmentconfig.EnvironmentConfig{
		APIVersion: environmentconfig.APIVersion,
		Kind:       environmentconfig.Kind,
		Metadata:   environmentconfig.Metadata{EnvironmentID: environmentID},
		Spec: environmentconfig.Spec{
			Provider: "libvirt",
			Topology: environmentconfig.Topology{Prefix: "k8s", NodeCount: nodeCount, ControlPlaneCount: 1, EtcdCount: 1, UPMServiceWorkerCount: 1},
			Virtualization: environmentconfig.Virtualization{GuestOS: "rockylinux9", TimeZone: "Asia/Shanghai", Resources: environmentconfig.Resources{
				ControlPlane: environmentconfig.ResourceProfile{CPU: controlCPU, MemoryMiB: controlMemory}, UPMServiceWorker: environmentconfig.ResourceProfile{CPU: serviceCPU, MemoryMiB: serviceMemory}, Worker: environmentconfig.ResourceProfile{CPU: workerCPU, MemoryMiB: workerMemory},
			}, DataDisks: environmentconfig.DataDisks{Enabled: dataDisks, CountPerWorker: diskCount, SizeGiB: diskSizeValue}},
			Network:    environmentconfig.Network{Mode: networkMode, NodeAddressStart: nodeAddressStart, DNSServers: dnsServers, Bridge: bridge},
			Kubernetes: environmentconfig.Kubernetes{Version: kubernetesVersion, CNI: environmentconfig.CNI{Name: cniName, Cilium: cilium}},
		},
	}

	normalized, normalizeErr := environmentconfig.Normalize(config)
	if normalizeErr != nil {
		return c.writeError(opts, wizardConfigError("the collected values do not satisfy the EnvironmentConfig contract"))
	}
	summary := app.ConfigSummary{
		EnvironmentID: normalized.Metadata.EnvironmentID, NodeCount: normalized.Spec.Topology.NodeCount,
		NetworkMode: normalized.Spec.Network.Mode, CNI: normalized.Spec.Kubernetes.CNI.Name, KubernetesVersion: normalized.Spec.Kubernetes.Version,
	}
	// The Application Service owns the authoritative capacity arithmetic; this
	// preview is intentionally only a human-readable confirmation prompt.
	if value, err := reader.ReadValue(wizardSummary(path, summary) + "\n"); err != nil {
		return c.writeError(opts, wizardInputError(err))
	} else if strings.EqualFold(strings.TrimSpace(value), "cancel") {
		return c.writeError(opts, &app.Error{Code: "UPMCTL_INTERRUPTED", Message: "configuration wizard was cancelled", Remediation: "rerun config init interactively", ExitCode: 6})
	}
	challenge, err := c.challenge()
	if err != nil {
		return c.writeError(opts, humanInteractionError("generate configuration confirmation challenge", err))
	}
	confirmed, err := humanTTY.ConfirmChallenge("Publish this configuration to the exact target file?", challenge)
	if err != nil {
		return c.writeError(opts, humanInteractionError("confirm configuration publication", err))
	}
	if !confirmed {
		return c.writeError(opts, &app.Error{Code: "UPMCTL_CONFIG_NOT_CONFIRMED", Message: "configuration publication was not confirmed exactly", Remediation: "review the summary and rerun the wizard", ExitCode: 3})
	}
	result, appErr := c.service.PublishEnvironmentConfig(ctx, path, normalized)
	if appErr != nil {
		return c.writeError(opts, appErr)
	}
	return c.writeSuccess(opts, "ConfigInitResult", result, textConfigInitResult)
}

func wizardInputError(err error) *app.Error {
	return &app.Error{Code: "UPMCTL_INTERRUPTED", Message: "configuration wizard input was interrupted", Details: map[string]any{"cause": err.Error()}, Remediation: "rerun config init directly from a local controlling terminal", ExitCode: 6}
}

func wizardConfigError(message string) *app.Error {
	return &app.Error{Code: "UPMCTL_CONFIG_INVALID", Message: message, Remediation: "rerun the wizard with values accepted by the displayed contract, or use --from SOURCE --non-interactive", ExitCode: 3}
}

func promptName(prompt string) string {
	if index := strings.Index(prompt, "["); index >= 0 {
		prompt = prompt[:index]
	}
	return strings.TrimSpace(strings.TrimSuffix(prompt, ":"))
}

func wizardSummary(path string, summary app.ConfigSummary) string {
	return fmt.Sprintf("Configuration summary:\n  target: %s\n  environment: %s\n  nodes: %d\n  network: %s\n  CNI: %s\n  Kubernetes: %s\nThe wizard performs no host or cluster checks and will not run Vagrant/Kubespray.\n", path, summary.EnvironmentID, summary.NodeCount, summary.NetworkMode, summary.CNI, summary.KubernetesVersion)
}
