package inventory

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
)

// AddNodeInput describes the only inventory mutation currently allowed by
// upmctl. It is intentionally derived from the already-admitted node.add
// Plan; callers cannot select an arbitrary inventory path or role topology.
type AddNodeInput struct {
	Workspace              string
	ExpectedNodes          []string
	Target                 string
	AnsibleHost            string
	AnsiblePort            int
	InternalIP             string
	ExpectedSemanticDigest string
	RuntimePaths           RuntimePaths
}

// RuntimePaths is the closed local-account path binding used while rendering
// generated Ansible host variables. Its fields are intentionally private:
// callers must derive it from the same allowlisted mutation environment that
// is used by the fixed Vagrant and Kubespray executors.
type RuntimePaths struct {
	home        string
	vagrantHome string
}

// RuntimePathsFromEnvironment accepts the already-controlled executor
// environment and extracts only HOME and VAGRANT_HOME. Both directories must
// be real, canonical directories, and VAGRANT_HOME is fixed beneath HOME so a
// caller cannot redirect inventory credentials to an arbitrary path.
func RuntimePathsFromEnvironment(environment []string) (RuntimePaths, error) {
	values := make(map[string]string, 2)
	for _, entry := range environment {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || (key != "HOME" && key != "VAGRANT_HOME") {
			continue
		}
		if _, duplicate := values[key]; duplicate {
			return RuntimePaths{}, fmt.Errorf("%w: mutation environment contains duplicate %s", ErrMutationUnsafe, key)
		}
		values[key] = value
	}
	home, err := canonicalRuntimeDirectory(values["HOME"])
	if err != nil {
		return RuntimePaths{}, fmt.Errorf("%w: HOME is invalid: %v", ErrMutationUnsafe, err)
	}
	vagrantHome, err := canonicalRuntimeDirectory(values["VAGRANT_HOME"])
	if err != nil {
		return RuntimePaths{}, fmt.Errorf("%w: VAGRANT_HOME is invalid: %v", ErrMutationUnsafe, err)
	}
	if vagrantHome != filepath.Join(home, ".vagrant.d") {
		return RuntimePaths{}, fmt.Errorf("%w: VAGRANT_HOME is not the fixed directory beneath HOME", ErrMutationUnsafe)
	}
	return RuntimePaths{home: home, vagrantHome: vagrantHome}, nil
}

// Mutation is the durable evidence returned after an atomic inventory
// replacement and strict read-back.
type Mutation struct {
	Path   string
	Before Result
	After  Result
}

// PreparedMutation is the exact, read-only rendering of an allowlisted
// inventory change. It lets the node-recovery publication module stage a
// multi-file roll-forward transaction without changing the canonical
// inventory before the publication manifest is durable.
type PreparedMutation struct {
	Path        string
	Mode        os.FileMode
	BeforeBytes []byte
	AfterBytes  []byte
	Before      Result
	After       Result
}

// RemoveNodeInput describes the inverse of AddNode for a recovery workflow.
// ExpectedNodes is the topology currently present in the generated inventory;
// it may already exclude Target when the failed add stopped before the
// inventory publication boundary.
type RemoveNodeInput struct {
	Workspace              string
	ExpectedNodes          []string
	Target                 string
	ExpectedSemanticDigest string
}

var (
	ErrDigestMismatch = errors.New("inventory digest does not match the admitted Plan")
	ErrMutationUnsafe = errors.New("inventory mutation is unsafe")
)

var inventoryDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// AddNode appends the next contiguous tail worker to Vagrant's generated
// inventory. It verifies the semantic digest before editing, preserves file
// permissions, performs an identity/content checked atomic replacement, and
// parses the result with the expanded expected topology before returning.
//
// This is not a general INI editor. It only changes the exact generated
// host/group structures emitted by the Kubespray Vagrant workflow.
func AddNode(input AddNodeInput) (Mutation, error) {
	if err := validateAddInput(input); err != nil {
		return Mutation{}, err
	}
	root, err := safeWorkspace(input.Workspace)
	if err != nil {
		return Mutation{}, err
	}
	path, original, err := selectAndRead(root)
	if err != nil {
		return Mutation{}, err
	}
	beforeInfo, err := os.Lstat(path)
	if err != nil || beforeInfo.Mode()&os.ModeSymlink != 0 || !beforeInfo.Mode().IsRegular() {
		return Mutation{}, fmt.Errorf("%w: inventory identity is not a regular file", ErrMutationUnsafe)
	}
	before, err := resultForContents(path, original, input.ExpectedNodes)
	if err != nil {
		return Mutation{}, err
	}
	if before.SemanticDigest != input.ExpectedSemanticDigest {
		return Mutation{}, fmt.Errorf("%w: got %s, want %s", ErrDigestMismatch, before.SemanticDigest, input.ExpectedSemanticDigest)
	}

	updated, err := addNodeContents(original, input)
	if err != nil {
		return Mutation{}, err
	}
	if bytes.Equal(original, updated) {
		return Mutation{}, fmt.Errorf("%w: generated inventory was not changed", ErrMutationUnsafe)
	}
	if err := atomicReplace(path, beforeInfo, original, updated); err != nil {
		return Mutation{}, err
	}
	after, err := Load(root, expectedAfter(input.ExpectedNodes, input.Target))
	if err != nil {
		return Mutation{}, fmt.Errorf("%w: strict read-back failed: %v", ErrMutationUnsafe, err)
	}
	if after.Path != path {
		return Mutation{}, fmt.Errorf("%w: inventory source changed during replacement", ErrMutationUnsafe)
	}
	return Mutation{Path: path, Before: before, After: after}, nil
}

// RemoveNode removes one admitted tail worker from the generated inventory.
// If the target was never published (the normal interrupted-after-VM case),
// the operation is a strict, audited no-op after proving the current digest.
func RemoveNode(input RemoveNodeInput) (Mutation, error) {
	prepared, err := PrepareRemoveNode(input)
	if err != nil {
		return Mutation{}, err
	}
	if bytes.Equal(prepared.BeforeBytes, prepared.AfterBytes) {
		return Mutation{Path: prepared.Path, Before: prepared.Before, After: prepared.After}, nil
	}
	beforeInfo, err := os.Lstat(prepared.Path)
	if err != nil || beforeInfo.Mode()&os.ModeSymlink != 0 || !beforeInfo.Mode().IsRegular() || beforeInfo.Mode().Perm() != prepared.Mode.Perm() {
		return Mutation{}, fmt.Errorf("%w: inventory identity changed before replacement", ErrMutationUnsafe)
	}
	if err := atomicReplace(prepared.Path, beforeInfo, prepared.BeforeBytes, prepared.AfterBytes); err != nil {
		return Mutation{}, err
	}
	after, err := Load(input.Workspace, expectedWithoutTarget(input.ExpectedNodes, input.Target))
	if err != nil {
		return Mutation{}, fmt.Errorf("%w: strict read-back failed: %v", ErrMutationUnsafe, err)
	}
	return Mutation{Path: prepared.Path, Before: prepared.Before, After: after}, nil
}

// PrepareRemoveNode validates and renders the exact tail-worker removal but
// performs no write. The returned bytes remain bound to the admitted semantic
// digest and are suitable only for compare-and-swap publication.
func PrepareRemoveNode(input RemoveNodeInput) (PreparedMutation, error) {
	if err := validateRemoveInput(input); err != nil {
		return PreparedMutation{}, err
	}
	root, err := safeWorkspace(input.Workspace)
	if err != nil {
		return PreparedMutation{}, err
	}
	path, original, err := selectAndRead(root)
	if err != nil {
		return PreparedMutation{}, err
	}
	beforeInfo, err := os.Lstat(path)
	if err != nil || beforeInfo.Mode()&os.ModeSymlink != 0 || !beforeInfo.Mode().IsRegular() {
		return PreparedMutation{}, fmt.Errorf("%w: inventory identity is not a regular file", ErrMutationUnsafe)
	}
	before, err := resultForContents(path, original, input.ExpectedNodes)
	if err != nil {
		return PreparedMutation{}, err
	}
	if before.SemanticDigest != input.ExpectedSemanticDigest {
		return PreparedMutation{}, fmt.Errorf("%w: got %s, want %s", ErrDigestMismatch, before.SemanticDigest, input.ExpectedSemanticDigest)
	}
	targetIndex, validTarget := nodeIndex(input.Target)
	if !validTarget {
		return PreparedMutation{}, fmt.Errorf("%w: target is not a canonical node", ErrMutationUnsafe)
	}
	targetPresent := false
	for _, node := range input.ExpectedNodes {
		if node == input.Target {
			targetPresent = true
		}
	}
	if targetPresent && targetIndex != len(input.ExpectedNodes) {
		return PreparedMutation{}, fmt.Errorf("%w: target must be the highest inventory node", ErrMutationUnsafe)
	}
	if !targetPresent {
		return PreparedMutation{Path: path, Mode: beforeInfo.Mode().Perm(), BeforeBytes: original, AfterBytes: append([]byte(nil), original...), Before: before, After: before}, nil
	}
	updated, err := removeNodeContents(original, input.Target, targetIndex, len(input.ExpectedNodes))
	if err != nil {
		return PreparedMutation{}, err
	}
	if bytes.Equal(original, updated) {
		return PreparedMutation{}, fmt.Errorf("%w: target declaration was not removed", ErrMutationUnsafe)
	}
	after, err := resultForContents(path, updated, expectedWithoutTarget(input.ExpectedNodes, input.Target))
	if err != nil {
		return PreparedMutation{}, fmt.Errorf("%w: rendered inventory failed strict validation: %v", ErrMutationUnsafe, err)
	}
	return PreparedMutation{Path: path, Mode: beforeInfo.Mode().Perm(), BeforeBytes: original, AfterBytes: updated, Before: before, After: after}, nil
}

