package inventory

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

var expectedFive = []string{"k8s-1", "k8s-2", "k8s-3", "k8s-4", "k8s-5"}

func TestLoadPreferredVagrantInventoryAndExpandGroups(t *testing.T) {
	workspace := t.TempDir()
	preferred := writeInventory(t, workspace, PreferredRelativePath, generatedInventory())
	writeInventory(t, workspace, FallbackRelativePath, "not selected\n")

	result, err := Load(workspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}
	if result.Path != preferred {
		t.Fatalf("Path = %q, want %q", result.Path, preferred)
	}
	if !strings.HasPrefix(result.SemanticDigest, "sha256:") || len(result.SemanticDigest) != 71 {
		t.Fatalf("SemanticDigest = %q", result.SemanticDigest)
	}
	want := []Node{
		{Name: "k8s-1", KubeControlPlane: true, Etcd: true, KubeNode: true},
		{Name: "k8s-2", KubeNode: true},
		{Name: "k8s-3", KubeNode: true},
		{Name: "k8s-4", KubeNode: true},
		{Name: "k8s-5", KubeNode: true},
	}
	if !reflect.DeepEqual(result.Nodes, want) {
		t.Fatalf("Nodes = %#v, want %#v", result.Nodes, want)
	}
}

func TestLoadFallsBackToPrivateVagrantInventory(t *testing.T) {
	workspace := t.TempDir()
	fallback := writeInventory(t, workspace, FallbackRelativePath, generatedInventory())
	result, err := Load(workspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}
	if result.Path != fallback {
		t.Fatalf("Path = %q, want %q", result.Path, fallback)
	}
}

func TestSemanticDigestIgnoresTextOrderCommentsAndHostVariables(t *testing.T) {
	firstWorkspace := t.TempDir()
	writeInventory(t, firstWorkspace, PreferredRelativePath, generatedInventory())
	first, err := Load(firstWorkspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}

	secondWorkspace := t.TempDir()
	writeInventory(t, secondWorkspace, PreferredRelativePath, `
; formatting and connection details are not membership semantics
k8s-5 ansible_host=10.0.0.55 ansible_user=other
k8s-3 ansible_host=10.0.0.53
k8s-1 ansible_host=10.0.0.51
k8s-4 ansible_host=10.0.0.54
k8s-2 ansible_host=10.0.0.52

[kube_node]
k8s-5
k8s-[1:4]
[etcd]
k8s-1
[kube_control_plane]
k8s-[1:1]
[k8s_cluster:children]
kube_node
kube_control_plane
`)
	second, err := Load(secondWorkspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}
	if first.SemanticDigest != second.SemanticDigest {
		t.Fatalf("semantic digests differ: %s != %s", first.SemanticDigest, second.SemanticDigest)
	}
	if !reflect.DeepEqual(first.Nodes, second.Nodes) {
		t.Fatalf("semantic nodes differ: %#v != %#v", first.Nodes, second.Nodes)
	}
}

func TestSemanticDigestChangesWithMembership(t *testing.T) {
	firstWorkspace := t.TempDir()
	writeInventory(t, firstWorkspace, PreferredRelativePath, generatedInventory())
	first, err := Load(firstWorkspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}

	secondWorkspace := t.TempDir()
	changed := strings.Replace(generatedInventory(), "[etcd]\nk8s-[1:1]", "[etcd]\nk8s-[1:2]", 1)
	writeInventory(t, secondWorkspace, PreferredRelativePath, changed)
	second, err := Load(secondWorkspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}
	if first.SemanticDigest == second.SemanticDigest {
		t.Fatalf("membership change did not change digest %s", first.SemanticDigest)
	}
}

