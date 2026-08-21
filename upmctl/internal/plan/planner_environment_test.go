package plan

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

func environmentMutationInput(now time.Time) EnvironmentMutationInput {
	digest := "sha256:" + strings.Repeat("a", 64)
	return EnvironmentMutationInput{
		EnvironmentID:       "env-planner-test",
		ConfigDigest:        digest,
		ManagedStateDigest:  digest,
		ObservedStateDigest: digest,
		InventoryDigest:     digest,
		NodeCount:           5,
		Prefix:              "k8s",
		Now:                 now,
		TTL:                 DefaultTTL,
	}
}

func TestEnvironmentMutationPlannersBindClosedWorkflowAndTargets(t *testing.T) {
	now := time.Date(2026, 7, 24, 1, 2, 3, 0, time.UTC)
	input := environmentMutationInput(now)

	deploy, err := NewClusterDeploy(input)
	if err != nil {
		t.Fatalf("NewClusterDeploy() error = %v", err)
	}
	if deploy.Action != ActionClusterDeploy || deploy.Target.Kind != "Cluster" || deploy.Target.Name != "cluster" || deploy.Disposition != DispositionActionRequired {
		t.Fatalf("deploy plan = %#v", deploy)
	}
	if got := stepCodes(deploy.Steps); strings.Join(got, ",") != "VAGRANT_UP_PROVISION,VERIFY_CLUSTER" {
		t.Fatalf("deploy steps = %v", got)
	}

	add, err := NewNodeAdd(input)
	if err != nil {
		t.Fatalf("NewNodeAdd() error = %v", err)
	}
	if add.Target.Kind != "Node" || add.Target.Name != "k8s-6" || add.RiskLevel != "R3" || add.Disposition != DispositionActionRequired {
		t.Fatalf("add plan = %#v", add)
	}
	if got := stepCodes(add.Steps); strings.Join(got, ",") != "VAGRANT_UP_NO_PROVISION,VAGRANT_GUEST_BASELINE,KUBESPRAY_FACTS,KUBESPRAY_SCALE,VERIFY_NODE_ADD" {
		t.Fatalf("add steps = %v", got)
	}
	if err := ValidateActionContract(add); err != nil {
		t.Fatalf("ValidateActionContract(add) error = %v", err)
	}

	remove, err := NewNodeRemove(input)
	if err != nil {
		t.Fatalf("NewNodeRemove() error = %v", err)
	}
	if remove.Target.Name != "k8s-5" || remove.RiskLevel != "R2" || remove.Disposition != DispositionActionRequired {
		t.Fatalf("remove plan = %#v", remove)
	}
	if err := ValidateActionContract(remove); err != nil {
		t.Fatalf("ValidateActionContract(remove) error = %v", err)
	}
	recovery, err := NewNodeAddRecovery(input, "operation-"+strings.Repeat("b", 64))
	if err != nil {
		t.Fatalf("NewNodeAddRecovery() error = %v", err)
	}
	if recovery.Action != ActionNodeAddRecovery || recovery.Target.Name != "k8s-5" || recovery.RecoveryOfOperationID == "" {
		t.Fatalf("recovery plan = %#v", recovery)
	}
	if err := ValidateActionContract(recovery); err != nil {
		t.Fatalf("ValidateActionContract(recovery) error = %v", err)
	}
	input.RecoveryNeedsKubespray = true
	evidence, err := NewMaintenanceEvidence(testTopology(t, 5), safeDisruption(t, "k8s-5", "node-5", "boot-5"))
	if err != nil {
		t.Fatal(err)
	}
	input.RecoveryMaintenance = &evidence
	recoveryWithNodeCleanup, err := NewNodeAddRecovery(input, "operation-"+strings.Repeat("c", 64))
	if err != nil {
		t.Fatalf("NewNodeAddRecovery(with node cleanup) error = %v", err)
	}
	if got := stepCodes(recoveryWithNodeCleanup.Steps); strings.Join(got, ",") != "KUBESPRAY_REMOVE_NODE,VAGRANT_DESTROY_NODE_RECOVERY,VERIFY_NODE_ADD_RECOVERY" {
		t.Fatalf("recovery cleanup steps = %v", got)
	}
	if recoveryWithNodeCleanup.Maintenance == nil || recoveryWithNodeCleanup.Basis.DisruptionDigest != evidence.Disruption.Digest {
		t.Fatalf("recover-add disruption evidence = %#v / %q", recoveryWithNodeCleanup.Maintenance, recoveryWithNodeCleanup.Basis.DisruptionDigest)
	}
	if err := ValidateActionContract(recoveryWithNodeCleanup); err != nil {
		t.Fatalf("ValidateActionContract(recovery with node cleanup) error = %v", err)
	}
	tampered := recoveryWithNodeCleanup
	tampered.Basis.DisruptionDigest = ""
	tampered.PlanDigest, _ = tampered.ExpectedDigest()
	tampered.PlanID, _ = tampered.ExpectedID()
	if err := Validate(tampered); err == nil || !strings.Contains(err.Error(), "disruption evidence") {
		t.Fatalf("Validate(recover-add disruption tamper) error = %v", err)
	}
}