func expectedWithoutTarget(expected []string, target string) []string {
	result := make([]string, 0, len(expected))
	for _, name := range expected {
		if name != target {
			result = append(result, name)
		}
	}
	return result
}

func validateAddInput(input AddNodeInput) error {
	if input.Workspace == "" || !filepath.IsAbs(input.Workspace) || filepath.Clean(input.Workspace) != input.Workspace {
		return fmt.Errorf("%w: workspace must be an absolute clean path", ErrMutationUnsafe)
	}
	if _, err := validateExpectedNodes(input.ExpectedNodes); err != nil {
		return err
	}
	if len(input.ExpectedNodes) < 3 || len(input.ExpectedNodes) >= 8 {
		return fmt.Errorf("%w: current topology must contain 3..7 nodes", ErrMutationUnsafe)
	}
	max := 0
	for _, name := range input.ExpectedNodes {
		index, _ := nodeIndex(name)
		if index > max {
			max = index
		}
	}
	if input.Target != "k8s-"+strconv.Itoa(max+1) || max != len(input.ExpectedNodes) {
		return fmt.Errorf("%w: target must be the next contiguous tail worker", ErrMutationUnsafe)
	}
	if net.ParseIP(input.AnsibleHost) == nil || net.ParseIP(input.InternalIP) == nil {
		return fmt.Errorf("%w: Ansible and internal addresses must be valid IP literals", ErrMutationUnsafe)
	}
	if input.AnsiblePort < 1 || input.AnsiblePort > 65535 {
		return fmt.Errorf("%w: Ansible port is invalid", ErrMutationUnsafe)
	}
	if !inventoryDigestPattern.MatchString(input.ExpectedSemanticDigest) {
		return fmt.Errorf("%w: expected semantic digest is invalid", ErrMutationUnsafe)
	}
	if input.RuntimePaths.home == "" || input.RuntimePaths.vagrantHome == "" || input.RuntimePaths.vagrantHome != filepath.Join(input.RuntimePaths.home, ".vagrant.d") {
		return fmt.Errorf("%w: controlled inventory runtime paths are required", ErrMutationUnsafe)
	}
	return nil
}

func validateRemoveInput(input RemoveNodeInput) error {
	if input.Workspace == "" || !filepath.IsAbs(input.Workspace) || filepath.Clean(input.Workspace) != input.Workspace {
		return fmt.Errorf("%w: workspace must be an absolute clean path", ErrMutationUnsafe)
	}
	if _, err := validateExpectedNodes(input.ExpectedNodes); err != nil {
		return err
	}
	if len(input.ExpectedNodes) < 3 || len(input.ExpectedNodes) > 8 {
		return fmt.Errorf("%w: current topology must contain 3..8 nodes", ErrMutationUnsafe)
	}
	index, ok := nodeIndex(input.Target)
	if !ok || index < 3 || index > 8 {
		return fmt.Errorf("%w: target is not an ordinary worker", ErrMutationUnsafe)
	}
	if !inventoryDigestPattern.MatchString(input.ExpectedSemanticDigest) {
		return fmt.Errorf("%w: expected semantic digest is invalid", ErrMutationUnsafe)
	}
	return nil
}

func expectedAfter(before []string, target string) []string {
	result := append([]string(nil), before...)
	result = append(result, target)
	return result
}

