package topology

import (
	"errors"
	"strings"
	"testing"

	"github.com/upmio/kubespray-upm/upmctl/internal/inventory"
)

const fixtureDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestBindAcceptsOnlyFixedM1Topology(t *testing.T) {
	bound, err := Bind(validInventory(5))
	if err != nil {
		t.Fatal(err)
	}
	if bound.InventoryDigest != fixtureDigest || len(bound.Nodes) != 5 {
		t.Fatalf("binding = %#v", bound)
	}
	for name, want := range map[string]string{
		"k8s-1": RolePrimary, "k8s-2": RoleService, "k8s-3": RoleWorker, "k8s-5": RoleWorker,
	} {
		if got, ok := bound.Role(name); !ok || got != want {
			t.Fatalf("Role(%q) = %q/%t, want %q/true", name, got, ok, want)
		}
	}
	if _, ok := bound.Role("k8s-6"); ok {
		t.Fatal("unexpected role for absent node")
	}
}

func TestBindRejectsAnythingOtherThanFixedM1Topology(t *testing.T) {
	tests := []struct {
		name string
		edit func(*inventory.Result)
		want error
	}{
		{"invalid digest", func(value *inventory.Result) { value.SemanticDigest = "bad" }, ErrInventoryDigestInvalid},
		{"not enough nodes", func(value *inventory.Result) { value.Nodes = value.Nodes[:2] }, ErrUnsupportedTopology},
		{"non consecutive", func(value *inventory.Result) { value.Nodes[2].Name = "k8s-4" }, ErrUnsupportedTopology},
		{"second control plane", func(value *inventory.Result) { value.Nodes[1].KubeControlPlane = true }, ErrUnsupportedTopology},
		{"second etcd", func(value *inventory.Result) { value.Nodes[1].Etcd = true }, ErrUnsupportedTopology},
		{"primary misses etcd", func(value *inventory.Result) { value.Nodes[0].Etcd = false }, ErrUnsupportedTopology},
		{"worker misses kube node", func(value *inventory.Result) { value.Nodes[2].KubeNode = false }, ErrUnsupportedTopology},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := validInventory(4)
			test.edit(&value)
			_, err := Bind(value)
			if !errors.Is(err, test.want) {
				t.Fatalf("Bind() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestBindRejectsDuplicateAndOutOfRangeNames(t *testing.T) {
	for _, nodes := range [][]inventory.Node{
		{{Name: "k8s-1", KubeControlPlane: true, Etcd: true, KubeNode: true}, {Name: "k8s-2", KubeNode: true}, {Name: "k8s-2", KubeNode: true}},
		{{Name: "k8s-1", KubeControlPlane: true, Etcd: true, KubeNode: true}, {Name: "k8s-2", KubeNode: true}, {Name: "k8s-9", KubeNode: true}},
	} {
		_, err := Bind(inventory.Result{SemanticDigest: fixtureDigest, Nodes: nodes})
		if !errors.Is(err, ErrUnsupportedTopology) || !strings.Contains(err.Error(), "topology") {
			t.Fatalf("Bind() error = %v", err)
		}
	}
}

func TestValidatePersistsOnlyTheFixedRoleProjection(t *testing.T) {
	bound, err := Bind(validInventory(3))
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(bound); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	bound.Nodes[2].Role = RoleService
	if err := Validate(bound); !errors.Is(err, ErrUnsupportedTopology) {
		t.Fatalf("Validate(role drift) = %v", err)
	}
}

func validInventory(count int) inventory.Result {
	nodes := make([]inventory.Node, 0, count)
	for index := 1; index <= count; index++ {
		node := inventory.Node{Name: "k8s-" + string(rune('0'+index)), KubeNode: true}
		if index == 1 {
			node.KubeControlPlane, node.Etcd = true, true
		}
		nodes = append(nodes, node)
	}
	return inventory.Result{SemanticDigest: fixtureDigest, Nodes: nodes}
}