func TestEnvironmentMutationPlannersFailClosedForNoOpsAndTopologyMistakes(t *testing.T) {
	now := time.Date(2026, 7, 24, 1, 2, 3, 0, time.UTC)
	input := environmentMutationInput(now)
	input.Observed = vm.List{Machines: []vm.Machine{{Name: "k8s-1", Managed: true, Identity: vm.Identity{LibvirtUUID: "uuid-1"}}}}

	deploy, err := NewClusterDeploy(input)
	if err != nil {
		t.Fatalf("NewClusterDeploy() error = %v", err)
	}
	if deploy.Disposition != DispositionBlocked || !containsString(deploy.Blockers, "CLUSTER_ALREADY_HAS_MANAGED_MACHINES") {
		t.Fatalf("occupied deploy plan = %#v", deploy)
	}

	destroy, err := NewClusterDestroy(EnvironmentMutationInput{EnvironmentID: input.EnvironmentID, ConfigDigest: input.ConfigDigest, ManagedStateDigest: input.ManagedStateDigest, ObservedStateDigest: input.ObservedStateDigest, InventoryDigest: input.InventoryDigest, NodeCount: input.NodeCount, Prefix: input.Prefix, Now: now, TTL: DefaultTTL})
	if err != nil {
		t.Fatalf("NewClusterDestroy(empty) error = %v", err)
	}
	if destroy.Disposition != DispositionNoop || destroy.RiskLevel != "R0" || len(destroy.Steps) != 0 {
		t.Fatalf("empty destroy plan = %#v", destroy)
	}

	wrongAdd, err := NewNodeAdd(EnvironmentMutationInput{EnvironmentID: input.EnvironmentID, ConfigDigest: input.ConfigDigest, ManagedStateDigest: input.ManagedStateDigest, ObservedStateDigest: input.ObservedStateDigest, InventoryDigest: input.InventoryDigest, NodeCount: input.NodeCount, Prefix: input.Prefix, Node: "k8s-5", Now: now, TTL: DefaultTTL})
	if err != nil {
		t.Fatalf("NewNodeAdd(wrong target) error = %v", err)
	}
	if wrongAdd.Disposition != DispositionBlocked || !containsString(wrongAdd.Blockers, "ONLY_NEXT_CONTIGUOUS_WORKER_CAN_BE_ADDED") {
		t.Fatalf("wrong add plan = %#v", wrongAdd)
	}

	wrongRemove, err := NewNodeRemove(EnvironmentMutationInput{EnvironmentID: input.EnvironmentID, ConfigDigest: input.ConfigDigest, ManagedStateDigest: input.ManagedStateDigest, ObservedStateDigest: input.ObservedStateDigest, InventoryDigest: input.InventoryDigest, NodeCount: input.NodeCount, Prefix: input.Prefix, Node: "k8s-3", Now: now, TTL: DefaultTTL})
	if err != nil {
		t.Fatalf("NewNodeRemove(wrong target) error = %v", err)
	}
	if wrongRemove.Disposition != DispositionBlocked || !containsString(wrongRemove.Blockers, "ONLY_HIGHEST_WORKER_CAN_BE_REMOVED") {
		t.Fatalf("wrong remove plan = %#v", wrongRemove)
	}
}

func TestNodeAddRecoveryDisruptionEvidenceMatchesRemoveNodeVariant(t *testing.T) {
	now := time.Date(2026, 8, 15, 1, 2, 3, 0, time.UTC)
	operationID := "operation-" + strings.Repeat("d", 64)

	missing := environmentMutationInput(now)
	missing.RecoveryNeedsKubespray = true
	if _, err := NewNodeAddRecovery(missing, operationID); err == nil || !strings.Contains(err.Error(), "requires immutable disruption evidence") {
		t.Fatalf("NewNodeAddRecovery(missing evidence) error = %v", err)
	}

	evidence, err := NewMaintenanceEvidence(testTopology(t, 5), safeDisruption(t, "k8s-5", "node-5", "boot-5"))
	if err != nil {
		t.Fatal(err)
	}
	unexpected := environmentMutationInput(now)
	unexpected.RecoveryMaintenance = &evidence
	if _, err := NewNodeAddRecovery(unexpected, operationID); err == nil || !strings.Contains(err.Error(), "must not carry disruption evidence") {
		t.Fatalf("NewNodeAddRecovery(unexpected evidence) error = %v", err)
	}
}

func TestClusterDeployAllowsConfigPlaceholdersAfterDestroy(t *testing.T) {
	now := time.Date(2026, 7, 24, 1, 2, 3, 0, time.UTC)
	input := environmentMutationInput(now)
	for index := 1; index <= input.NodeCount; index++ {
		input.Observed.Machines = append(input.Observed.Machines, vm.Machine{
			Name:         fmt.Sprintf("k8s-%d", index),
			Index:        index,
			Expected:     true,
			Managed:      true,
			VagrantState: "not_created",
			LibvirtState: "unknown",
		})
	}
	plan, err := NewClusterDeploy(input)
	if err != nil {
		t.Fatalf("NewClusterDeploy() error = %v", err)
	}
	if plan.Disposition != DispositionActionRequired || len(plan.Blockers) != 0 {
		t.Fatalf("destroyed baseline deploy plan = %#v", plan)
	}
}
