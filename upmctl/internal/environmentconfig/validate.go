package environmentconfig

import (
	"net/netip"
	pathpkg "path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var (
	environmentIDPattern = regexp.MustCompile(`^env-[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	timeZonePattern      = regexp.MustCompile(`^[A-Za-z0-9_+.-]+(?:/[A-Za-z0-9_+.-]+)+$`)
	volumeGroupPattern   = regexp.MustCompile(`^[A-Za-z0-9_+][A-Za-z0-9_.+-]{0,126}$`)
	interfacePattern     = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,15}$`)
	poolNamePattern      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,61}[a-z0-9])?$`)
	secretKeyPattern     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,127}$`)
)

// Normalize materializes defaults that are public in the v1alpha1 schema and
// validates the resulting typed object. It is useful to callers constructing a
// typed config directly. DecodeJSON additionally validates JSON field
// presence, unknown fields, duplicate keys, and trailing data.
func Normalize(value EnvironmentConfig) (EnvironmentConfig, error) {
	result := value
	applyDefaults(&result)
	if err := newValidationError(semanticFindings(result)); err != nil {
		return EnvironmentConfig{}, err
	}
	return result, nil
}

// Validate validates a typed configuration after applying the same public
// defaults used by DecodeJSON and DecodeYAML. It cannot establish whether a
// serialized field was absent; callers accepting untrusted serialized input
// must use Decode, DecodeJSON, or DecodeYAML.
func Validate(value EnvironmentConfig) error {
	_, err := Normalize(value)
	return err
}

func applyDefaults(value *EnvironmentConfig) {
	if value.Spec.Topology.NodeCount == 0 {
		value.Spec.Topology.NodeCount = DefaultNodeCount
	}
	if value.Spec.Network.NodeAddressStart == 0 {
		value.Spec.Network.NodeAddressStart = DefaultNodeAddressStart
	}
	if value.Spec.Kubernetes.Features == nil {
		value.Spec.Kubernetes.Features = &Features{
			CertManager:          true,
			LocalPathProvisioner: false,
		}
	}
}

func semanticFindings(config EnvironmentConfig) []Finding {
	findings := make([]Finding, 0)
	if config.APIVersion != APIVersion {
		addFinding(&findings, "CONST", "/apiVersion", "apiVersion must be upmctl.upm.io/v1alpha1")
	}
	if config.Kind != Kind {
		addFinding(&findings, "CONST", "/kind", "kind must be EnvironmentConfig")
	}
	if !environmentIDPattern.MatchString(config.Metadata.EnvironmentID) {
		addFinding(&findings, "PATTERN", "/metadata/environmentId", "environmentId must use the env- lowercase DNS-label form")
	}
	if config.Spec.Provider != "libvirt" {
		addFinding(&findings, "CONST", "/spec/provider", "provider must be libvirt")
	}
	validateTopology(&findings, config.Spec.Topology)
	validateVirtualization(&findings, config.Spec.Virtualization)
	validateNetwork(&findings, config.Spec.Network, config.Spec.Topology.NodeCount)
	validateKubernetes(&findings, config.Spec.Kubernetes)
	validateProxy(&findings, config.Spec.Proxy)
	return findings
}

func validateTopology(findings *[]Finding, topology Topology) {
	if topology.Prefix != "k8s" {
		addFinding(findings, "CONST", "/spec/topology/prefix", "topology prefix must be k8s")
	}
	if topology.NodeCount < 3 || topology.NodeCount > 8 {
		addFinding(findings, "RANGE", "/spec/topology/nodeCount", "nodeCount must be between 3 and 8")
	}
	if topology.ControlPlaneCount != 1 {
		addFinding(findings, "CONST", "/spec/topology/controlPlaneCount", "controlPlaneCount must be 1")
	}
	if topology.EtcdCount != 1 {
		addFinding(findings, "CONST", "/spec/topology/etcdCount", "etcdCount must be 1")
	}
	if topology.UPMServiceWorkerCount != 1 {
		addFinding(findings, "CONST", "/spec/topology/upmServiceWorkerCount", "upmServiceWorkerCount must be 1")
	}
}

