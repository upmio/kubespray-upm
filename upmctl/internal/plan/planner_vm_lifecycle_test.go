package plan

import (
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

func TestNewVMStopCreatesR2PlanOnlyFromCompleteSafeEvidence(t *testing.T) {
	input := lifecycleInput(t, false)
	created, err := NewVMStop(input)
	if err != nil {
		t.Fatal(err)
	}
	if created.Action != ActionVMStop || created.Disposition != DispositionActionRequired || created.RiskLevel != "R2" || created.ApprovalScope != "vm.stop:k8s-3" {
		t.Fatalf("plan = %#v", created)
	}
	if created.Maintenance == nil || created.Basis.InventoryDigest == "" || created.Basis.DisruptionDigest == "" {
		t.Fatalf("actionable Plan lost evidence: %#v", created)
	}
	if got := stepCodes(created.Steps); !equalStrings(got, []string{"REVALIDATE_MAINTENANCE_BASIS", "KUBECTL_CORDON", "KUBECTL_DRAIN_SAFE", "VAGRANT_HALT", "VERIFY_VM_STOP_POSTCONDITIONS"}) {
		t.Fatalf("stop steps = %#v", got)
	}
	if err := ValidateActionContract(created); err != nil {
		t.Fatalf("closed Plan contract rejected a generated stop Plan: %v", err)
	}
}

func TestNewVMRestartRequiresBootIDAndPreservesCordonSemantics(t *testing.T) {
	input := lifecycleInput(t, false)
	created, err := NewVMRestart(input)
	if err != nil {
		t.Fatal(err)
	}
	if created.RiskLevel != "R2" || created.Maintenance == nil || created.Maintenance.TargetBootID != "boot-before-3" {
		t.Fatalf("restart Plan = %#v", created)
	}
	if got := stepCodes(created.Steps); !equalStrings(got[len(got)-3:], []string{"VAGRANT_UP_NO_PROVISION", "VERIFY_VM_RESTART_POSTCONDITIONS", "KUBECTL_UNCORDON"}) {
		t.Fatalf("restart tail steps = %#v", got)
	}

	input = lifecycleInput(t, true)
	created, err = NewVMRestart(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range created.Steps {
		if step.Code == "KUBECTL_UNCORDON" {
			t.Fatalf("pre-cordoned target unexpectedly gets uncordon: %#v", created.Steps)
		}
	}

	input = lifecycleInput(t, false)
	input.Disruption.Snapshot.TargetNode.BootID = ""
	input.Disruption.Digest, _ = disruption.ResultDigest(input.Disruption)
	blocked, err := NewVMRestart(input)
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Disposition != DispositionBlocked || !containsString(blocked.Blockers, "TARGET_BOOT_ID_UNAVAILABLE") {
		t.Fatalf("missing bootID result = %#v", blocked)
	}
}

func TestNewVMStopNoopAndSafetyBlockersNeverPersistEvidence(t *testing.T) {
	input := lifecycleInput(t, false)
	target := machineAt(t, &input.Observed, "k8s-3")
	target.Health, target.VagrantState, target.LibvirtState = "STOPPED", "poweroff", "shut off"
	noOp, err := NewVMStop(input)
	if err != nil {
		t.Fatal(err)
	}
	if noOp.Disposition != DispositionNoop || noOp.Maintenance != nil || noOp.Basis.InventoryDigest != "" || len(noOp.Steps) != 0 {
		t.Fatalf("stop noop = %#v", noOp)
	}

	input = lifecycleInput(t, false)
	input.Disruption.Safe = false
	input.Disruption.Digest, _ = disruption.ResultDigest(input.Disruption)
	blocked, err := NewVMStop(input)
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Disposition != DispositionBlocked || blocked.Maintenance != nil || !containsString(blocked.Blockers, "DISRUPTION_PREFLIGHT_BLOCKED") {
		t.Fatalf("unsafe stop Plan = %#v", blocked)
	}

	input = lifecycleInput(t, false)
	input.Inventory.Nodes[1].Etcd = true
	blocked, err = NewVMStop(input)
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Disposition != DispositionBlocked || !containsString(blocked.Blockers, "INVENTORY_TOPOLOGY_UNSUPPORTED") {
		t.Fatalf("unsupported topology Plan = %#v", blocked)
	}
}

func TestNewVMLifecycleRejectsPrimaryAndIdentityDrift(t *testing.T) {
	input := lifecycleInput(t, false)
	input.Node = "k8s-1"
	input.Disruption = safeDisruption(t, "k8s-1", "node-1", "boot-before-1")
	primary := machineAt(t, &input.Observed, "k8s-1")
	primary.Health, primary.VagrantState, primary.LibvirtState = "RUNNING_HEALTHY", "running", "running"
	primary.Kubernetes.BootID = "boot-before-1"
	primary.Identity.KubernetesNodeUID = "node-1"
	primary.Network.InternalIP = "192.168.200.101"
	primary.Identity.KubernetesNode = "k8s-1"
	primary.Role = topology.RolePrimary
	blocked, err := NewVMStop(input)
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Disposition != DispositionBlocked || !containsString(blocked.Blockers, "PRIMARY_NODE_SINGLE_LIFECYCLE_UNSUPPORTED") {
		t.Fatalf("primary Plan = %#v", blocked)
	}

	input = lifecycleInput(t, false)
	input.Disruption.Snapshot.TargetNode.UID = "replacement-node"
	input.Disruption.Digest, _ = disruption.ResultDigest(input.Disruption)
	blocked, err = NewVMStop(input)
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Disposition != DispositionBlocked || !containsString(blocked.Blockers, "TARGET_KUBERNETES_IDENTITY_DRIFT") {
		t.Fatalf("identity drift Plan = %#v", blocked)
	}
}

func lifecycleInput(t *testing.T, cordoned bool) VMLifecycleInput {
	t.Helper()
	observed := lifecycleObserved(cordoned)
	return VMLifecycleInput{
		EnvironmentID: "env-test", ConfigDigest: testDigest, ManagedStateDigest: testDigest, ObservedStateDigest: testDigest,
		Observed: observed, Inventory: lifecycleInventory(3), Disruption: safeDisruption(t, "k8s-3", "node-3", "boot-before-3"),
		Node: "k8s-3", Now: time.Date(2026, 7, 20, 1, 0, 0, 0, time.UTC),
	}
}

func lifecycleObserved(cordoned bool) vm.List {
	sources := map[string]string{"vagrant": "observed", "libvirt": "observed"}
	return vm.List{
		Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"},
		Machines: []vm.Machine{
			{Name: "k8s-1", Index: 1, Expected: true, Managed: true, Role: topology.RolePrimary, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtID: "11111111-1111-4111-8111-111111111111", LibvirtState: "running", Identity: vm.Identity{VagrantMachine: "k8s-1", DomainName: "fixture_k8s-1", LibvirtUUID: "11111111-1111-4111-8111-111111111111", KubernetesNode: "k8s-1", KubernetesNodeUID: "node-1"}, Network: vm.Network{InternalIP: "192.168.200.101"}, Kubernetes: vm.Kubernetes{Present: true, Ready: true, State: "ready", UID: "node-1", InternalIP: "192.168.200.101", BootID: "boot-before-1"}, Sources: sources},
			{Name: "k8s-2", Index: 2, Expected: true, Managed: true, Role: topology.RoleService, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtID: "22222222-2222-4222-8222-222222222222", LibvirtState: "running", Identity: vm.Identity{VagrantMachine: "k8s-2", DomainName: "fixture_k8s-2", LibvirtUUID: "22222222-2222-4222-8222-222222222222", KubernetesNode: "k8s-2", KubernetesNodeUID: "node-2"}, Network: vm.Network{InternalIP: "192.168.200.102"}, Kubernetes: vm.Kubernetes{Present: true, Ready: true, State: "ready", UID: "node-2", InternalIP: "192.168.200.102", BootID: "boot-before-2"}, Sources: sources},
			{Name: "k8s-3", Index: 3, Expected: true, Managed: true, Role: topology.RoleWorker, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtID: "33333333-3333-4333-8333-333333333333", LibvirtState: "running", Identity: vm.Identity{VagrantMachine: "k8s-3", DomainName: "fixture_k8s-3", LibvirtUUID: "33333333-3333-4333-8333-333333333333", KubernetesNode: "k8s-3", KubernetesNodeUID: "node-3"}, Network: vm.Network{InternalIP: "192.168.200.103", SSHState: "reachable"}, Kubernetes: vm.Kubernetes{Present: true, Ready: true, Unschedulable: cordoned, State: "ready", UID: "node-3", InternalIP: "192.168.200.103", BootID: "boot-before-3"}, Sources: sources},
		},
	}
}

func lifecycleInventory(count int) inventory.Result {
	nodes := make([]inventory.Node, 0, count)
	for index := 1; index <= count; index++ {
		node := inventory.Node{Name: "k8s-" + string(rune('0'+index)), KubeNode: true}
		if index == 1 {
			node.KubeControlPlane, node.Etcd = true, true
		}
		nodes = append(nodes, node)
	}
	return inventory.Result{SemanticDigest: testDigest, Nodes: nodes}
}

func stepCodes(steps []Step) []string {
	values := make([]string, 0, len(steps))
	for _, step := range steps {
		values = append(values, step.Code)
	}
	return values
}

func equalStrings(left, right []string) bool {
	return strings.Join(left, "\x00") == strings.Join(right, "\x00")
}

func containsString(values []string, candidate string) bool {
	for _, value := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

func machineAt(t *testing.T, observed *vm.List, name string) *vm.Machine {
	t.Helper()
	for index := range observed.Machines {
		if observed.Machines[index].Name == name {
			return &observed.Machines[index]
		}
	}
	t.Fatalf("machine %q not found", name)
	return nil
}
