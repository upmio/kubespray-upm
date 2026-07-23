// Package topology validates the deliberately narrow M1 Kubespray role
// topology. It turns a safely parsed generated inventory into the only role
// source accepted by lifecycle mutations; config.rb and node numbers alone
// are never treated as authorization to stop or restart a VM.
package topology

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"

	"github.com/upmio/kubespray-upm/upmctl/internal/inventory"
)

const (
	RolePrimary = "control-plane-etcd-worker"
	RoleService = "upm-service-worker"
	RoleWorker  = "worker"

	MinNodes = 3
	MaxNodes = 8
)

var (
	ErrInventoryDigestInvalid = errors.New("topology: inventory digest is invalid")
	ErrUnsupportedTopology    = errors.New("topology: inventory does not match the M1 fixed topology")
	nodePattern               = regexp.MustCompile(`^k8s-([1-8])$`)
	digestPattern             = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Node is a role decision derived solely from the bound inventory membership.
type Node struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// Binding is the immutable, compact topology proof included in lifecycle
// Plans. InventoryDigest is the semantic inventory digest, not a hash of a
// particular file path or volatile Ansible connection variables.
type Binding struct {
	InventoryDigest string `json:"inventoryDigest"`
	Nodes           []Node `json:"nodes"`
}

// Bind validates M1's only mutation-supported topology:
// k8s-1 is the sole control-plane and etcd member; k8s-2 is the service /
// storage convention node; all later nodes are ordinary workers. Each managed
// node remains a kube_node member because that is how the generated Vagrant
// inventory models the cluster.
func Bind(value inventory.Result) (Binding, error) {
	if !digestPattern.MatchString(value.SemanticDigest) {
		return Binding{}, ErrInventoryDigestInvalid
	}
	if len(value.Nodes) < MinNodes || len(value.Nodes) > MaxNodes {
		return Binding{}, fmt.Errorf("%w: node count must be %d..%d", ErrUnsupportedTopology, MinNodes, MaxNodes)
	}
	nodes := append([]inventory.Node(nil), value.Nodes...)
	sort.Slice(nodes, func(i, j int) bool { return nodeIndex(nodes[i].Name) < nodeIndex(nodes[j].Name) })
	result := Binding{InventoryDigest: value.SemanticDigest, Nodes: make([]Node, 0, len(nodes))}
	for position, item := range nodes {
		index := nodeIndex(item.Name)
		if index == 0 || index != position+1 {
			return Binding{}, fmt.Errorf("%w: inventory nodes must be the consecutive set k8s-1..k8s-N", ErrUnsupportedTopology)
		}
		role, err := expectedRole(item, index)
		if err != nil {
			return Binding{}, err
		}
		result.Nodes = append(result.Nodes, Node{Name: item.Name, Role: role})
	}
	return result, nil
}

func expectedRole(item inventory.Node, index int) (string, error) {
	switch index {
	case 1:
		if !item.KubeControlPlane || !item.Etcd || !item.KubeNode {
			return "", fmt.Errorf("%w: k8s-1 must be the sole kube_control_plane, etcd, and kube_node member", ErrUnsupportedTopology)
		}
		return RolePrimary, nil
	case 2:
		if item.KubeControlPlane || item.Etcd || !item.KubeNode {
			return "", fmt.Errorf("%w: k8s-2 must be only a kube_node member", ErrUnsupportedTopology)
		}
		return RoleService, nil
	default:
		if item.KubeControlPlane || item.Etcd || !item.KubeNode {
			return "", fmt.Errorf("%w: %s must be only an ordinary kube_node member", ErrUnsupportedTopology, item.Name)
		}
		return RoleWorker, nil
	}
}

func nodeIndex(name string) int {
	match := nodePattern.FindStringSubmatch(name)
	if match == nil {
		return 0
	}
	value, err := strconv.Atoi(match[1])
	if err != nil {
		return 0
	}
	return value
}

// Role returns the bound inventory role for one exact M1 node.
func (b Binding) Role(name string) (string, bool) {
	for _, node := range b.Nodes {
		if node.Name == name {
			return node.Role, true
		}
	}
	return "", false
}

// Validate proves that a persisted compact Binding still expresses precisely
// the M1 fixed topology. It cannot prove the inventory was freshly observed;
// callers must compare InventoryDigest with a new inventory.Load result for
// that. It does prevent a schema-valid artifact from changing a role merely by
// editing the human-readable node list.
func Validate(value Binding) error {
	if !digestPattern.MatchString(value.InventoryDigest) {
		return ErrInventoryDigestInvalid
	}
	if len(value.Nodes) < MinNodes || len(value.Nodes) > MaxNodes {
		return fmt.Errorf("%w: node count must be %d..%d", ErrUnsupportedTopology, MinNodes, MaxNodes)
	}
	for index, node := range value.Nodes {
		if node.Name != fmt.Sprintf("k8s-%d", index+1) {
			return fmt.Errorf("%w: binding nodes must be ordered k8s-1..k8s-N", ErrUnsupportedTopology)
		}
		want := RoleWorker
		switch index + 1 {
		case 1:
			want = RolePrimary
		case 2:
			want = RoleService
		}
		if node.Role != want {
			return fmt.Errorf("%w: %s role %q does not match %q", ErrUnsupportedTopology, node.Name, node.Role, want)
		}
	}
	return nil
}