func resultForContents(path string, contents []byte, expected []string) (Result, error) {
	set, err := validateExpectedNodes(expected)
	if err != nil {
		return Result{}, err
	}
	nodes, err := parse(contents, set)
	if err != nil {
		return Result{}, fmt.Errorf("%w: parse %s: %v", ErrInvalid, path, err)
	}
	digest, err := upmdigest.Sum(semanticValue{Version: semanticVersion, Nodes: nodes})
	if err != nil {
		return Result{}, fmt.Errorf("%w: digest inventory membership: %v", ErrInvalid, err)
	}
	return Result{Path: path, SemanticDigest: digest, Nodes: nodes}, nil
}

func addNodeContents(contents []byte, input AddNodeInput) ([]byte, error) {
	lines := splitLines(contents)
	expectedHosts := make(map[string]struct{}, len(input.ExpectedNodes))
	for _, name := range input.ExpectedNodes {
		expectedHosts[name] = struct{}{}
	}
	section := ""
	hostIndex := -1
	targetDeclared := false
	kubeNodeHeader := -1
	kubeNodeEnd := -1
	kubeNodeRange := -1
	currentMax := len(input.ExpectedNodes)

	for index, raw := range lines {
		line := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			if !strings.HasSuffix(trimmed, "]") {
				return nil, fmt.Errorf("%w: malformed inventory section", ErrMutationUnsafe)
			}
			section = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]"))
			if section == "kube_node" {
				if kubeNodeHeader != -1 {
					return nil, fmt.Errorf("%w: duplicate [kube_node] section", ErrMutationUnsafe)
				}
				kubeNodeHeader = index
				kubeNodeEnd = len(lines)
			}
			if kubeNodeHeader != -1 && section != "kube_node" && kubeNodeEnd == len(lines) {
				kubeNodeEnd = index
			}
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}
		token := fields[0]
		if section == "" || section == "all" {
			if _, managed := expectedHosts[token]; managed {
				rewritten, rewriteErr := rewriteManagedHostRuntimePaths(fields, input.RuntimePaths)
				if rewriteErr != nil {
					return nil, rewriteErr
				}
				lines[index] = rewritten + lineEnding(raw)
			}
		}
		if (section == "" || section == "all") && token == "k8s-"+strconv.Itoa(currentMax) {
			if hostIndex != -1 {
				return nil, fmt.Errorf("%w: predecessor host declaration is duplicated", ErrMutationUnsafe)
			}
			hostIndex = index
		}
		if token == input.Target {
			targetDeclared = true
		}
		if section == "kube_node" {
			if token == input.Target {
				targetDeclared = true
			}
			if match := rangePattern.FindStringSubmatch(token); match != nil && match[1] == "1" && match[2] == strconv.Itoa(currentMax) {
				if kubeNodeRange != -1 {
					return nil, fmt.Errorf("%w: duplicate [kube_node] range", ErrMutationUnsafe)
				}
				kubeNodeRange = index
				lines[index] = replaceFirstToken(line, "k8s-[1:"+strconv.Itoa(currentMax+1)+"]") + lineEnding(raw)
			}
		}
	}
	if hostIndex == -1 {
		return nil, fmt.Errorf("%w: predecessor host declaration is missing", ErrMutationUnsafe)
	}
	if targetDeclared {
		return nil, fmt.Errorf("%w: target host is already declared", ErrMutationUnsafe)
	}
	if kubeNodeHeader == -1 {
		return nil, fmt.Errorf("%w: [kube_node] section is missing", ErrMutationUnsafe)
	}
	if kubeNodeRange == -1 {
		// A hand-expanded generated inventory is still accepted, but only when
		// the target can be appended inside the exact managed group.
		insertAt := kubeNodeEnd
		if insertAt < 0 || insertAt > len(lines) {
			insertAt = len(lines)
		}
		ending := "\n"
		if insertAt > 0 {
			ending = lineEnding(lines[insertAt-1])
			if ending == "" {
				ending = "\n"
			}
		}
		lines = append(lines[:insertAt], append([]string{""}, lines[insertAt:]...)...)
		lines[insertAt] = input.Target + ending
	}
	// Insert the host declaration immediately after its predecessor. The
	// cloned line carries the exact per-host variables Vagrant/Kubespray needs.
	ending := lineEnding(lines[hostIndex])
	if ending == "" {
		ending = "\n"
		lines[hostIndex] += ending
	}
	newHost, err := cloneHostLine(strings.Fields(strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(lines[hostIndex], "\n"), "\r"))), input)
	if err != nil {
		return nil, err
	}
	lines = append(lines[:hostIndex+1], append([]string{newHost + ending}, lines[hostIndex+1:]...)...)
	return []byte(strings.Join(lines, "")), nil
}

