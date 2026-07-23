package clusterlifecycle

import (
	"reflect"
	"testing"

	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

func TestWorkflowBindsOnlyFixedTopologyOrder(t *testing.T) {
	binding := testBinding()
	for _, test := range []struct {
		action string
		want   []string
	}{
		{ActionStop, []string{"cluster", "k8s-4", "k8s-3", "k8s-2", "k8s-1"}},
		{ActionStart, []string{"cluster", "k8s-1", "k8s-2", "k8s-3", "k8s-4"}},
		{ActionRestart, []string{"cluster", "k8s-4", "k8s-3", "k8s-2", "k8s-1", "k8s-1", "k8s-2", "k8s-3", "k8s-4"}},
	} {
		t.Run(test.action, func(t *testing.T) {
			workflow, err := Workflow(test.action, binding)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(workflow))
			for _, step := range workflow {
				got = append(got, step.Resource)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("resources = %v, want %v", got, test.want)
			}
			if err := Validate(test.action, binding, workflow); err != nil {
				t.Fatalf("Validate() = %v", err)
			}
		})
	}
}

func TestValidateRejectsReorderedOrMutatedClusterWorkflow(t *testing.T) {
	binding := testBinding()
	workflow, err := Workflow(ActionRestart, binding)
	if err != nil {
		t.Fatal(err)
	}
	workflow[1], workflow[2] = workflow[2], workflow[1]
	if err := Validate(ActionRestart, binding, workflow); err == nil {
		t.Fatal("Validate accepted reordered cluster workflow")
	}
}

func testBinding() topology.Binding {
	return topology.Binding{InventoryDigest: "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd", Nodes: []topology.Node{
		{Name: "k8s-1", Role: topology.RolePrimary}, {Name: "k8s-2", Role: topology.RoleService}, {Name: "k8s-3", Role: topology.RoleWorker}, {Name: "k8s-4", Role: topology.RoleWorker},
	}}
}