func validateVirtualization(findings *[]Finding, virtualization Virtualization) {
	if virtualization.GuestOS != "rockylinux9" {
		addFinding(findings, "CONST", "/spec/virtualization/guestOS", "guestOS must be rockylinux9")
	}
	if !timeZonePattern.MatchString(virtualization.TimeZone) {
		addFinding(findings, "PATTERN", "/spec/virtualization/timeZone", "timeZone must be a slash-separated IANA location")
	} else if _, err := time.LoadLocation(virtualization.TimeZone); err != nil {
		addFinding(findings, "FORMAT", "/spec/virtualization/timeZone", "timeZone must name an available IANA location")
	}
	validateResourceProfile(findings, "/spec/virtualization/resources/controlPlane", virtualization.Resources.ControlPlane)
	validateResourceProfile(findings, "/spec/virtualization/resources/upmServiceWorker", virtualization.Resources.UPMServiceWorker)
	validateResourceProfile(findings, "/spec/virtualization/resources/worker", virtualization.Resources.Worker)
	validateDataDisks(findings, virtualization.DataDisks)
}

func validateResourceProfile(findings *[]Finding, field string, resource ResourceProfile) {
	if resource.CPU < 1 || resource.CPU > 64 {
		addFinding(findings, "RANGE", field+"/cpu", "cpu must be between 1 and 64")
	}
	if resource.MemoryMiB < 2048 || resource.MemoryMiB > 262144 || resource.MemoryMiB%256 != 0 {
		addFinding(findings, "RANGE", field+"/memoryMiB", "memoryMiB must be 2048..262144 and a multiple of 256")
	}
}

func validateDataDisks(findings *[]Finding, disks DataDisks) {
	base := "/spec/virtualization/dataDisks"
	if disks.Enabled {
		if disks.CountPerWorker < 1 || disks.CountPerWorker > 8 {
			addFinding(findings, "RANGE", base+"/countPerWorker", "countPerWorker must be between 1 and 8 when data disks are enabled")
		}
		if disks.SizeGiB == nil {
			addFinding(findings, "REQUIRED", base+"/sizeGiB", "sizeGiB is required when data disks are enabled")
		} else if *disks.SizeGiB < 1 || *disks.SizeGiB > 16384 {
			addFinding(findings, "RANGE", base+"/sizeGiB", "sizeGiB must be between 1 and 16384")
		}
		if disks.VolumeGroup != nil && !volumeGroupPattern.MatchString(*disks.VolumeGroup) {
			addFinding(findings, "PATTERN", base+"/volumeGroup", "volumeGroup has an unsupported name")
		}
		if disks.CreateVolumeGroup && disks.VolumeGroup == nil {
			addFinding(findings, "REQUIRED", base+"/volumeGroup", "volumeGroup is required when createVolumeGroup is true")
		}
		return
	}

	if disks.CountPerWorker != 0 {
		addFinding(findings, "CONST", base+"/countPerWorker", "countPerWorker must be 0 when data disks are disabled")
	}
	if disks.SizeGiB != nil {
		addFinding(findings, "FORBIDDEN", base+"/sizeGiB", "sizeGiB is not allowed when data disks are disabled")
	}
	if disks.VolumeGroup != nil {
		addFinding(findings, "FORBIDDEN", base+"/volumeGroup", "volumeGroup is not allowed when data disks are disabled")
	}
	if disks.CreateVolumeGroup {
		addFinding(findings, "CONST", base+"/createVolumeGroup", "createVolumeGroup must be false when data disks are disabled")
	}
}

func validateNetwork(findings *[]Finding, network Network, nodeCount int) {
	base := "/spec/network"
	if network.Mode != "nat" && network.Mode != "bridge" {
		addFinding(findings, "ENUM", base+"/mode", "network mode must be nat or bridge")
	}
	if network.NodeAddressStart < 2 || network.NodeAddressStart > 254 {
		addFinding(findings, "RANGE", base+"/nodeAddressStart", "nodeAddressStart must be between 2 and 254")
	} else if nodeCount >= 1 && network.NodeAddressStart+nodeCount-1 > 254 {
		addFinding(findings, "RANGE", base+"/nodeAddressStart", "nodeAddressStart plus nodeCount exceeds the usable IPv4 host range")
	}
	if len(network.DNSServers) < 1 || len(network.DNSServers) > 3 {
		addFinding(findings, "RANGE", base+"/dnsServers", "dnsServers must contain between 1 and 3 IPv4 addresses")
	}
	seenDNS := make(map[string]struct{}, len(network.DNSServers))
	for index, server := range network.DNSServers {
		field := indexedField(base+"/dnsServers", index)
		if _, ok := parseIPv4(server); !ok {
			addFinding(findings, "FORMAT", field, "DNS server must be an IPv4 address")
		}
		if _, exists := seenDNS[server]; exists {
			addFinding(findings, "UNIQUE", field, "dnsServers must not contain duplicates")
		}
		seenDNS[server] = struct{}{}
	}

	switch network.Mode {
	case "nat":
		if network.Bridge != nil {
			addFinding(findings, "FORBIDDEN", base+"/bridge", "bridge is not allowed when network mode is nat")
		}
	case "bridge":
		if network.Bridge == nil {
			addFinding(findings, "REQUIRED", base+"/bridge", "bridge is required when network mode is bridge")
			return
		}
		validateBridge(findings, *network.Bridge)
	}
}

