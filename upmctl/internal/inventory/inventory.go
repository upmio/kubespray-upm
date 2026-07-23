// Package inventory safely reads the Vagrant-generated Ansible inventory and
// projects only the Kubernetes role membership needed by upmctl.
//
// The package never invokes Ansible, Python, a shell, or any other external
// command. Inventory host variables are deliberately excluded from the
// semantic digest: the digest binds the normalized node and role membership,
// not volatile connection details or textual formatting.
package inventory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
)

const (
	// MaxFileSize bounds inventory input before it is read into memory.
	MaxFileSize int64 = 1 << 20

	PreferredRelativePath = "inventory/sample/vagrant_ansible_inventory"
	FallbackRelativePath  = ".vagrant/provisioners/ansible/inventory/vagrant_ansible_inventory"
	semanticVersion       = "upmctl.inventory-membership/v1"
)

var (
	ErrNotFound = errors.New("inventory not found")
	ErrUnsafe   = errors.New("unsafe inventory")
	ErrInvalid  = errors.New("invalid inventory")
)

// Node is one managed node's normalized Kubespray membership.
type Node struct {
	Name             string `json:"name"`
	KubeControlPlane bool   `json:"kubeControlPlane"`
	Etcd             bool   `json:"etcd"`
	KubeNode         bool   `json:"kubeNode"`
}

// Result is a safe inventory projection. Path identifies the selected source;
// SemanticDigest binds only Version and Nodes.
type Result struct {
	Path           string `json:"path"`
	SemanticDigest string `json:"semanticDigest"`
	Nodes          []Node `json:"nodes"`
}

type semanticValue struct {
	Version string `json:"version"`
	Nodes   []Node `json:"nodes"`
}

// Load selects the preferred generated inventory, falling back to Vagrant's
// private generated path only when the preferred path is safely absent.
// expectedNodes is the complete managed Vagrant node set and must contain
// unique canonical k8s-N names.
func Load(workspace string, expectedNodes []string) (Result, error) {
	expected, err := validateExpectedNodes(expectedNodes)
	if err != nil {
		return Result{}, err
	}

	root, err := safeWorkspace(workspace)
	if err != nil {
		return Result{}, err
	}

	path, contents, err := selectAndRead(root)
	if err != nil {
		return Result{}, err
	}

	nodes, err := parse(contents, expected)
	if err != nil {
		return Result{}, fmt.Errorf("%w: parse %s: %v", ErrInvalid, path, err)
	}
	digest, err := upmdigest.Sum(semanticValue{Version: semanticVersion, Nodes: nodes})
	if err != nil {
		return Result{}, fmt.Errorf("%w: digest inventory membership: %v", ErrInvalid, err)
	}
	return Result{Path: path, SemanticDigest: digest, Nodes: nodes}, nil
}

func validateExpectedNodes(names []string) (map[string]struct{}, error) {
	if len(names) == 0 {
		return nil, fmt.Errorf("%w: expected managed nodes are required", ErrInvalid)
	}
	if len(names) > maxRangeExpansion {
		return nil, fmt.Errorf("%w: expected managed node set exceeds %d entries", ErrInvalid, maxRangeExpansion)
	}
	expected := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, ok := nodeIndex(name); !ok {
			return nil, fmt.Errorf("%w: expected node %q must match k8s-N", ErrInvalid, name)
		}
		if _, exists := expected[name]; exists {
			return nil, fmt.Errorf("%w: duplicate expected node %q", ErrInvalid, name)
		}
		expected[name] = struct{}{}
	}
	return expected, nil
}

func safeWorkspace(workspace string) (string, error) {
	if workspace == "" {
		return "", fmt.Errorf("%w: workspace is required", ErrUnsafe)
	}
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("%w: resolve workspace: %v", ErrUnsafe, err)
	}
	absolute = filepath.Clean(absolute)
	info, err := os.Lstat(absolute)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: workspace does not exist", ErrNotFound)
		}
		return "", fmt.Errorf("%w: inspect workspace: %v", ErrUnsafe, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%w: workspace must be a real directory", ErrUnsafe)
	}
	return absolute, nil
}

func selectAndRead(workspace string) (string, []byte, error) {
	for _, relative := range []string{PreferredRelativePath, FallbackRelativePath} {
		path := filepath.Join(workspace, filepath.FromSlash(relative))
		contents, found, err := safeReadCandidate(workspace, path)
		if err != nil {
			return "", nil, err
		}
		if found {
			return path, contents, nil
		}
	}
	return "", nil, fmt.Errorf("%w: neither %s nor %s exists", ErrNotFound, PreferredRelativePath, FallbackRelativePath)
}

func sortNodes(nodes []Node) {
	sort.Slice(nodes, func(i, j int) bool {
		left, _ := nodeIndex(nodes[i].Name)
		right, _ := nodeIndex(nodes[j].Name)
		return left < right
	})
}
