package contract

import (
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

func TestRecoverAddPlanSchemaRequiresDisruptionEvidenceOnlyForRemoveNode(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	binding := topology.Binding{InventoryDigest: digest, Nodes: []topology.Node{
		{Name: "k8s-1", Role: topology.RolePrimary},
		{Name: "k8s-2", Role: topology.RoleService},
		{Name: "k8s-3", Role: topology.RoleWorker},
	}}
	safety := disruption.Result{
		Snapshot: disruption.Snapshot{
			Complete:   true,
			TargetNode: disruption.NodeSnapshot{Name: "k8s-3", UID: "node-3", BootID: "boot-3", Ready: true},
			TargetPods: []disruption.PodSnapshot{}, PersistentVolumes: []disruption.PersistentVolumeSnapshot{}, PDBs: []disruption.PDBSnapshot{},
		},
		Findings: []disruption.Finding{}, Safe: true,
	}
	var err error
	safety.Digest, err = disruption.ResultDigest(safety)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := upmplan.NewMaintenanceEvidence(binding, safety)
	if err != nil {
		t.Fatal(err)
	}
	base := upmplan.EnvironmentMutationInput{
		EnvironmentID: "env-recover-schema", ConfigDigest: digest, ManagedStateDigest: digest,
		ObservedStateDigest: digest, InventoryDigest: digest, NodeCount: 3, Prefix: "k8s",
		Now: time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC), TTL: upmplan.DefaultTTL,
	}
	operationID := "operation-" + strings.Repeat("b", 64)

	withRemove := base
	withRemove.RecoveryNeedsKubespray = true
	withRemove.RecoveryMaintenance = &evidence
	bound, err := upmplan.NewNodeAddRecovery(withRemove, operationID)
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "plan.schema.json", bound)
	missingEvidence := asJSONDocument(t, bound).(map[string]any)
	delete(missingEvidence, "maintenance")
	assertSchemaRejects(t, "plan.schema.json", missingEvidence)
	missingDigest := asJSONDocument(t, bound).(map[string]any)
	delete(missingDigest["basis"].(map[string]any), "disruptionDigest")
	assertSchemaRejects(t, "plan.schema.json", missingDigest)

	withoutRemove, err := upmplan.NewNodeAddRecovery(base, operationID)
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "plan.schema.json", withoutRemove)
	unexpected := asJSONDocument(t, withoutRemove).(map[string]any)
	unexpected["maintenance"] = asJSONDocument(t, evidence)
	unexpected["basis"].(map[string]any)["disruptionDigest"] = safety.Digest
	assertSchemaRejects(t, "plan.schema.json", unexpected)
}