func validateBridge(findings *[]Finding, bridge Bridge) {
	base := "/spec/network/bridge"
	if bridge.Name != "br0" {
		addFinding(findings, "CONST", base+"/name", "bridge name must be br0")
	}
	if !interfacePattern.MatchString(bridge.HostInterface) {
		addFinding(findings, "PATTERN", base+"/hostInterface", "hostInterface has an unsupported name")
	}
	prefix, prefixOK := parseIPv4Prefix(bridge.SubnetCIDR)
	if !prefixOK {
		addFinding(findings, "FORMAT", base+"/subnetCIDR", "subnetCIDR must be a canonical IPv4 CIDR")
	}
	gateway, gatewayOK := parseIPv4(bridge.Gateway)
	if !gatewayOK {
		addFinding(findings, "FORMAT", base+"/gateway", "gateway must be an IPv4 address")
	}
	if prefixOK && gatewayOK && !prefix.Contains(gateway) {
		addFinding(findings, "CONFLICT", base+"/gateway", "gateway must be contained by subnetCIDR")
	}
}

func validateKubernetes(findings *[]Finding, kubernetes Kubernetes) {
	if kubernetes.Version != "1.36.1" {
		addFinding(findings, "CONST", "/spec/kubernetes/version", "kubernetes version must be 1.36.1")
	}
	validateCNI(findings, kubernetes.CNI)
}

func validateCNI(findings *[]Finding, cni CNI) {
	base := "/spec/kubernetes/cni"
	switch cni.Name {
	case "calico":
		if cni.Cilium != nil {
			addFinding(findings, "FORBIDDEN", base+"/cilium", "cilium settings are not allowed when cni name is calico")
		}
	case "cilium":
		if cni.Cilium == nil {
			addFinding(findings, "REQUIRED", base+"/cilium", "cilium settings are required when cni name is cilium")
			return
		}
		validateCilium(findings, *cni.Cilium)
	default:
		addFinding(findings, "ENUM", base+"/name", "cni name must be calico or cilium")
	}
}

func validateCilium(findings *[]Finding, cilium CiliumConfig) {
	base := "/spec/kubernetes/cni/cilium"
	loadBalancer := cilium.LoadBalancer
	if loadBalancer.Enabled {
		if !cilium.KubeProxyReplacement {
			addFinding(findings, "CONST", base+"/kubeProxyReplacement", "kubeProxyReplacement must be true when Cilium load balancer is enabled")
		}
		validateRequiredCiliumLoadBalancer(findings, loadBalancer)
		return
	}
	for _, field := range []struct {
		name  string
		value *string
	}{
		{name: "poolName", value: loadBalancer.PoolName},
		{name: "start", value: loadBalancer.Start},
		{name: "stop", value: loadBalancer.Stop},
		{name: "l2AnnouncementInterface", value: loadBalancer.L2AnnouncementInterface},
	} {
		if field.value != nil {
			addFinding(findings, "FORBIDDEN", base+"/loadBalancer/"+field.name, field.name+" is not allowed when Cilium load balancer is disabled")
		}
	}
}

