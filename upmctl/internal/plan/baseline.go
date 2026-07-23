package plan

import (
	"sort"

	"github.com/upmio/kubespray-upm/upmctl/internal/digest"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// MachineDigest returns the canonical digest of a complete observed machine.
// It uses the same slice normalization as ObservedDigest so Apply and recovery
// never bind semantically identical observations to different bytes.
func MachineDigest(machine vm.Machine) (string, error) {
	return digest.Sum(canonicalMachine(machine))
}

// VMStartStaticDigest binds every machine field that vm.start is not allowed
// to change. Dynamic power/readiness/SSH observations and their transient
// findings are deliberately excluded; stable identity, resources, disks,
// endpoints, schedulability, desired power, and per-source provenance remain.
func VMStartStaticDigest(machine vm.Machine) (string, error) {
	type staticPower struct {
		Desired string `json:"desired"`
	}
	type staticNetwork struct {
		InternalIP string `json:"internalIP,omitempty"`
		SSHHost    string `json:"sshHost,omitempty"`
		SSHPort    int    `json:"sshPort,omitempty"`
	}
	type staticKubernetes struct {
		Present       bool   `json:"present"`
		Unschedulable bool   `json:"unschedulable"`
		UID           string `json:"uid"`
		InternalIP    string `json:"internalIP"`
	}
	semantic := struct {
		Name        string            `json:"name"`
		Index       int               `json:"index,omitempty"`
		Expected    bool              `json:"expected"`
		Managed     bool              `json:"managed"`
		Role        string            `json:"role"`
		Consistency string            `json:"consistency"`
		Identity    vm.Identity       `json:"identity"`
		Power       staticPower       `json:"power"`
		Network     staticNetwork     `json:"network"`
		Kubernetes  staticKubernetes  `json:"kubernetes"`
		Resources   vm.Resources      `json:"resources"`
		Sources     map[string]string `json:"sources"`
	}{
		Name: machine.Name, Index: machine.Index, Expected: machine.Expected, Managed: machine.Managed,
		Role: machine.Role, Consistency: machine.Consistency, Identity: machine.Identity,
		Power:      staticPower{Desired: machine.Power.Desired},
		Network:    staticNetwork{InternalIP: machine.Network.InternalIP, SSHHost: machine.Network.SSHHost, SSHPort: machine.Network.SSHPort},
		Kubernetes: staticKubernetes{Present: machine.Kubernetes.Present, Unschedulable: machine.Kubernetes.Unschedulable, UID: machine.Kubernetes.UID, InternalIP: machine.Kubernetes.InternalIP},
		Resources:  machine.Resources, Sources: cloneStringMap(machine.Sources),
	}
	// SSH reachability is a vm.start postcondition and legitimately moves from
	// unavailable/endpoint-configured to observed while other provenance stays
	// immutable.
	delete(semantic.Sources, "ssh")
	semantic.Resources.ObservedDisks = append([]vm.Disk(nil), semantic.Resources.ObservedDisks...)
	sort.Slice(semantic.Resources.ObservedDisks, func(i, j int) bool {
		left, right := semantic.Resources.ObservedDisks[i], semantic.Resources.ObservedDisks[j]
		return left.Target+"\x00"+left.Source < right.Target+"\x00"+right.Source
	})
	return digest.Sum(semantic)
}

// VMLifecycleStaticDigest binds the identity and topology properties that a
// controlled stop/restart must preserve. It deliberately does not bind any
// observation that a valid lifecycle transition can change: power state,
// readiness, schedulability, boot ID, health, source availability, findings,
// and dynamic address/SSH reachability observations. It does bind both the
// VM/domain and Node identity projections, resource and disk identities, and
// the stable network endpoints used to prove that the original target remains
// the target.
func VMLifecycleStaticDigest(machine vm.Machine) (string, error) {
	type staticNetwork struct {
		InternalIP string `json:"internalIP,omitempty"`
		SSHHost    string `json:"sshHost,omitempty"`
		SSHPort    int    `json:"sshPort,omitempty"`
	}
	type staticNode struct {
		UID        string `json:"uid"`
		InternalIP string `json:"internalIP"`
	}
	semantic := struct {
		Name      string        `json:"name"`
		Index     int           `json:"index,omitempty"`
		Expected  bool          `json:"expected"`
		Managed   bool          `json:"managed"`
		Role      string        `json:"role"`
		LibvirtID string        `json:"libvirtId"`
		Identity  vm.Identity   `json:"identity"`
		Network   staticNetwork `json:"network"`
		Node      staticNode    `json:"node"`
		Resources vm.Resources  `json:"resources"`
	}{
		Name: machine.Name, Index: machine.Index, Expected: machine.Expected, Managed: machine.Managed,
		Role: machine.Role, LibvirtID: machine.LibvirtID, Identity: machine.Identity,
		Network:   staticNetwork{InternalIP: machine.Network.InternalIP, SSHHost: machine.Network.SSHHost, SSHPort: machine.Network.SSHPort},
		Node:      staticNode{UID: machine.Kubernetes.UID, InternalIP: machine.Kubernetes.InternalIP},
		Resources: machine.Resources,
	}
	semantic.Resources.ObservedDisks = append([]vm.Disk(nil), semantic.Resources.ObservedDisks...)
	sort.Slice(semantic.Resources.ObservedDisks, func(i, j int) bool {
		left, right := semantic.Resources.ObservedDisks[i], semantic.Resources.ObservedDisks[j]
		if left.Target != right.Target {
			return left.Target < right.Target
		}
		if left.Source != right.Source {
			return left.Source < right.Source
		}
		if left.Device != right.Device {
			return left.Device < right.Device
		}
		return left.Type < right.Type
	})
	return digest.Sum(semantic)
}

// SourcesDigest binds the environment-wide source availability projection.
func SourcesDigest(sources vm.ListSources) (string, error) { return digest.Sum(sources) }

// EnvironmentFindingsDigest binds the canonical environment-wide findings.
func EnvironmentFindingsDigest(findings []vm.Finding) (string, error) {
	canonical := append([]vm.Finding(nil), findings...)
	sortFindings(canonical)
	return digest.Sum(canonical)
}

// DisksDigest binds one VM's canonical observed disk set.
func DisksDigest(disks []vm.Disk) (string, error) {
	canonical := append([]vm.Disk(nil), disks...)
	sort.Slice(canonical, func(i, j int) bool {
		left, right := canonical[i], canonical[j]
		return left.Target+"\x00"+left.Source < right.Target+"\x00"+right.Source
	})
	return digest.Sum(canonical)
}

func canonicalMachine(machine vm.Machine) vm.Machine {
	machine.Network.Addresses = append([]string(nil), machine.Network.Addresses...)
	sort.Strings(machine.Network.Addresses)
	machine.Resources.ObservedDisks = append([]vm.Disk(nil), machine.Resources.ObservedDisks...)
	sort.Slice(machine.Resources.ObservedDisks, func(i, j int) bool {
		left, right := machine.Resources.ObservedDisks[i], machine.Resources.ObservedDisks[j]
		return left.Target+"\x00"+left.Source < right.Target+"\x00"+right.Source
	})
	machine.Findings = append([]vm.Finding(nil), machine.Findings...)
	sortFindings(machine.Findings)
	machine.Sources = cloneStringMap(machine.Sources)
	return machine
}

func cloneStringMap(value map[string]string) map[string]string {
	if value == nil {
		return nil
	}
	result := make(map[string]string, len(value))
	for key, item := range value {
		result[key] = item
	}
	return result
}
