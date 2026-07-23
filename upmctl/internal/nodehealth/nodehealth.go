// Package nodehealth performs the closed, read-only Kubernetes pod observation
// used by the vm.start postcondition. It does not retain kubectl output and it
// never invokes a shell or accepts caller-supplied kubectl arguments.
package nodehealth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

const (
	MaxOutputBytes     int64 = 1 << 20
	MaxPathBytes             = 4096
	MaxKubeconfigBytes       = 1 << 20
	MaxTimeout               = 10 * time.Minute

	FindingQueryFailed               = "NODE_HEALTH_QUERY_FAILED"
	FindingQueryTimedOut             = "NODE_HEALTH_QUERY_TIMED_OUT"
	FindingQueryCanceled             = "NODE_HEALTH_QUERY_CANCELED"
	FindingOutputLimitExceeded       = "NODE_HEALTH_OUTPUT_LIMIT_EXCEEDED"
	FindingInvalidPodList            = "NODE_HEALTH_POD_LIST_INVALID"
	FindingUnexpectedNodePod         = "NODE_HEALTH_UNEXPECTED_NODE_POD"
	FindingCNIPodNotFound            = "NODE_HEALTH_CNI_POD_NOT_FOUND"
	FindingCNIPodNotReady            = "NODE_HEALTH_CNI_POD_NOT_READY"
	FindingCriticalDaemonSetNotFound = "NODE_HEALTH_CRITICAL_DAEMONSET_POD_NOT_FOUND"
	FindingCriticalDaemonSetNotReady = "NODE_HEALTH_CRITICAL_DAEMONSET_POD_NOT_READY"
)

var (
	ErrRunnerRequired        = errors.New("nodehealth: runner is required")
	ErrInvalidKubectlPath    = errors.New("nodehealth: kubectl path is invalid")
	ErrInvalidKubeconfigPath = errors.New("nodehealth: kubeconfig path is invalid")
	ErrInvalidNode           = errors.New("nodehealth: node is invalid")
	ErrInvalidTimeout        = errors.New("nodehealth: timeout is invalid")
	ErrQueryFailed           = errors.New("nodehealth: pod query failed")
	ErrOutputLimitExceeded   = errors.New("nodehealth: kubectl output limit exceeded")
	ErrInvalidPodList        = errors.New("nodehealth: pod list is invalid")

	workerNodePattern = regexp.MustCompile(`^k8s-[3-8]$`)
)

type Request struct {
	KubectlExecutable string
	Kubeconfig        string
	Node              string
	// CriticalDaemonSets is a closed, configuration-derived set. The checker
	// never promotes arbitrary kube-system DaemonSets into release gates.
	CriticalDaemonSets []string
	Timeout            time.Duration
}

type Finding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Resource string `json:"resource,omitempty"`
	Message  string `json:"message"`
}

// Result contains derived health facts only. Raw kubectl stdout and stderr are
// intentionally absent so callers cannot accidentally persist command output.
type Result struct {
	CNIHealthy                bool      `json:"cniHealthy"`
	CriticalDaemonSetsHealthy bool      `json:"criticalDaemonSetsHealthy"`
	Complete                  bool      `json:"complete"`
	Findings                  []Finding `json:"findings"`
}

func (r Result) Healthy() bool {
	return r.Complete && r.CNIHealthy && r.CriticalDaemonSetsHealthy
}

type Checker struct {
	runner runner.Runner
}

func New(commandRunner runner.Runner) (*Checker, error) {
	if commandRunner == nil {
		return nil, ErrRunnerRequired
	}
	return &Checker{runner: commandRunner}, nil
}

// Check executes exactly one targeted kubectl get. The command uses an empty
// environment and an explicit kubeconfig; no PATH lookup, shell, stdin, or
// caller-provided arguments are involved.
func (c *Checker) Check(ctx context.Context, request Request) (Result, error) {
	result := Result{Findings: []Finding{}}
	if c == nil || c.runner == nil {
		return result, ErrRunnerRequired
	}
	if err := validate(request); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return queryFailure(result, request.Node, err)
	}

	runContext, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	runResult, err := c.runner.Run(runContext, runner.Command{
		Executable: request.KubectlExecutable,
		Args: []string{
			"--kubeconfig", request.Kubeconfig,
			"get", "pods", "-A",
			"--field-selector", "spec.nodeName=" + request.Node,
			"-o", "json",
		},
		Env:                       []string{},
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
		MaxOutputBytes:            MaxOutputBytes,
	})
	if err != nil {
		return queryFailure(result, request.Node, err)
	}
	if !runResult.Started || runResult.ExitCode != 0 {
		result.Findings = append(result.Findings, newFinding(FindingQueryFailed, request.Node, "Kubernetes pod query did not complete successfully"))
		return result, ErrQueryFailed
	}
	if runResult.StdoutTruncated || runResult.StderrTruncated || int64(len(runResult.Stdout)) > MaxOutputBytes || int64(len(runResult.Stderr)) > MaxOutputBytes {
		result.Findings = append(result.Findings, newFinding(FindingOutputLimitExceeded, request.Node, "Kubernetes pod query exceeded the fixed output limit"))
		return result, ErrOutputLimitExceeded
	}

	pods, err := decodePodList(runResult.Stdout)
	// Drop the only raw-output-holding value before deriving or returning any
	// result. The package has no output field, log hook, or persistence hook.
	runResult = runner.Result{}
	if err != nil {
		result.Findings = append(result.Findings, newFinding(FindingInvalidPodList, request.Node, "Kubernetes pod query returned an invalid PodList"))
		return result, ErrInvalidPodList
	}

	result = evaluate(request.Node, request.CriticalDaemonSets, pods)
	return result, nil
}