func validateRequiredCiliumLoadBalancer(findings *[]Finding, loadBalancer CiliumLoadBalancer) {
	base := "/spec/kubernetes/cni/cilium/loadBalancer"
	if loadBalancer.PoolName == nil {
		addFinding(findings, "REQUIRED", base+"/poolName", "poolName is required when Cilium load balancer is enabled")
	} else if !poolNamePattern.MatchString(*loadBalancer.PoolName) {
		addFinding(findings, "PATTERN", base+"/poolName", "poolName has an unsupported name")
	}
	start, startOK := optionalIPv4(loadBalancer.Start)
	if loadBalancer.Start == nil {
		addFinding(findings, "REQUIRED", base+"/start", "start is required when Cilium load balancer is enabled")
	} else if !startOK {
		addFinding(findings, "FORMAT", base+"/start", "start must be an IPv4 address")
	}
	stop, stopOK := optionalIPv4(loadBalancer.Stop)
	if loadBalancer.Stop == nil {
		addFinding(findings, "REQUIRED", base+"/stop", "stop is required when Cilium load balancer is enabled")
	} else if !stopOK {
		addFinding(findings, "FORMAT", base+"/stop", "stop must be an IPv4 address")
	}
	if startOK && stopOK && ipv4Number(start) > ipv4Number(stop) {
		addFinding(findings, "RANGE", base+"/stop", "Cilium load balancer stop must not precede start")
	}
	if loadBalancer.L2AnnouncementInterface == nil {
		addFinding(findings, "REQUIRED", base+"/l2AnnouncementInterface", "l2AnnouncementInterface is required when Cilium load balancer is enabled")
	} else if !interfacePattern.MatchString(*loadBalancer.L2AnnouncementInterface) {
		addFinding(findings, "PATTERN", base+"/l2AnnouncementInterface", "l2AnnouncementInterface has an unsupported name")
	}
}

func validateProxy(findings *[]Finding, proxy *Proxy) {
	if proxy == nil {
		return
	}
	base := "/spec/proxy"
	if proxy.HTTPProxyRef == nil && proxy.HTTPSProxyRef == nil {
		addFinding(findings, "REQUIRED", base, "proxy requires at least one proxy reference")
	}
	if proxy.HTTPProxyRef != nil {
		validateSecretReference(findings, base+"/httpProxyRef", *proxy.HTTPProxyRef)
	}
	if proxy.HTTPSProxyRef != nil {
		validateSecretReference(findings, base+"/httpsProxyRef", *proxy.HTTPSProxyRef)
	}
	if len(proxy.NoProxy) > 128 {
		addFinding(findings, "RANGE", base+"/noProxy", "noProxy must contain at most 128 entries")
	}
	seen := make(map[string]struct{}, len(proxy.NoProxy))
	for index, entry := range proxy.NoProxy {
		field := indexedField(base+"/noProxy", index)
		if len(entry) < 1 || len(entry) > 253 || containsWhitespaceOrComma(entry) {
			addFinding(findings, "PATTERN", field, "noProxy entries must be non-empty, at most 253 bytes, and contain no whitespace or comma")
		}
		if _, exists := seen[entry]; exists {
			addFinding(findings, "UNIQUE", field, "noProxy must not contain duplicates")
		}
		seen[entry] = struct{}{}
	}
}

func validateSecretReference(findings *[]Finding, base string, reference SecretReference) {
	if reference.Provider != "localFile" {
		addFinding(findings, "CONST", base+"/provider", "secret reference provider must be localFile")
	}
	if !safeAbsoluteReferencePath(reference.Path) {
		addFinding(findings, "PATTERN", base+"/path", "secret reference path must be a clean absolute non-empty path without control characters")
	}
	if !secretKeyPattern.MatchString(reference.Key) {
		addFinding(findings, "PATTERN", base+"/key", "secret reference key has an unsupported name")
	}
}

func safeAbsoluteReferencePath(value string) bool {
	if len(value) == 0 || len(value) > 4096 || !strings.HasPrefix(value, "/") || strings.ContainsAny(value, "\x00\r\n") {
		return false
	}
	if pathpkg.Clean(value) != value || value == "/" {
		return false
	}
	return true
}

func containsWhitespaceOrComma(value string) bool {
	for _, character := range value {
		if character == ',' || unicode.IsSpace(character) {
			return true
		}
	}
	return false
}

func parseIPv4(value string) (netip.Addr, bool) {
	address, err := netip.ParseAddr(value)
	if err != nil || !address.Is4() {
		return netip.Addr{}, false
	}
	return address, true
}

func optionalIPv4(value *string) (netip.Addr, bool) {
	if value == nil {
		return netip.Addr{}, false
	}
	return parseIPv4(*value)
}

func parseIPv4Prefix(value string) (netip.Prefix, bool) {
	prefix, err := netip.ParsePrefix(value)
	if err != nil || !prefix.Addr().Is4() || prefix.Masked() != prefix {
		return netip.Prefix{}, false
	}
	return prefix, true
}

func ipv4Number(address netip.Addr) uint32 {
	bytes := address.As4()
	return uint32(bytes[0])<<24 | uint32(bytes[1])<<16 | uint32(bytes[2])<<8 | uint32(bytes[3])
}

func indexedField(base string, index int) string {
	return base + "/" + strconv.Itoa(index)
}
