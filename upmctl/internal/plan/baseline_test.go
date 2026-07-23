package plan

import (
	"testing"

	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

func TestVMStartStaticDigestAllowsOnlyDynamicStartObservations(t *testing.T) {
	before := vm.Machine{
		Name: "k8s-3", Index: 3, Expected: true, Managed: true, Role: "worker", Health: "STOPPED", Consistency: "consistent",
		VagrantState: "poweroff", LibvirtState: "shut off", KubernetesState: "not-ready",
		Identity:   vm.Identity{VagrantMachine: "k8s-3", LibvirtUUID: "33333333-3333-4333-8333-333333333333", DomainName: "fixture_k8s-3", KubernetesNode: "k8s-3", KubernetesNodeUID: "node-uid-3"},
		Power:      vm.Power{Desired: "running", Vagrant: "poweroff", Libvirt: "shut off"},
		Network:    vm.Network{InternalIP: "192.168.100.103", SSHHost: "192.168.100.103", SSHPort: 22, SSHState: "unavailable"},
		Kubernetes: vm.Kubernetes{Present: true, Ready: false, Unschedulable: true, State: "not-ready", UID: "node-uid-3", InternalIP: "192.168.100.103"},
		Resources:  vm.Resources{CPU: 4, MemoryMiB: 4096, ObservedDisks: []vm.Disk{{Target: "vda", Source: "/disk/a"}}},
		Sources:    map[string]string{"vagrant": "observed", "libvirt": "observed", "ssh": "unavailable"},
	}
	after := before
	after.Sources = cloneStringMap(before.Sources)
	after.Health, after.VagrantState, after.LibvirtState, after.KubernetesState = "RUNNING_HEALTHY", "running", "running", "ready"
	after.LibvirtID = "7"
	after.Power.Vagrant, after.Power.Libvirt = "running", "running"
	after.Network.Addresses, after.Network.SSHState = []string{"192.168.100.103"}, "reachable"
	after.Sources["ssh"] = "observed"
	after.Kubernetes.Ready, after.Kubernetes.State = true, "ready"
	after.Findings = []vm.Finding{{Code: "TRANSIENT", Severity: "info", Source: "test", Message: "ignored dynamic finding"}}

	beforeStatic, err := VMStartStaticDigest(before)
	if err != nil {
		t.Fatal(err)
	}
	afterStatic, err := VMStartStaticDigest(after)
	if err != nil {
		t.Fatal(err)
	}
	if beforeStatic != afterStatic {
		t.Fatalf("static digest changed across allowed vm.start observations: %s != %s", beforeStatic, afterStatic)
	}
	beforeFull, _ := MachineDigest(before)
	afterFull, _ := MachineDigest(after)
	if beforeFull == afterFull {
		t.Fatal("full machine digest did not bind dynamic observation")
	}

	after.Resources.MemoryMiB++
	drifted, _ := VMStartStaticDigest(after)
	if drifted == beforeStatic {
		t.Fatal("static digest did not detect resource drift")
	}
}

func TestVMLifecycleStaticDigestAllowsLifecycleDynamicObservations(t *testing.T) {
	before := lifecycleStaticMachine()
	after := cloneLifecycleMachine(before)

	// All of these fields are expected to change between cordon, drain, halt,
	// start, and the post-start health check. They cannot invalidate the
	// immutable target identity by themselves.
	after.Health, after.Consistency = "STOPPED", "unknown"
	after.VagrantState, after.LibvirtState, after.KubernetesState = "poweroff", "shut off", "not-ready"
	after.Power = vm.Power{Desired: "stopped", Vagrant: "poweroff", Libvirt: "shut off"}
	after.Network.Addresses, after.Network.SSHState = []string{"192.168.200.103"}, "unavailable"
	after.Kubernetes.Ready, after.Kubernetes.Unschedulable = false, true
	after.Kubernetes.State, after.Kubernetes.BootID = "not-ready", "boot-after"
	after.Sources["ssh"] = "unavailable"
	after.Sources["blockDevices"] = "unavailable"
	after.Findings = []vm.Finding{{Code: "SSH_PROBE_FAILED", Severity: "info", Source: "ssh", Resource: "k8s-3", Message: "expected after halt"}}

	beforeDigest := mustVMLifecycleStaticDigest(t, before)
	afterDigest := mustVMLifecycleStaticDigest(t, after)
	if beforeDigest != afterDigest {
		t.Fatalf("allowed lifecycle transition changed static digest: %s != %s", beforeDigest, afterDigest)
	}
}

func TestVMLifecycleStaticDigestRejectsIdentityResourceDiskAndNetworkDrift(t *testing.T) {
	before := lifecycleStaticMachine()
	want := mustVMLifecycleStaticDigest(t, before)

	tests := []struct {
		name   string
		mutate func(*vm.Machine)
	}{
		{"vagrant machine", func(machine *vm.Machine) { machine.Identity.VagrantMachine = "k8s-4" }},
		{"libvirt id", func(machine *vm.Machine) { machine.LibvirtID = "44444444-4444-4444-8444-444444444444" }},
		{"libvirt uuid", func(machine *vm.Machine) { machine.Identity.LibvirtUUID = "44444444-4444-4444-8444-444444444444" }},
		{"domain name", func(machine *vm.Machine) { machine.Identity.DomainName = "fixture_k8s-4" }},
		{"kubernetes node name", func(machine *vm.Machine) { machine.Identity.KubernetesNode = "k8s-4" }},
		{"kubernetes node uid", func(machine *vm.Machine) { machine.Identity.KubernetesNodeUID = "node-uid-4" }},
		{"observed kubernetes uid", func(machine *vm.Machine) { machine.Kubernetes.UID = "node-uid-4" }},
		{"resource cpu", func(machine *vm.Machine) { machine.Resources.CPU++ }},
		{"resource memory", func(machine *vm.Machine) { machine.Resources.MemoryMiB += 1024 }},
		{"disk identity", func(machine *vm.Machine) {
			machine.Resources.ObservedDisks[0].Source = "/var/lib/libvirt/images/replaced.img"
		}},
		{"network internal ip", func(machine *vm.Machine) { machine.Network.InternalIP = "192.168.200.104" }},
		{"network ssh host", func(machine *vm.Machine) { machine.Network.SSHHost = "127.0.0.2" }},
		{"network ssh port", func(machine *vm.Machine) { machine.Network.SSHPort = 2223 }},
		{"observed node internal ip", func(machine *vm.Machine) { machine.Kubernetes.InternalIP = "192.168.200.104" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			changed := cloneLifecycleMachine(before)
			test.mutate(&changed)
			if got := mustVMLifecycleStaticDigest(t, changed); got == want {
				t.Fatalf("%s drift did not change lifecycle static digest", test.name)
			}
		})
	}
}

func TestVMLifecycleStaticDigestCanonicalizesDiskOrder(t *testing.T) {
	first := lifecycleStaticMachine()
	second := cloneLifecycleMachine(first)
	second.Resources.ObservedDisks[0], second.Resources.ObservedDisks[1] = second.Resources.ObservedDisks[1], second.Resources.ObservedDisks[0]

	if left, right := mustVMLifecycleStaticDigest(t, first), mustVMLifecycleStaticDigest(t, second); left != right {
		t.Fatalf("disk ordering changed lifecycle static digest: %s != %s", left, right)
	}
}

func lifecycleStaticMachine() vm.Machine {
	return vm.Machine{
		Name: "k8s-3", Index: 3, Expected: true, Managed: true, Role: "worker", Health: "RUNNING_HEALTHY", Consistency: "consistent",
		VagrantState: "running", LibvirtID: "33333333-3333-4333-8333-333333333333", LibvirtState: "running", KubernetesState: "ready",
		Identity:   vm.Identity{VagrantMachine: "k8s-3", LibvirtUUID: "33333333-3333-4333-8333-333333333333", DomainName: "fixture_k8s-3", KubernetesNode: "k8s-3", KubernetesNodeUID: "node-uid-3"},
		Power:      vm.Power{Desired: "running", Vagrant: "running", Libvirt: "running"},
		Network:    vm.Network{Addresses: []string{"192.168.200.103", "127.0.0.1"}, InternalIP: "192.168.200.103", SSHHost: "127.0.0.1", SSHPort: 2222, SSHState: "reachable"},
		Kubernetes: vm.Kubernetes{Present: true, Ready: true, State: "ready", UID: "node-uid-3", InternalIP: "192.168.200.103", BootID: "boot-before"},
		Resources: vm.Resources{CPU: 4, MemoryMiB: 4096, DataDisks: 1, DataDiskSize: "20G", ObservedDisks: []vm.Disk{
			{Type: "file", Device: "disk", Target: "vda", Source: "/var/lib/libvirt/images/k8s-3.img"},
			{Type: "file", Device: "disk", Target: "vdb", Source: "/var/lib/libvirt/images/k8s-3-data.img"},
		}},
		Sources: map[string]string{"vagrant": "observed", "libvirt": "observed", "libvirtInfo": "observed", "blockDevices": "observed", "kubernetes": "observed", "ssh": "observed"},
	}
}

func cloneLifecycleMachine(value vm.Machine) vm.Machine {
	copy := value
	copy.Network.Addresses = append([]string(nil), value.Network.Addresses...)
	copy.Resources.ObservedDisks = append([]vm.Disk(nil), value.Resources.ObservedDisks...)
	copy.Sources = cloneStringMap(value.Sources)
	copy.Findings = append([]vm.Finding(nil), value.Findings...)
	return copy
}

func mustVMLifecycleStaticDigest(t *testing.T, machine vm.Machine) string {
	t.Helper()
	value, err := VMLifecycleStaticDigest(machine)
	if err != nil {
		t.Fatalf("VMLifecycleStaticDigest() error = %v", err)
	}
	return value
}
