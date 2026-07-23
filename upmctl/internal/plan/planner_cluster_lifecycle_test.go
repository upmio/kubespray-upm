package plan

import (
	"reflect"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

func TestNewClusterLifecycleBindsR3SequenceToValidatedTopology(t *testing.T) {
	input := ClusterLifecycleInput{EnvironmentID: "env-cluster", ConfigDigest: clusterDigest("a"), ManagedStateDigest: clusterDigest("b"), ObservedStateDigest: clusterDigest("c"), Action: ActionClusterRestart, PowerState: "RUNNING", Now: time.Date(2026, 7, 21, 0, 0, 0, 0, time.UTC), Topology: clusterTopology()}
	created, err := NewClusterLifecycle(input)
	if err != nil {
		t.Fatal(err)
	}
	if created.Target.Kind != "Cluster" || created.RiskLevel != "R3" || created.ApprovalScope != "cluster.restart:cluster" || created.Basis.InventoryDigest != input.Topology.InventoryDigest {
		t.Fatalf("cluster plan binding = %#v", created)
	}
	if got, want := created.AffectedResources, []string{"k8s-4", "k8s-3", "k8s-2", "k8s-1", "k8s-1", "k8s-2", "k8s-3", "k8s-4"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("resources = %v, want %v", got, want)
	}
	if err := Validate(created); err != nil {
		t.Fatalf("Validate(cluster plan) = %v", err)
	}
	if err := ValidateActionContract(created); err != nil {
		t.Fatalf("ValidateActionContract(cluster plan) = %v", err)
	}
}

func TestNewClusterLifecycleRejectsMixedPowerStateWithoutActionablePlan(t *testing.T) {
	input := ClusterLifecycleInput{EnvironmentID: "env-cluster", ConfigDigest: clusterDigest("a"), ManagedStateDigest: clusterDigest("b"), ObservedStateDigest: clusterDigest("c"), Action: ActionClusterRestart, PowerState: "MIXED", Now: time.Date(2026, 7, 21, 0, 0, 0, 0, time.UTC), Topology: clusterTopology()}
	created, err := NewClusterLifecycle(input)
	if err != nil || created.Disposition != DispositionBlocked || created.RiskLevel != "R0" || len(created.Steps) != 0 || created.Basis.InventoryDigest != "" {
		t.Fatalf("mixed restart = %#v, err=%v", created, err)
	}
}

func clusterTopology() topology.Binding {
	return topology.Binding{InventoryDigest: clusterDigest("d"), Nodes: []topology.Node{{Name: "k8s-1", Role: topology.RolePrimary}, {Name: "k8s-2", Role: topology.RoleService}, {Name: "k8s-3", Role: topology.RoleWorker}, {Name: "k8s-4", Role: topology.RoleWorker}}}
}
func clusterDigest(character string) string {
	value := ""
	for len(value) < 64 {
		value += character
	}
	return "sha256:" + value
}