func TestLoadRejectsUnsafeInventoryPaths(t *testing.T) {
	t.Run("workspace symlink", func(t *testing.T) {
		realWorkspace := t.TempDir()
		writeInventory(t, realWorkspace, PreferredRelativePath, generatedInventory())
		link := filepath.Join(t.TempDir(), "workspace")
		if err := os.Symlink(realWorkspace, link); err != nil {
			t.Fatal(err)
		}
		_, err := Load(link, expectedFive)
		assertErrorIs(t, err, ErrUnsafe)
	})

	t.Run("file symlink", func(t *testing.T) {
		workspace := t.TempDir()
		target := filepath.Join(t.TempDir(), "inventory")
		if err := os.WriteFile(target, []byte(generatedInventory()), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(workspace, filepath.FromSlash(PreferredRelativePath))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		_, err := Load(workspace, expectedFive)
		assertErrorIs(t, err, ErrUnsafe)
	})

	t.Run("parent symlink", func(t *testing.T) {
		workspace := t.TempDir()
		target := t.TempDir()
		if err := os.WriteFile(filepath.Join(target, "vagrant_ansible_inventory"), []byte(generatedInventory()), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(workspace, "inventory"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(workspace, "inventory", "sample")); err != nil {
			t.Fatal(err)
		}
		_, err := Load(workspace, expectedFive)
		assertErrorIs(t, err, ErrUnsafe)
	})

	t.Run("non regular file", func(t *testing.T) {
		workspace := t.TempDir()
		path := filepath.Join(workspace, filepath.FromSlash(PreferredRelativePath))
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := Load(workspace, expectedFive)
		assertErrorIs(t, err, ErrUnsafe)
	})

	t.Run("oversized file", func(t *testing.T) {
		workspace := t.TempDir()
		writeInventory(t, workspace, PreferredRelativePath, strings.Repeat("#", int(MaxFileSize)+1))
		_, err := Load(workspace, expectedFive)
		assertErrorIs(t, err, ErrUnsafe)
	})
}

func TestLoadDoesNotFallbackFromUnsafePreferredPath(t *testing.T) {
	workspace := t.TempDir()
	writeInventory(t, workspace, FallbackRelativePath, generatedInventory())
	path := filepath.Join(workspace, filepath.FromSlash(PreferredRelativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(workspace, FallbackRelativePath), path); err != nil {
		t.Fatal(err)
	}
	_, err := Load(workspace, expectedFive)
	assertErrorIs(t, err, ErrUnsafe)
}

func TestLoadRejectsMissingInventoryAndInvalidExpectedNodes(t *testing.T) {
	workspace := t.TempDir()
	_, err := Load(workspace, expectedFive)
	assertErrorIs(t, err, ErrNotFound)

	writeInventory(t, workspace, PreferredRelativePath, generatedInventory())
	for name, expected := range map[string][]string{
		"empty":     nil,
		"duplicate": {"k8s-1", "k8s-1"},
		"invalid":   {"node-1"},
		"zero":      {"k8s-0"},
		"too many":  repeatedNodes(maxRangeExpansion + 1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(workspace, expected)
			assertErrorIs(t, err, ErrInvalid)
		})
	}
}

func TestLoadRejectsBinaryInventory(t *testing.T) {
	for name, contents := range map[string][]byte{
		"nul":          append([]byte(generatedInventory()), 0),
		"invalid utf8": append([]byte(generatedInventory()), 0xff),
	} {
		t.Run(name, func(t *testing.T) {
			workspace := t.TempDir()
			path := filepath.Join(workspace, filepath.FromSlash(PreferredRelativePath))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, contents, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(workspace, expectedFive)
			assertErrorIs(t, err, ErrInvalid)
		})
	}
}

func TestLoadRejectsInvalidManagedMembership(t *testing.T) {
	tests := map[string]string{
		"duplicate host":      strings.Replace(generatedInventory(), "k8s-2 ansible_host", "k8s-1 ansible_host=duplicate\nk8s-2 ansible_host", 1),
		"unknown host":        strings.Replace(generatedInventory(), "k8s-5 ansible_host", "k8s-9 ansible_host=unknown\nk8s-5 ansible_host", 1),
		"unknown role node":   strings.Replace(generatedInventory(), "k8s-[1:5]", "k8s-[1:6]", 1),
		"duplicate role node": strings.Replace(generatedInventory(), "[kube_node]\nk8s-[1:5]", "[kube_node]\nk8s-[1:5]\nk8s-3", 1),
		"repeated role group": strings.Replace(generatedInventory(), "[k8s_cluster:children]", "[kube_node]\nk8s-1\n[k8s_cluster:children]", 1),
		"missing host":        strings.Replace(generatedInventory(), "k8s-5 ansible_host=192.0.2.15 ansible_port=22 ansible_user=vagrant\n", "", 1),
		"missing membership":  strings.Replace(generatedInventory(), "k8s-[1:5]", "k8s-[1:4]", 1),
		"missing role group":  strings.Replace(generatedInventory(), "[etcd]\nk8s-[1:1]\n", "", 1),
		"reverse range":       strings.Replace(generatedInventory(), "k8s-[1:5]", "k8s-[5:1]", 1),
		"non node member":     strings.Replace(generatedInventory(), "k8s-[1:5]", "workers", 1),
		"malformed section":   strings.Replace(generatedInventory(), "[etcd]", "[etcd", 1),
	}
	for name, contents := range tests {
		t.Run(name, func(t *testing.T) {
			workspace := t.TempDir()
			writeInventory(t, workspace, PreferredRelativePath, contents)
			_, err := Load(workspace, expectedFive)
			assertErrorIs(t, err, ErrInvalid)
		})
	}
}

func TestLoadAcceptsAllSectionAndExpandedMembers(t *testing.T) {
	workspace := t.TempDir()
	writeInventory(t, workspace, PreferredRelativePath, `
[all]
k8s-3 ansible_host=192.0.2.13
k8s-1 ansible_host=192.0.2.11
k8s-2 ansible_host=192.0.2.12

[kube_control_plane]
k8s-1
[etcd]
k8s-1
[kube_node]
k8s-1
k8s-2
k8s-3

[all:vars]
ansible_user=vagrant
`)
	result, err := Load(workspace, []string{"k8s-3", "k8s-1", "k8s-2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{result.Nodes[0].Name, result.Nodes[1].Name, result.Nodes[2].Name}; !reflect.DeepEqual(got, []string{"k8s-1", "k8s-2", "k8s-3"}) {
		t.Fatalf("node order = %#v", got)
	}
}

func TestAddNodeAtomicallyClonesTailHostAndExpandsKubeNodeRange(t *testing.T) {
	workspace := t.TempDir()
	runtimePaths := runtimePathsForTest(t)
	path := writeInventory(t, workspace, PreferredRelativePath, generatedInventory())
	before, err := Load(workspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	mutation, err := AddNode(AddNodeInput{
		Workspace: workspace, ExpectedNodes: expectedFive, Target: "k8s-6",
		AnsibleHost: "192.0.2.66", AnsiblePort: 2222, InternalIP: "192.0.2.16",
		ExpectedSemanticDigest: before.SemanticDigest, RuntimePaths: runtimePaths,
	})
	if err != nil {
		t.Fatal(err)
	}
	if mutation.Before.SemanticDigest != before.SemanticDigest || mutation.After.Path != path {
		t.Fatalf("mutation evidence = %#v", mutation)
	}
	if len(mutation.After.Nodes) != 6 || mutation.After.Nodes[5].Name != "k8s-6" || !mutation.After.Nodes[5].KubeNode {
		t.Fatalf("after nodes = %#v", mutation.After.Nodes)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(contents)
	if !strings.Contains(text, "k8s-6 ansible_host=192.0.2.66 ansible_port=2222 ansible_user=vagrant") {
		t.Fatalf("new host declaration missing: %s", text)
	}
	if !strings.Contains(text, "[kube_node]\nk8s-[1:6]") {
		t.Fatalf("kube_node range was not expanded: %s", text)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("permissions changed: info=%v err=%v", info, err)
	}
}

func TestAddNodeRejectsDigestDriftWithoutMutation(t *testing.T) {
	workspace := t.TempDir()
	runtimePaths := runtimePathsForTest(t)
	path := writeInventory(t, workspace, PreferredRelativePath, generatedInventory())
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = AddNode(AddNodeInput{
		Workspace: workspace, ExpectedNodes: expectedFive, Target: "k8s-6",
		AnsibleHost: "192.0.2.66", AnsiblePort: 22, InternalIP: "192.0.2.16",
		ExpectedSemanticDigest: "sha256:" + strings.Repeat("a", 64), RuntimePaths: runtimePaths,
	})
	assertErrorIs(t, err, ErrDigestMismatch)
	current, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(current, original) {
		t.Fatal("digest rejection changed inventory")
	}
}

func TestAddNodeRejectsExistingTargetAndUnsafeAddresses(t *testing.T) {
	workspace := t.TempDir()
	runtimePaths := runtimePathsForTest(t)
	writeInventory(t, workspace, PreferredRelativePath, generatedInventory())
	before, err := Load(workspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}
	cases := []AddNodeInput{
		{Workspace: workspace, ExpectedNodes: expectedFive, Target: "k8s-5", AnsibleHost: "192.0.2.66", AnsiblePort: 22, InternalIP: "192.0.2.16", ExpectedSemanticDigest: before.SemanticDigest, RuntimePaths: runtimePaths},
		{Workspace: workspace, ExpectedNodes: expectedFive, Target: "k8s-6", AnsibleHost: "not-an-ip", AnsiblePort: 22, InternalIP: "192.0.2.16", ExpectedSemanticDigest: before.SemanticDigest, RuntimePaths: runtimePaths},
	}
	for index, input := range cases {
		if _, err := AddNode(input); err == nil {
			t.Fatalf("case %d unexpectedly succeeded", index)
		}
	}
}

func TestRuntimePathsFromEnvironmentRejectsUncontrolledDirectories(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home", "operator")
	vagrantHome := filepath.Join(home, ".vagrant.d")
	otherVagrantHome := filepath.Join(root, "other-vagrant-home")
	for _, path := range []string{vagrantHome, otherVagrantHome} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tests := map[string][]string{
		"missing HOME":           {"VAGRANT_HOME=" + vagrantHome},
		"duplicate HOME":         {"HOME=" + home, "HOME=" + home, "VAGRANT_HOME=" + vagrantHome},
		"arbitrary Vagrant home": {"HOME=" + home, "VAGRANT_HOME=" + otherVagrantHome},
	}
	for name, environment := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := RuntimePathsFromEnvironment(environment)
			assertErrorIs(t, err, ErrMutationUnsafe)
		})
	}
}

func TestRemoveNodeSupportsPublishedAndUnpublishedRecoveryStates(t *testing.T) {
	workspace := t.TempDir()
	runtimePaths := runtimePathsForTest(t)
	path := writeInventory(t, workspace, PreferredRelativePath, generatedInventory())
	before, err := Load(workspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}
	noOp, err := RemoveNode(RemoveNodeInput{Workspace: workspace, ExpectedNodes: expectedFive, Target: "k8s-6", ExpectedSemanticDigest: before.SemanticDigest})
	if err != nil {
		t.Fatal(err)
	}
	if noOp.Before.SemanticDigest != noOp.After.SemanticDigest {
		t.Fatalf("unpublished recovery changed digest: %#v", noOp)
	}
	added, err := AddNode(AddNodeInput{Workspace: workspace, ExpectedNodes: expectedFive, Target: "k8s-6", AnsibleHost: "192.0.2.66", AnsiblePort: 22, InternalIP: "192.0.2.16", ExpectedSemanticDigest: before.SemanticDigest, RuntimePaths: runtimePaths})
	if err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveNode(RemoveNodeInput{Workspace: workspace, ExpectedNodes: expectedAfterNames(), Target: "k8s-6", ExpectedSemanticDigest: added.After.SemanticDigest})
	if err != nil {
		t.Fatal(err)
	}
	if len(removed.After.Nodes) != 5 || removed.After.Nodes[4].Name != "k8s-5" {
		t.Fatalf("removed nodes = %#v", removed.After.Nodes)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(contents), "k8s-6 ") || !strings.Contains(string(contents), "[kube_node]\nk8s-[1:5]") {
		t.Fatalf("target was not removed: %s", contents)
	}
}

func TestPrepareRemoveNodeRendersWithoutPublishing(t *testing.T) {
	workspace := t.TempDir()
	runtimePaths := runtimePathsForTest(t)
	path := writeInventory(t, workspace, PreferredRelativePath, generatedInventory())
	before, err := Load(workspace, expectedFive)
	if err != nil {
		t.Fatal(err)
	}
	added, err := AddNode(AddNodeInput{Workspace: workspace, ExpectedNodes: expectedFive, Target: "k8s-6", AnsibleHost: "192.0.2.66", AnsiblePort: 22, InternalIP: "192.0.2.16", ExpectedSemanticDigest: before.SemanticDigest, RuntimePaths: runtimePaths})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareRemoveNode(RemoveNodeInput{Workspace: workspace, ExpectedNodes: expectedAfterNames(), Target: "k8s-6", ExpectedSemanticDigest: added.After.SemanticDigest})
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(current, prepared.BeforeBytes) {
		t.Fatal("PrepareRemoveNode mutated the canonical inventory")
	}
	if bytes.Equal(prepared.BeforeBytes, prepared.AfterBytes) || strings.Contains(string(prepared.AfterBytes), "k8s-6 ") {
		t.Fatalf("prepared inventory did not remove the target: %s", prepared.AfterBytes)
	}
	if prepared.Path != path || prepared.Mode.Perm() != 0o600 || len(prepared.After.Nodes) != 5 {
		t.Fatalf("prepared mutation = %#v", prepared)
	}
}

func expectedAfterNames() []string {
	return []string{"k8s-1", "k8s-2", "k8s-3", "k8s-4", "k8s-5", "k8s-6"}
}

func generatedInventory() string {
	return `# Generated by Vagrant
k8s-1 ansible_host=192.0.2.11 ansible_port=22 ansible_user=vagrant
k8s-2 ansible_host=192.0.2.12 ansible_port=22 ansible_user=vagrant
k8s-3 ansible_host=192.0.2.13 ansible_port=22 ansible_user=vagrant
k8s-4 ansible_host=192.0.2.14 ansible_port=22 ansible_user=vagrant
k8s-5 ansible_host=192.0.2.15 ansible_port=22 ansible_user=vagrant

[etcd]
k8s-[1:1]
[kube_control_plane]
k8s-[1:1]
[kube_node]
k8s-[1:5]
[k8s_cluster:children]
kube_control_plane
kube_node
`
}

func writeInventory(t *testing.T, workspace, relative, contents string) string {
	t.Helper()
	path := filepath.Join(workspace, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertErrorIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want errors.Is(_, %v)", err, target)
	}
}

func repeatedNodes(count int) []string {
	result := make([]string, 0, count)
	for index := 1; index <= count; index++ {
		result = append(result, "k8s-"+strconv.Itoa(index))
	}
	return result
}

func runtimePathsForTest(t *testing.T) RuntimePaths {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home", "operator")
	vagrantHome := filepath.Join(home, ".vagrant.d")
	if err := os.MkdirAll(vagrantHome, 0o700); err != nil {
		t.Fatal(err)
	}
	paths, err := RuntimePathsFromEnvironment([]string{"HOME=" + home, "VAGRANT_HOME=" + vagrantHome})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}