func rewriteManagedHostRuntimePaths(fields []string, paths RuntimePaths) (string, error) {
	if len(fields) < 2 {
		return "", fmt.Errorf("%w: managed host declaration has no variables", ErrMutationUnsafe)
	}
	rewritten := append([]string(nil), fields...)
	for index := 1; index < len(rewritten); index++ {
		key, value, ok := strings.Cut(rewritten[index], "=")
		if !ok {
			continue
		}
		quote := byte(0)
		if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
			quote = value[0]
			value = value[1 : len(value)-1]
		}
		var replacement string
		switch key {
		case "ansible_ssh_private_key_file":
			const rootVagrantHome = "/root/.vagrant.d"
			if value == rootVagrantHome || strings.HasPrefix(value, rootVagrantHome+"/") {
				replacement = paths.vagrantHome + strings.TrimPrefix(value, rootVagrantHome)
			}
		case "download_cache_dir":
			const rootCache = "/root/.cache/kubespray"
			if value == rootCache || strings.HasPrefix(value, rootCache+"/") {
				replacement = filepath.Join(paths.home, ".cache", "kubespray") + strings.TrimPrefix(value, rootCache)
			}
		}
		if replacement == "" {
			continue
		}
		if quote != 0 {
			replacement = string(quote) + replacement + string(quote)
		}
		rewritten[index] = key + "=" + replacement
	}
	return strings.Join(rewritten, " "), nil
}

func canonicalRuntimeDirectory(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "\x00\r\n") {
		return "", fmt.Errorf("path must be an absolute clean path")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("path is not a real directory")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Clean(resolved) != path {
		return "", fmt.Errorf("path is not canonical")
	}
	return path, nil
}

func removeNodeContents(contents []byte, target string, targetIndex, currentCount int) ([]byte, error) {
	lines := splitLines(contents)
	section := ""
	hostIndex := -1
	kubeNodeHeader := -1
	kubeNodeEnd := len(lines)
	kubeNodeRange := -1
	targetMembership := 0
	for index, raw := range lines {
		line := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			if !strings.HasSuffix(trimmed, "]") {
				return nil, fmt.Errorf("%w: malformed inventory section", ErrMutationUnsafe)
			}
			previous := section
			section = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]"))
			if section == "kube_node" {
				if kubeNodeHeader != -1 {
					return nil, fmt.Errorf("%w: duplicate [kube_node] section", ErrMutationUnsafe)
				}
				kubeNodeHeader = index
			}
			if previous == "kube_node" && kubeNodeEnd == len(lines) {
				kubeNodeEnd = index
			}
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}
		token := fields[0]
		if (section == "" || section == "all") && token == target {
			if hostIndex != -1 {
				return nil, fmt.Errorf("%w: target host declaration is duplicated", ErrMutationUnsafe)
			}
			hostIndex = index
		}
		if section == "kube_node" {
			if token == target {
				targetMembership++
				lines[index] = ""
				continue
			}
			if match := rangePattern.FindStringSubmatch(token); match != nil && match[1] == "1" && match[2] == strconv.Itoa(currentCount) {
				if kubeNodeRange != -1 {
					return nil, fmt.Errorf("%w: duplicate [kube_node] range", ErrMutationUnsafe)
				}
				kubeNodeRange = index
				lines[index] = replaceFirstToken(line, "k8s-[1:"+strconv.Itoa(targetIndex-1)+"]") + lineEnding(raw)
			}
		}
	}
	if hostIndex == -1 || kubeNodeHeader == -1 {
		return nil, fmt.Errorf("%w: target host or [kube_node] section is missing", ErrMutationUnsafe)
	}
	if targetMembership == 0 && kubeNodeRange == -1 {
		return nil, fmt.Errorf("%w: target is not a kube_node member", ErrMutationUnsafe)
	}
	lines[hostIndex] = ""
	// Keep blank/comment lines intact; remove only the target declaration.
	return []byte(strings.Join(lines, "")), nil
}

