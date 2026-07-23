package plan

import (
	"strings"
	"testing"

	"github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

func TestMaintenanceEvidenceBindsFixedTopologyAndSafetyDigest(t *testing.T) {
	evidence, err := NewMaintenanceEvidence(testTopology(t, 3), safeDisruption(t, "k8s-3", "node-3", "boot-3"))
	if err != nil {
		t.Fatal(err)
	}
	if err := evidence.Validate(ActionVMStop); err != nil {
		t.Fatalf("Validate(stop) = %v", err)
	}
	if err := evidence.Validate(ActionVMRestart); err != nil {
		t.Fatalf("Validate(restart) = %v", err)
	}
	if role, ok := evidence.Role("k8s-3"); !ok || role != topology.RoleWorker {
		t.Fatalf("Role(k8s-3) = %q/%t", role, ok)
	}
}

func TestMaintenanceEvidenceRejectsUnsafeOrMissingBootID(t *testing.T) {
	topology := testTopology(t, 3)
	unsafe := safeDisruption(t, "k8s-3", "node-3", "boot-3")
	unsafe.Safe = false
	unsafe.Digest, _ = disruption.ResultDigest(unsafe)
	if _, err := NewMaintenanceEvidence(topology, unsafe); err == nil {
		t.Fatal("unsafe disruption evidence was accepted")
	}

	missingBoot := safeDisruption(t, "k8s-3", "node-3", "")
	evidence, err := NewMaintenanceEvidence(topology, missingBoot)
	if err != nil {
		t.Fatalf("stop evidence without boot ID = %v", err)
	}
	if err := evidence.Validate(ActionVMRestart); err == nil || !strings.Contains(err.Error(), "bootID") {
		t.Fatalf("restart evidence without boot ID = %v", err)
	}
}

func TestValidateRejectsMaintenanceBasisOrRoleTampering(t *testing.T) {
	evidence, err := NewMaintenanceEvidence(testTopology(t, 3), safeDisruption(t, "k8s-3", "node-3", "boot-3"))
	if err != nil {
		t.Fatal(err)
	}
	plan := Plan{
		APIVersion: APIVersion, Kind: Kind, EnvironmentID: "env-test", Action: ActionVMStop,
		Disposition: DispositionActionRequired, CreatedAt: "2026-07-20T00:00:00Z", ExpiresAt: "2026-07-20T00:30:00Z", RiskLevel: "R2",
		Basis: Basis{ConfigDigest: testDigest, ManagedStateDigest: testDigest, ObservedStateDigest: testDigest,
			InventoryDigest: evidence.Topology.InventoryDigest, DisruptionDigest: evidence.Disruption.Digest},
		Target: Target{Kind: "VirtualMachine", Name: "k8s-3"}, AffectedResources: []string{"k8s-3"},
		Preconditions: []string{"MAINTENANCE_EVIDENCE_SAFE"}, Blockers: []string{}, RejectionConditions: []string{"DISRUPTION_DRIFT"},
		IrreversibleActions: []string{}, DataImpact: []string{}, ExpectedDisruption: []string{"worker drain and graceful halt"},
		ApprovalScope: "vm.stop:k8s-3", AcceptanceRefs: []string{"AC-M1-VM-STOP-001"},
		Steps:       []Step{{ID: "vm-stop-01", Code: "REVALIDATE_MAINTENANCE_BASIS", Resource: "k8s-3", Postconditions: []string{"fresh safety evidence matches"}, AcceptanceRefs: []string{"AC-M1-VM-STOP-001"}}},
		Maintenance: &evidence,
	}
	var errPlan error
	plan.PlanDigest, errPlan = plan.ExpectedDigest()
	if errPlan != nil {
		t.Fatal(errPlan)
	}
	plan.PlanID, errPlan = plan.ExpectedID()
	if errPlan != nil {
		t.Fatal(errPlan)
	}
	if err := Validate(plan); err != nil {
		t.Fatalf("Validate() = %v", err)
	}

	plan.Basis.DisruptionDigest = testAlternateDigest
	plan.PlanDigest, _ = plan.ExpectedDigest()
	plan.PlanID, _ = plan.ExpectedID()
	if err := Validate(plan); err == nil || !strings.Contains(err.Error(), "basis digests") {
		t.Fatalf("Validate(basis tamper) = %v", err)
	}
}

const testAlternateDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func testTopology(t *testing.T, count int) topology.Binding {
	t.Helper()
	nodes := make([]topology.Node, 0, count)
	for index := 1; index <= count; index++ {
		role := topology.RoleWorker
		if index == 1 {
			role = topology.RolePrimary
		} else if index == 2 {
			role = topology.RoleService
		}
		nodes = append(nodes, topology.Node{Name: "k8s-" + string(rune('0'+index)), Role: role})
	}
	return topology.Binding{InventoryDigest: testDigest, Nodes: nodes}
}

func safeDisruption(t *testing.T, node, uid, bootID string) disruption.Result {
	t.Helper()
	result := disruption.Result{
		Snapshot: disruption.Snapshot{
			Complete: true, TargetNode: disruption.NodeSnapshot{Name: node, UID: uid, BootID: bootID, Ready: true},
			TargetPods: []disruption.PodSnapshot{}, PersistentVolumes: []disruption.PersistentVolumeSnapshot{}, PDBs: []disruption.PDBSnapshot{},
		},
		Findings: []disruption.Finding{}, Safe: true,
	}
	digest, err := disruption.ResultDigest(result)
	if err != nil {
		t.Fatal(err)
	}
	result.Digest = digest
	return result
}
