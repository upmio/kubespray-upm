package inventory

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	nodePattern  = regexp.MustCompile(`^k8s-([1-9][0-9]*)$`)
	rangePattern = regexp.MustCompile(`^k8s-\[([1-9][0-9]*):([1-9][0-9]*)\]$`)
)

const maxRangeExpansion = 10000

type memberships struct {
	controlPlane map[string]struct{}
	etcd         map[string]struct{}
	node         map[string]struct{}
}

func safeReadCandidate(workspace, path string) ([]byte, bool, error) {
	relative, err := filepath.Rel(workspace, path)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return nil, false, fmt.Errorf("%w: inventory path escapes workspace", ErrUnsafe)
	}

	current := workspace
	parts := strings.Split(relative, string(filepath.Separator))
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("%w: inspect inventory path component: %v", ErrUnsafe, statErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("%w: inventory path contains a symlink", ErrUnsafe)
		}
		if index < len(parts)-1 && !info.IsDir() {
			return nil, false, fmt.Errorf("%w: inventory parent is not a directory", ErrUnsafe)
		}
	}

	before, err := os.Lstat(path)
	if err != nil {
		return nil, false, fmt.Errorf("%w: inspect inventory file: %v", ErrUnsafe, err)
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%w: inventory must be a regular non-symlink file", ErrUnsafe)
	}
	if before.Size() > MaxFileSize {
		return nil, false, fmt.Errorf("%w: inventory exceeds %d bytes", ErrUnsafe, MaxFileSize)
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("%w: open inventory: %v", ErrUnsafe, err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, false, fmt.Errorf("%w: inventory identity changed while opening", ErrUnsafe)
	}
	contents, err := io.ReadAll(io.LimitReader(file, MaxFileSize+1))
	if err != nil {
		return nil, false, fmt.Errorf("%w: read inventory: %v", ErrUnsafe, err)
	}
	if int64(len(contents)) > MaxFileSize {
		return nil, false, fmt.Errorf("%w: inventory exceeds %d bytes", ErrUnsafe, MaxFileSize)
	}
	after, err := os.Lstat(path)
	if err != nil || after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() || !os.SameFile(before, after) || after.Size() != int64(len(contents)) {
		return nil, false, fmt.Errorf("%w: inventory identity changed while reading", ErrUnsafe)
	}
	return contents, true, nil
}

func parse(contents []byte, expected map[string]struct{}) ([]Node, error) {
	if bytes.IndexByte(contents, 0) >= 0 {
		return nil, errors.New("inventory contains a NUL byte")
	}
	if !utf8.Valid(contents) {
		return nil, errors.New("inventory is not valid UTF-8")
	}
	result := make(map[string]*Node, len(expected))
	for name := range expected {
		result[name] = &Node{Name: name}
	}
	declared := make(map[string]int, len(expected))
	groups := memberships{
		controlPlane: make(map[string]struct{}, len(expected)),
		etcd:         make(map[string]struct{}, len(expected)),
		node:         make(map[string]struct{}, len(expected)),
	}
	seenManagedSections := map[string]bool{}
	section := ""

	scanner := bufio.NewScanner(bytes.NewReader(contents))
	scanner.Buffer(make([]byte, 4096), int(MaxFileSize)+1)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") || strings.Count(line, "[") != 1 || strings.Count(line, "]") != 1 {
				return nil, fmt.Errorf("line %d has a malformed section header", lineNumber)
			}
			section = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "["), "]"))
			if section == "" || strings.ContainsAny(section, " \t") {
				return nil, fmt.Errorf("line %d has an invalid section name", lineNumber)
			}
			if isManagedGroup(section) {
				if seenManagedSections[section] {
					return nil, fmt.Errorf("line %d repeats managed group [%s]", lineNumber, section)
				}
				seenManagedSections[section] = true
			}
			continue
		}

		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		token := fields[0]
		switch section {
		case "", "all":
			if _, managed := expected[token]; managed {
				if declared[token] != 0 {
					return nil, fmt.Errorf("line %d duplicates managed host %q", lineNumber, token)
				}
				declared[token] = lineNumber
			} else if looksManagedNode(token) || looksManagedRange(token) {
				return nil, fmt.Errorf("line %d declares unknown managed host %q", lineNumber, token)
			}
		case "kube_control_plane", "etcd", "kube_node":
			names, err := expandMember(token)
			if err != nil {
				return nil, fmt.Errorf("line %d: %v", lineNumber, err)
			}
			for _, name := range names {
				if _, ok := expected[name]; !ok {
					return nil, fmt.Errorf("line %d references unknown managed node %q in [%s]", lineNumber, name, section)
				}
				membership := groupMembership(groups, section)
				if _, duplicate := membership[name]; duplicate {
					return nil, fmt.Errorf("line %d duplicates node %q in [%s]", lineNumber, name, section)
				}
				membership[name] = struct{}{}
			}
		default:
			if !strings.HasSuffix(section, ":vars") && looksManagedNode(token) {
				if _, ok := expected[token]; !ok {
					return nil, fmt.Errorf("line %d references unknown managed node %q", lineNumber, token)
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan inventory: %v", err)
	}

	for _, group := range []string{"kube_control_plane", "etcd", "kube_node"} {
		if !seenManagedSections[group] {
			return nil, fmt.Errorf("required managed group [%s] is missing", group)
		}
	}
	for name := range expected {
		if declared[name] == 0 {
			return nil, fmt.Errorf("managed node %q has no host declaration", name)
		}
		node := result[name]
		_, node.KubeControlPlane = groups.controlPlane[name]
		_, node.Etcd = groups.etcd[name]
		_, node.KubeNode = groups.node[name]
		if !node.KubeControlPlane && !node.Etcd && !node.KubeNode {
			return nil, fmt.Errorf("managed node %q has no Kubernetes role membership", name)
		}
	}

	nodes := make([]Node, 0, len(result))
	for _, node := range result {
		nodes = append(nodes, *node)
	}
	sortNodes(nodes)
	return nodes, nil
}

func isManagedGroup(section string) bool {
	return section == "kube_control_plane" || section == "etcd" || section == "kube_node"
}

func groupMembership(groups memberships, section string) map[string]struct{} {
	switch section {
	case "kube_control_plane":
		return groups.controlPlane
	case "etcd":
		return groups.etcd
	default:
		return groups.node
	}
}

func expandMember(token string) ([]string, error) {
	if _, ok := nodeIndex(token); ok {
		return []string{token}, nil
	}
	match := rangePattern.FindStringSubmatch(token)
	if match == nil {
		return nil, fmt.Errorf("managed group member %q must be k8s-N or k8s-[N:M]", token)
	}
	first, firstErr := strconv.Atoi(match[1])
	last, lastErr := strconv.Atoi(match[2])
	if firstErr != nil || lastErr != nil || last < first || last-first+1 > maxRangeExpansion {
		return nil, fmt.Errorf("managed group range %q is invalid or too large", token)
	}
	result := make([]string, 0, last-first+1)
	for index := first; index <= last; index++ {
		result = append(result, "k8s-"+strconv.Itoa(index))
	}
	return result, nil
}

func nodeIndex(name string) (int, bool) {
	match := nodePattern.FindStringSubmatch(name)
	if match == nil {
		return 0, false
	}
	index, err := strconv.Atoi(match[1])
	return index, err == nil
}

func looksManagedNode(value string) bool  { return strings.HasPrefix(value, "k8s-") }
func looksManagedRange(value string) bool { return strings.HasPrefix(value, "k8s-[") }