func cloneHostLine(fields []string, input AddNodeInput) (string, error) {
	if len(fields) < 2 {
		return "", fmt.Errorf("%w: predecessor host declaration has no variables", ErrMutationUnsafe)
	}
	values := append([]string(nil), fields[1:]...)
	foundHost, foundPort, foundIP := false, false, false
	for index, value := range values {
		key, _, ok := strings.Cut(value, "=")
		if !ok {
			continue
		}
		switch key {
		case "ansible_host":
			if foundHost {
				return "", fmt.Errorf("%w: predecessor has duplicate ansible_host", ErrMutationUnsafe)
			}
			values[index] = "ansible_host=" + input.AnsibleHost
			foundHost = true
		case "ansible_port":
			if foundPort {
				return "", fmt.Errorf("%w: predecessor has duplicate ansible_port", ErrMutationUnsafe)
			}
			values[index] = "ansible_port=" + strconv.Itoa(input.AnsiblePort)
			foundPort = true
		case "ip":
			if foundIP {
				return "", fmt.Errorf("%w: predecessor has duplicate ip", ErrMutationUnsafe)
			}
			values[index] = "ip=" + input.InternalIP
			foundIP = true
		}
	}
	if !foundHost {
		return "", fmt.Errorf("%w: predecessor must contain ansible_host", ErrMutationUnsafe)
	}
	if !foundPort {
		values = append(values, "ansible_port="+strconv.Itoa(input.AnsiblePort))
	}
	if !foundIP {
		values = append(values, "ip="+input.InternalIP)
	}
	return input.Target + " " + strings.Join(values, " "), nil
}

func splitLines(contents []byte) []string {
	if len(contents) == 0 {
		return []string{}
	}
	result := make([]string, 0, bytes.Count(contents, []byte("\n"))+1)
	start := 0
	for index, value := range contents {
		if value == '\n' {
			result = append(result, string(contents[start:index+1]))
			start = index + 1
		}
	}
	if start < len(contents) {
		result = append(result, string(contents[start:]))
	}
	return result
}

func lineEnding(line string) string {
	if strings.HasSuffix(line, "\r\n") {
		return "\r\n"
	}
	if strings.HasSuffix(line, "\n") {
		return "\n"
	}
	return ""
}

func replaceFirstToken(line, token string) string {
	trimmed := strings.TrimLeft(line, " \t")
	prefix := line[:len(line)-len(trimmed)]
	end := strings.IndexAny(trimmed, " \t")
	if end < 0 {
		return prefix + token
	}
	return prefix + token + trimmed[end:]
}

func atomicReplace(path string, beforeInfo os.FileInfo, original, updated []byte) error {
	currentInfo, err := os.Lstat(path)
	if err != nil || !os.SameFile(beforeInfo, currentInfo) {
		return fmt.Errorf("%w: inventory identity changed before replacement", ErrMutationUnsafe)
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(current, original) {
		return fmt.Errorf("%w: inventory content changed before replacement", ErrMutationUnsafe)
	}
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".upmctl-inventory-*.tmp")
	if err != nil {
		return fmt.Errorf("%w: create replacement: %v", ErrMutationUnsafe, err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(beforeInfo.Mode().Perm()); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("%w: set replacement permissions: %v", ErrMutationUnsafe, err)
	}
	if _, err := temporary.Write(updated); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("%w: write replacement: %v", ErrMutationUnsafe, err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("%w: sync replacement: %v", ErrMutationUnsafe, err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("%w: close replacement: %v", ErrMutationUnsafe, err)
	}
	currentInfo, err = os.Lstat(path)
	if err != nil || !os.SameFile(beforeInfo, currentInfo) {
		return fmt.Errorf("%w: inventory identity changed during replacement", ErrMutationUnsafe)
	}
	current, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(current, original) {
		return fmt.Errorf("%w: inventory content changed during replacement", ErrMutationUnsafe)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("%w: publish replacement: %v", ErrMutationUnsafe, err)
	}
	readBack, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(readBack, updated) {
		return fmt.Errorf("%w: replacement strict read-back failed", ErrMutationUnsafe)
	}
	if info, statErr := os.Stat(path); statErr != nil || info.Mode().Perm() != beforeInfo.Mode().Perm() {
		return fmt.Errorf("%w: replacement permissions changed", ErrMutationUnsafe)
	}
	// Sync the containing directory so the rename is durable on the host.
	if directoryHandle, openErr := os.Open(directory); openErr == nil {
		_ = directoryHandle.Sync()
		_ = directoryHandle.Close()
	}
	return nil
}
