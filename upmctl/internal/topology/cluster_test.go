package topology

import (
	"errors"
	"reflect"
	"testing"
)

func TestClusterLifecycleOrdersAreDerivedOnlyFromValidatedBinding(t *testing.T) {
	binding := Binding{
		InventoryDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Nodes: []Node{
			{Name: "k8s-1", Role: RolePrimary},
			{Name: "k8s-2", Role: RoleService},
			{Name: "k8s-3", Role: RoleWorker},
			{Name: "k8s-4", Role: RoleWorker},
			{Name: "k8s-5", Role: RoleWorker},
		},
	}

	stop, err := ClusterStopOrder(binding)
	if err != nil {
		t.Fatalf("ClusterStopOrder() error = %v", err)
	}
	if got, want := clusterNodeNames(stop), []string{"k8s-5", "k8s-4", "k8s-3", "k8s-2", "k8s-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stop order = %v, want %v", got, want)
	}
	if stop[len(stop)-1].Role != RolePrimary {
		t.Fatalf("stop must leave the sole control-plane/etcd node last: %#v", stop)
	}

	start, err := ClusterStartOrder(binding)
	if err != nil {
		t.Fatalf("ClusterStartOrder() error = %v", err)
	}
	if got, want := clusterNodeNames(start), []string{"k8s-1", "k8s-2", "k8s-3", "k8s-4", "k8s-5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("start order = %v, want %v", got, want)
	}
	if start[0].Role != RolePrimary || start[1].Role != RoleService {
		t.Fatalf("start must begin primary then service node: %#v", start)
	}

	restart, err := ClusterRestartSequence(binding)
	if err != nil {
		t.Fatalf("ClusterRestartSequence() error = %v", err)
	}
	if !reflect.DeepEqual(clusterNodeNames(restart.Stop), clusterNodeNames(stop)) || !reflect.DeepEqual(clusterNodeNames(restart.Start), clusterNodeNames(start)) {
		t.Fatalf("restart sequence = %#v, want stop then start", restart)
	}
}

func TestClusterLifecycleOrdersFailClosedForAnyNonM1Topology(t *testing.T) {
	invalid := Binding{
		InventoryDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Nodes: []Node{
			{Name: "k8s-1", Role: RolePrimary},
			{Name: "k8s-2", Role: RoleWorker},
			{Name: "k8s-3", Role: RoleWorker},
		},
	}
	for name, build := range map[string]func(Binding) ([]Node, error){
		"stop":  ClusterStopOrder,
		"start": ClusterStartOrder,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := build(invalid); !errors.Is(err, ErrUnsupportedTopology) {
				t.Fatalf("order error = %v, want ErrUnsupportedTopology", err)
			}
		})
	}
	if _, err := ClusterRestartSequence(invalid); !errors.Is(err, ErrUnsupportedTopology) {
		t.Fatalf("restart sequence error = %v, want ErrUnsupportedTopology", err)
	}
}

func TestClusterLifecycleOrderNeverReturnsBindingBackingStorage(t *testing.T) {
	binding := Binding{
		InventoryDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Nodes:           []Node{{Name: "k8s-1", Role: RolePrimary}, {Name: "k8s-2", Role: RoleService}, {Name: "k8s-3", Role: RoleWorker}},
	}
	start, err := ClusterStartOrder(binding)
	if err != nil {
		t.Fatal(err)
	}
	start[0].Name = "mutated"
	if binding.Nodes[0].Name != "k8s-1" {
		t.Fatalf("returned order aliases immutable binding: %#v", binding)
	}
}

func clusterNodeNames(nodes []Node) []string {
	result := make([]string, 0, len(nodes))
	for _, node := range nodes {
		result = append(result, node.Name)
	}
	return result
}