func validate(request Request) error {
	if err := validateAbsoluteCleanPath(request.KubectlExecutable); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKubectlPath, err)
	}
	kubectlInfo, err := os.Lstat(request.KubectlExecutable)
	if err != nil {
		return fmt.Errorf("%w: executable is not available", ErrInvalidKubectlPath)
	}
	if !kubectlInfo.Mode().IsRegular() || kubectlInfo.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%w: executable must be a regular executable file", ErrInvalidKubectlPath)
	}
	resolvedKubectl, err := filepath.EvalSymlinks(request.KubectlExecutable)
	if err != nil || resolvedKubectl != request.KubectlExecutable {
		return fmt.Errorf("%w: executable must be canonical and must not be a symlink", ErrInvalidKubectlPath)
	}
	if err := validateAbsoluteCleanPath(request.Kubeconfig); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKubeconfigPath, err)
	}
	info, err := os.Lstat(request.Kubeconfig)
	if err != nil {
		return fmt.Errorf("%w: file is not available", ErrInvalidKubeconfigPath)
	}
	if !info.Mode().IsRegular() || info.Size() > MaxKubeconfigBytes {
		return fmt.Errorf("%w: file must be regular and no larger than %d bytes", ErrInvalidKubeconfigPath, MaxKubeconfigBytes)
	}
	resolved, err := filepath.EvalSymlinks(request.Kubeconfig)
	if err != nil || resolved != request.Kubeconfig {
		return fmt.Errorf("%w: file must be canonical and must not be a symlink", ErrInvalidKubeconfigPath)
	}
	if !workerNodePattern.MatchString(request.Node) {
		return fmt.Errorf("%w: %q", ErrInvalidNode, request.Node)
	}
	if err := validateCriticalDaemonSets(request.CriticalDaemonSets); err != nil {
		return err
	}
	if request.Timeout <= 0 || request.Timeout > MaxTimeout {
		return fmt.Errorf("%w: %s is outside (0,%s]", ErrInvalidTimeout, request.Timeout, MaxTimeout)
	}
	return nil
}

func validateCriticalDaemonSets(values []string) error {
	if len(values) == 0 || len(values) > 2 {
		return errors.New("nodehealth: one or two critical DaemonSets are required")
	}
	allowed := map[string]bool{"calico-node": true, "cilium": true, "kube-proxy": true}
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if !allowed[value] || seen[value] {
			return fmt.Errorf("nodehealth: invalid critical DaemonSet %q", value)
		}
		seen[value] = true
	}
	if !seen["calico-node"] && !seen["cilium"] {
		return errors.New("nodehealth: the configured CNI DaemonSet is required")
	}
	return nil
}

func validateAbsoluteCleanPath(path string) error {
	if path == "" || len(path) > MaxPathBytes || !utf8.ValidString(path) || strings.IndexFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return errors.New("path is empty, oversized, invalid UTF-8, or contains control characters")
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be absolute and clean")
	}
	return nil
}

func queryFailure(result Result, node string, err error) (Result, error) {
	code := FindingQueryFailed
	message := "Kubernetes pod query failed"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		code = FindingQueryTimedOut
		message = "Kubernetes pod query timed out"
	case errors.Is(err, context.Canceled):
		code = FindingQueryCanceled
		message = "Kubernetes pod query was canceled"
	}
	result.Findings = append(result.Findings, newFinding(code, node, message))
	return result, fmt.Errorf("%w: %w", ErrQueryFailed, err)
}

type podList struct {
	Items json.RawMessage `json:"items"`
}

type pod struct {
	Metadata podMetadata `json:"metadata"`
	Spec     podSpec     `json:"spec"`
	Status   podStatus   `json:"status"`
}

type podMetadata struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace"`
	DeletionTimestamp *string           `json:"deletionTimestamp"`
	Labels            map[string]string `json:"labels"`
	OwnerReferences   []ownerReference  `json:"ownerReferences"`
}

type ownerReference struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type podSpec struct {
	NodeName   string      `json:"nodeName"`
	Containers []container `json:"containers"`
}

type container struct {
	Name string `json:"name"`
}

type podStatus struct {
	Phase      string         `json:"phase"`
	Conditions []podCondition `json:"conditions"`
}

type podCondition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

func decodePodList(output string) ([]pod, error) {
	decoder := json.NewDecoder(strings.NewReader(output))
	var list podList
	if err := decoder.Decode(&list); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON value")
	}
	if len(list.Items) == 0 || string(list.Items) == "null" {
		return nil, errors.New("items is required")
	}
	var pods []pod
	if err := json.Unmarshal(list.Items, &pods); err != nil {
		return nil, err
	}
	return pods, nil
}

func evaluate(node string, requiredDaemonSets []string, pods []pod) Result {
	result := Result{
		CNIHealthy:                true,
		CriticalDaemonSetsHealthy: true,
		Complete:                  true,
		Findings:                  []Finding{},
	}
	foundCNI := false
	required := make(map[string]bool, len(requiredDaemonSets))
	foundRequired := make(map[string]bool, len(requiredDaemonSets))
	for _, name := range requiredDaemonSets {
		required[name] = true
	}
	for _, pod := range pods {
		if pod.Spec.NodeName != node {
			result.Complete = false
			result.Findings = append(result.Findings, newFinding(FindingUnexpectedNodePod, node, "Targeted pod query returned a pod assigned to another node"))
			continue
		}
		if pod.Metadata.Namespace != "kube-system" || !daemonSetOwned(pod) {
			continue
		}

		ready := podReady(pod)
		ownerName := daemonSetOwnerName(pod)
		if required[ownerName] {
			foundRequired[ownerName] = true
			if !ready {
				result.CriticalDaemonSetsHealthy = false
				result.Findings = append(result.Findings, newFinding(FindingCriticalDaemonSetNotReady, ownerName, "A required kube-system DaemonSet pod on the target node is not Ready"))
			}
		}
		if cniPod(pod) {
			foundCNI = true
			if !ready {
				result.CNIHealthy = false
				result.Findings = append(result.Findings, newFinding(FindingCNIPodNotReady, node, "A CNI pod on the target node is not Ready"))
			}
		}
	}
	if !foundCNI {
		result.CNIHealthy = false
		result.Findings = append(result.Findings, newFinding(FindingCNIPodNotFound, node, "No supported CNI pod was found on the target node"))
	}
	for _, name := range requiredDaemonSets {
		if !foundRequired[name] {
			result.CriticalDaemonSetsHealthy = false
			result.Findings = append(result.Findings, newFinding(FindingCriticalDaemonSetNotFound, name, "A required kube-system DaemonSet pod was not found on the target node"))
		}
	}
	sort.SliceStable(result.Findings, func(i, j int) bool {
		if result.Findings[i].Code != result.Findings[j].Code {
			return result.Findings[i].Code < result.Findings[j].Code
		}
		return result.Findings[i].Resource < result.Findings[j].Resource
	})
	return result
}

func daemonSetOwnerName(pod pod) string {
	for _, owner := range pod.Metadata.OwnerReferences {
		if strings.EqualFold(owner.Kind, "DaemonSet") {
			return owner.Name
		}
	}
	return ""
}

func daemonSetOwned(pod pod) bool {
	for _, owner := range pod.Metadata.OwnerReferences {
		if strings.EqualFold(owner.Kind, "DaemonSet") {
			return true
		}
	}
	return false
}

func cniPod(pod pod) bool {
	values := []string{pod.Metadata.Name}
	for _, owner := range pod.Metadata.OwnerReferences {
		if strings.EqualFold(owner.Kind, "DaemonSet") {
			values = append(values, owner.Name)
		}
	}
	for _, value := range pod.Metadata.Labels {
		values = append(values, value)
	}
	for _, container := range pod.Spec.Containers {
		values = append(values, container.Name)
	}
	for _, value := range values {
		value = strings.ToLower(value)
		if value == "cilium" || strings.HasPrefix(value, "cilium-") ||
			value == "calico-node" || strings.HasPrefix(value, "calico-node-") ||
			strings.Contains(value, "flannel") ||
			value == "weave-net" || strings.HasPrefix(value, "weave-net-") {
			return true
		}
	}
	return false
}

func podReady(pod pod) bool {
	if pod.Metadata.DeletionTimestamp != nil || pod.Status.Phase != "Running" {
		return false
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == "Ready" {
			return condition.Status == "True"
		}
	}
	return false
}

func newFinding(code, resource, message string) Finding {
	return Finding{Code: code, Severity: "error", Resource: resource, Message: message}
}
