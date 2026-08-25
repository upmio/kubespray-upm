// Package clusterhealth contains the bounded, read-only Kubernetes evidence
// used by the fixed cluster lifecycle executor.  It deliberately has no
// mutation methods and accepts no caller supplied kubectl arguments.
package clusterhealth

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
	MaxOutputBytes      int64 = 4 << 20
	MaxKubeconfigBytes        = 1 << 20
	MaxPathBytes              = 4096
	MaxTimeout                = 10 * time.Minute
	NodeQueryFailed           = "CLUSTER_HEALTH_NODE_QUERY_FAILED"
	PodQueryFailed            = "CLUSTER_HEALTH_POD_QUERY_FAILED"
	EtcdQueryFailed           = "CLUSTER_HEALTH_ETCD_QUERY_FAILED"
	EndpointQueryFailed       = "CLUSTER_HEALTH_DNS_QUERY_FAILED"
	InvalidResponse           = "CLUSTER_HEALTH_RESPONSE_INVALID"
	OutputLimitExceeded       = "CLUSTER_HEALTH_OUTPUT_LIMIT_EXCEEDED"
	NodeNotHealthy            = "CLUSTER_HEALTH_NODE_NOT_HEALTHY"
	CNIPodMissing             = "CLUSTER_HEALTH_CNI_POD_MISSING"
	CNIPodNotReady            = "CLUSTER_HEALTH_CNI_POD_NOT_READY"
	DaemonSetMissing          = "CLUSTER_HEALTH_DAEMONSET_POD_MISSING"
	DaemonSetNotReady         = "CLUSTER_HEALTH_DAEMONSET_POD_NOT_READY"
	StaticPodMissing          = "CLUSTER_HEALTH_STATIC_POD_MISSING"
	StaticPodNotReady         = "CLUSTER_HEALTH_STATIC_POD_NOT_READY"
	PodNotHealthy             = "CLUSTER_HEALTH_POD_NOT_HEALTHY"
	EtcdUnavailable           = "CLUSTER_HEALTH_ETCD_UNAVAILABLE"
	DNSUnavailable            = "CLUSTER_HEALTH_DNS_ENDPOINT_UNAVAILABLE"
	UnexpectedPod             = "CLUSTER_HEALTH_UNEXPECTED_POD_NODE"
)

var nodePattern = regexp.MustCompile(`^k8s-[1-8]$`)

// Kubespray installations in the supported repository have used both the
// Kubernetes-conventional kube-dns Service name and the CoreDNS chart's
// coredns name.  The checker keeps the fallback closed: these are the only
// two fixed service names it will query, and it never accepts a caller-
// supplied namespace, resource, or selector.
var dnsServiceNames = []string{"kube-dns", "coredns"}

var (
	ErrRunnerRequired        = errors.New("clusterhealth: runner is required")
	ErrInvalidKubectlPath    = errors.New("clusterhealth: kubectl path is invalid")
	ErrInvalidKubeconfigPath = errors.New("clusterhealth: kubeconfig path is invalid")
	ErrInvalidNode           = errors.New("clusterhealth: node is invalid")
	ErrInvalidTimeout        = errors.New("clusterhealth: timeout is invalid")
	ErrQueryFailed           = errors.New("clusterhealth: query failed")
	ErrInvalidResponse       = errors.New("clusterhealth: response is invalid")
	ErrOutputLimitExceeded   = errors.New("clusterhealth: query output exceeded the fixed limit")
)

type Finding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Resource string `json:"resource,omitempty"`
	Message  string `json:"message"`
}

type Result struct {
	Complete                  bool      `json:"complete"`
	CNIHealthy                bool      `json:"cniHealthy"`
	CriticalDaemonSetsHealthy bool      `json:"criticalDaemonSetsHealthy"`
	DNSHealthy                bool      `json:"dnsHealthy"`
	NodesHealthy              bool      `json:"nodesHealthy"`
	Findings                  []Finding `json:"findings"`
}

type NodeRequest struct {
	KubectlExecutable  string
	Kubeconfig         string
	Node               string
	CriticalDaemonSets []string
	RequiredStaticPods []string
	RequireEtcdReadyz  bool
	Timeout            time.Duration
}

type ClusterRequest struct {
	KubectlExecutable  string
	Kubeconfig         string
	Nodes              []string
	CriticalDaemonSets []string
	Timeout            time.Duration
}

type Checker struct{ runner runner.Runner }

func New(commandRunner runner.Runner) (*Checker, error) {
	if commandRunner == nil {
		return nil, ErrRunnerRequired
	}
	return &Checker{runner: commandRunner}, nil
}

func (c *Checker) CheckNode(ctx context.Context, request NodeRequest) (Result, error) {
	result := Result{Findings: []Finding{}}
	if c == nil || c.runner == nil {
		return result, ErrRunnerRequired
	}
	if err := validateCommon(request.KubectlExecutable, request.Kubeconfig, request.Timeout); err != nil {
		return result, err
	}
	if !nodePattern.MatchString(request.Node) {
		return result, fmt.Errorf("%w: %q", ErrInvalidNode, request.Node)
	}
	if err := validateDaemonSets(request.CriticalDaemonSets); err != nil {
		return result, err
	}
	if err := validateStaticPods(request.RequiredStaticPods); err != nil {
		return result, err
	}
	run, err := c.query(ctx, request.KubectlExecutable, request.Kubeconfig, []string{"get", "pods", "-A", "--field-selector", "spec.nodeName=" + request.Node, "-o", "json"}, request.Timeout)
	if err != nil {
		result.Findings = append(result.Findings, Finding{Code: NodeQueryFailed, Severity: "error", Resource: request.Node, Message: "Kubernetes pod query failed"})
		return result, err
	}
	pods, err := decodePodList(run)
	if err != nil {
		result.Findings = append(result.Findings, Finding{Code: InvalidResponse, Severity: "error", Resource: request.Node, Message: "Kubernetes pod response could not be parsed"})
		return result, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}
	result = evaluateNode(request.Node, request.CriticalDaemonSets, request.RequiredStaticPods, pods, false)
	if request.RequireEtcdReadyz {
		etcd, finding, readyzErr := c.etcdReadyz(ctx, request.KubectlExecutable, request.Kubeconfig, request.Timeout)
		if finding.Code != "" {
			result.Findings = append(result.Findings, finding)
		}
		if !etcd {
			result.NodesHealthy = false
			result.Complete = false
		}
		if readyzErr != nil {
			return result, readyzErr
		}
		if !etcd {
			result.Findings = append(result.Findings, Finding{Code: EtcdUnavailable, Severity: "error", Resource: "etcd", Message: "Kubernetes API etcd readiness check did not pass"})
		}
		sortFindings(result.Findings)
	}
	return result, nil
}

func (c *Checker) CheckCluster(ctx context.Context, request ClusterRequest) (Result, error) {
	result := Result{Findings: []Finding{}}
	if c == nil || c.runner == nil {
		return result, ErrRunnerRequired
	}
	if err := validateCommon(request.KubectlExecutable, request.Kubeconfig, request.Timeout); err != nil {
		return result, err
	}
	if len(request.Nodes) < 3 || len(request.Nodes) > 8 {
		return result, fmt.Errorf("%w: cluster must contain 3 to 8 nodes", ErrInvalidNode)
	}
	seen := make(map[string]struct{}, len(request.Nodes))
	for _, node := range request.Nodes {
		if !nodePattern.MatchString(node) {
			return result, fmt.Errorf("%w: %q", ErrInvalidNode, node)
		}
		if _, exists := seen[node]; exists {
			return result, fmt.Errorf("%w: duplicate %q", ErrInvalidNode, node)
		}
		seen[node] = struct{}{}
	}
	if err := validateDaemonSets(request.CriticalDaemonSets); err != nil {
		return result, err
	}
	podOutput, err := c.query(ctx, request.KubectlExecutable, request.Kubeconfig, []string{"get", "pods", "-A", "-o", "json"}, request.Timeout)
	if err != nil {
		result.Findings = append(result.Findings, Finding{Code: PodQueryFailed, Severity: "error", Message: "Kubernetes cluster Pod query failed"})
		return result, err
	}
	pods, err := decodePodList(podOutput)
	if err != nil {
		result.Findings = append(result.Findings, Finding{Code: InvalidResponse, Severity: "error", Message: "Kubernetes cluster Pod response could not be parsed"})
		return result, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}
	etcd, finding, err := c.etcdReadyz(ctx, request.KubectlExecutable, request.Kubeconfig, request.Timeout)
	if finding.Code != "" {
		result.Findings = append(result.Findings, finding)
	}
	if err != nil {
		return result, err
	}
	endpointOutput, dnsService, err := c.queryDNSEndpoints(ctx, request.KubectlExecutable, request.Kubeconfig, request.Timeout)
	if err != nil {
		result.Findings = append(result.Findings, Finding{Code: EndpointQueryFailed, Severity: "error", Resource: strings.Join(dnsServiceNames, ","), Message: "kube-dns/coredns endpoint query failed"})
		return result, err
	}
	endpoints, err := decodeEndpoints(endpointOutput)
	if err != nil {
		result.Findings = append(result.Findings, Finding{Code: InvalidResponse, Severity: "error", Resource: dnsService, Message: dnsService + " endpoint response could not be parsed"})
		return result, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}
	result = evaluateCluster(request.Nodes, request.CriticalDaemonSets, pods, etcd, endpoints, dnsService)
	return result, nil
}

func (c *Checker) etcdReadyz(ctx context.Context, executable, kubeconfig string, timeout time.Duration) (bool, Finding, error) {
	output, err := c.query(ctx, executable, kubeconfig, []string{"get", "--raw=/readyz?verbose"}, timeout)
	if err != nil {
		return false, Finding{Code: EtcdQueryFailed, Severity: "error", Resource: "etcd", Message: "Kubernetes API etcd readiness query failed"}, err
	}
	healthy, err := decodeEtcdReadyz(output)
	if err != nil {
		return false, Finding{Code: InvalidResponse, Severity: "error", Resource: "etcd", Message: "Kubernetes API etcd readiness response could not be parsed"}, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}
	return healthy, Finding{}, nil
}

func (c *Checker) queryDNSEndpoints(ctx context.Context, executable, kubeconfig string, timeout time.Duration) (string, string, error) {
	var lastErr error
	for _, service := range dnsServiceNames {
		output, err := c.query(ctx, executable, kubeconfig, []string{"get", "endpoints", service, "-n", "kube-system", "-o", "json"}, timeout)
		if err == nil {
			return output, service, nil
		}
		lastErr = err
	}
	return "", strings.Join(dnsServiceNames, ","), lastErr
}

func (c *Checker) query(ctx context.Context, executable, kubeconfig string, args []string, timeout time.Duration) (string, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args = append([]string{"--kubeconfig", kubeconfig}, args...)
	run, err := c.runner.Run(callCtx, runner.Command{Executable: executable, Args: args, Env: []string{}, CleanEnv: true, RequireAbsoluteExecutable: true, MaxOutputBytes: MaxOutputBytes})
	if err != nil {
		return "", err
	}
	if !run.Started || run.ExitCode != 0 {
		return "", ErrQueryFailed
	}
	if run.StdoutTruncated || run.StderrTruncated || int64(len(run.Stdout)) > MaxOutputBytes || int64(len(run.Stderr)) > MaxOutputBytes {
		return "", ErrOutputLimitExceeded
	}
	return run.Stdout, nil
}

func validateCommon(kubectl, kubeconfig string, timeout time.Duration) error {
	if err := canonicalFile(kubectl, true); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKubectlPath, err)
	}
	if err := canonicalFile(kubeconfig, false); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKubeconfigPath, err)
	}
	if timeout <= 0 || timeout > MaxTimeout {
		return fmt.Errorf("%w: %s", ErrInvalidTimeout, timeout)
	}
	return nil
}

func canonicalFile(path string, executable bool) error {
	if path == "" || len(path) > MaxPathBytes || !utf8.ValidString(path) || strings.IndexFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be absolute, clean and printable")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || (executable && info.Mode().Perm()&0o111 == 0) || (!executable && info.Size() > MaxKubeconfigBytes) {
		return errors.New("path must be an available safe regular file")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return errors.New("path must be canonical and not a symlink")
	}
	return nil
}

func validateDaemonSets(values []string) error {
	if len(values) == 0 || len(values) > 2 {
		return errors.New("clusterhealth: one or two critical DaemonSets are required")
	}
	seen := map[string]bool{}
	for _, value := range values {
		if value != "calico-node" && value != "cilium" && value != "kube-proxy" {
			return fmt.Errorf("clusterhealth: unsupported critical DaemonSet %q", value)
		}
		if seen[value] {
			return fmt.Errorf("clusterhealth: duplicate critical DaemonSet %q", value)
		}
		seen[value] = true
	}
	if !seen["calico-node"] && !seen["cilium"] {
		return errors.New("clusterhealth: configured CNI DaemonSet is required")
	}
	return nil
}

func validateStaticPods(values []string) error {
	if len(values) > 4 {
		return errors.New("clusterhealth: at most four static Pods are supported")
	}
	allowed := map[string]bool{"etcd": true, "kube-apiserver": true, "kube-controller-manager": true, "kube-scheduler": true}
	seen := map[string]bool{}
	for _, value := range values {
		if !allowed[value] {
			return fmt.Errorf("clusterhealth: unsupported static Pod %q", value)
		}
		if seen[value] {
			return fmt.Errorf("clusterhealth: duplicate static Pod %q", value)
		}
		seen[value] = true
	}
	return nil
}

// RequiredM1StaticPodsForNode returns the control-plane mirror Pods expected
// by the fixed M1 topology. The supported bootstrap deploys etcd as a host
// service, so its live health is verified through the API readyz etcd check.
func RequiredM1StaticPodsForNode(node string) []string {
	if node != "k8s-1" {
		return nil
	}
	return []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler"}
}

type podList struct {
	Items json.RawMessage `json:"items"`
}
type pod struct {
	Metadata struct {
		Name              string                        `json:"name"`
		Namespace         string                        `json:"namespace"`
		Labels            map[string]string             `json:"labels"`
		Annotations       map[string]string             `json:"annotations"`
		DeletionTimestamp *string                       `json:"deletionTimestamp"`
		OwnerReferences   []struct{ Kind, Name string } `json:"ownerReferences"`
	} `json:"metadata"`
	Spec struct {
		NodeName string `json:"nodeName"`
	} `json:"spec"`
	Status struct {
		Phase      string                          `json:"phase"`
		Conditions []struct{ Type, Status string } `json:"conditions"`
	} `json:"status"`
}

func decodePodList(value string) ([]pod, error) {
	decoder := json.NewDecoder(strings.NewReader(value))
	var list podList
	if err := decoder.Decode(&list); err != nil || len(list.Items) == 0 || string(list.Items) == "null" {
		return nil, ErrInvalidResponse
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, ErrInvalidResponse
	}
	var pods []pod
	if err := json.Unmarshal(list.Items, &pods); err != nil {
		return nil, err
	}
	return pods, nil
}

type endpointList struct {
	Subsets []struct {
		Addresses []struct {
			IP string `json:"ip"`
		} `json:"addresses"`
	} `json:"subsets"`
}

func decodeEndpoints(value string) (bool, error) {
	var endpoints endpointList
	decoder := json.NewDecoder(strings.NewReader(value))
	if err := decoder.Decode(&endpoints); err != nil {
		return false, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return false, ErrInvalidResponse
	}
	for _, subset := range endpoints.Subsets {
		if len(subset.Addresses) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func decodeEtcdReadyz(value string) (bool, error) {
	if !utf8.ValidString(value) || strings.ContainsRune(value, '\x00') {
		return false, ErrInvalidResponse
	}
	found := false
	for _, line := range strings.Split(value, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "[+]etcd ok":
			found = true
		case strings.HasPrefix(line, "[-]etcd "):
			return false, nil
		}
	}
	if !found {
		return false, ErrInvalidResponse
	}
	return true, nil
}

func evaluateNode(node string, required, requiredStatic []string, pods []pod, includeWorkloads bool) Result {
	result := Result{Complete: true, CNIHealthy: true, CriticalDaemonSetsHealthy: true, NodesHealthy: true, Findings: []Finding{}}
	foundCNI := false
	found := map[string]bool{}
	foundStatic := map[string]bool{}
	requiredSet := map[string]bool{}
	for _, name := range required {
		requiredSet[name] = true
	}
	for _, item := range pods {
		if item.Spec.NodeName != node {
			result.Complete = false
			result.NodesHealthy = false
			result.Findings = append(result.Findings, Finding{Code: UnexpectedPod, Severity: "error", Resource: item.Metadata.Name, Message: "targeted Pod query returned a Pod assigned to another node"})
			continue
		}
		if item.Metadata.DeletionTimestamp != nil {
			continue
		}
		if includeWorkloads && podUnhealthy(item) {
			result.NodesHealthy = false
			result.Findings = append(result.Findings, Finding{Code: PodNotHealthy, Severity: "error", Resource: item.Metadata.Namespace + "/" + item.Metadata.Name, Message: "node Pod is not in a healthy phase"})
		}
		for _, name := range requiredStatic {
			if isStaticMirrorPod(item, node, name) {
				foundStatic[name] = true
				if !clusterPodHealthy(item) {
					result.NodesHealthy = false
					result.Findings = append(result.Findings, Finding{Code: StaticPodNotReady, Severity: "error", Resource: name, Message: "required static mirror Pod is not healthy"})
				}
			}
		}
		owner := daemonSetOwner(item)
		ready := podReady(item)
		if owner != "" && item.Metadata.Namespace == "kube-system" {
			if requiredSet[owner] {
				found[owner] = true
				if !ready {
					result.CriticalDaemonSetsHealthy = false
					result.Findings = append(result.Findings, Finding{Code: DaemonSetNotReady, Severity: "error", Resource: owner, Message: "critical DaemonSet Pod is not Ready"})
				}
			}
			if isCNI(item) {
				foundCNI = true
				if !ready {
					result.CNIHealthy = false
					result.Findings = append(result.Findings, Finding{Code: CNIPodNotReady, Severity: "error", Resource: node, Message: "CNI Pod is not Ready"})
				}
			}
		}
	}
	if !foundCNI {
		result.CNIHealthy = false
		result.Findings = append(result.Findings, Finding{Code: CNIPodMissing, Severity: "error", Resource: node, Message: "no CNI Pod was found on the node"})
	}
	for _, name := range required {
		if !found[name] {
			result.CriticalDaemonSetsHealthy = false
			result.Findings = append(result.Findings, Finding{Code: DaemonSetMissing, Severity: "error", Resource: name, Message: "critical DaemonSet Pod was not found on the node"})
		}
	}
	for _, name := range requiredStatic {
		if !foundStatic[name] {
			result.NodesHealthy = false
			result.Findings = append(result.Findings, Finding{Code: StaticPodMissing, Severity: "error", Resource: name, Message: "required static mirror Pod was not found on the node"})
		}
	}
	result.Complete = result.CNIHealthy && result.CriticalDaemonSetsHealthy && result.NodesHealthy
	sortFindings(result.Findings)
	return result
}

func sortFindings(findings []Finding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Code != findings[j].Code {
			return findings[i].Code < findings[j].Code
		}
		return findings[i].Resource < findings[j].Resource
	})
}

func evaluateCluster(nodes, required []string, pods []pod, etcd, dns bool, dnsService string) Result {
	result := Result{Complete: true, CNIHealthy: true, CriticalDaemonSetsHealthy: true, DNSHealthy: dns, NodesHealthy: true, Findings: []Finding{}}
	knownNodes := make(map[string]struct{}, len(nodes))
	for _, node := range nodes {
		knownNodes[node] = struct{}{}
	}
	for _, node := range nodes {
		// CheckCluster deliberately queries one full PodList.  evaluateNode's
		// unexpected-node finding is appropriate for the targeted field-selector
		// query used by CheckNode, but feeding the full list to every node would
		// classify healthy Pods on all the other nodes as unexpected.  Partition
		// the list at this boundary so each node is evaluated only against its
		// own Pods.
		nodePods := make([]pod, 0)
		for _, item := range pods {
			if item.Spec.NodeName == node {
				nodePods = append(nodePods, item)
			}
		}
		nodeResult := evaluateNode(node, required, RequiredM1StaticPodsForNode(node), nodePods, true)
		result.CNIHealthy = result.CNIHealthy && nodeResult.CNIHealthy
		result.CriticalDaemonSetsHealthy = result.CriticalDaemonSetsHealthy && nodeResult.CriticalDaemonSetsHealthy
		result.NodesHealthy = result.NodesHealthy && nodeResult.NodesHealthy
		result.Findings = append(result.Findings, nodeResult.Findings...)
	}
	for _, item := range pods {
		if item.Metadata.DeletionTimestamp != nil {
			continue
		}
		_, known := knownNodes[item.Spec.NodeName]
		if item.Spec.NodeName != "" {
			if !known {
				result.NodesHealthy = false
				result.Findings = append(result.Findings, Finding{Code: UnexpectedPod, Severity: "error", Resource: item.Metadata.Name, Message: "cluster Pod is assigned to a node outside the managed topology"})
			}
		}
		if !known && podUnhealthy(item) {
			result.NodesHealthy = false
			result.Findings = append(result.Findings, Finding{Code: PodNotHealthy, Severity: "error", Resource: item.Metadata.Namespace + "/" + item.Metadata.Name, Message: "cluster Pod is not in a healthy phase"})
		}
	}
	if !etcd {
		result.NodesHealthy = false
		result.Findings = append(result.Findings, Finding{Code: EtcdUnavailable, Severity: "error", Resource: "etcd", Message: "Kubernetes API etcd readiness check did not pass"})
	}
	if !dns {
		if dnsService == "" {
			dnsService = strings.Join(dnsServiceNames, ",")
		}
		result.Findings = append(result.Findings, Finding{Code: DNSUnavailable, Severity: "error", Resource: dnsService, Message: dnsService + " has no ready endpoint"})
	}
	result.Complete = result.CNIHealthy && result.CriticalDaemonSetsHealthy && result.DNSHealthy && result.NodesHealthy
	sortFindings(result.Findings)
	return result
}

func podUnhealthy(item pod) bool {
	switch item.Status.Phase {
	case "Succeeded":
		return false
	case "Running":
		return !clusterPodHealthy(item)
	default:
		return true
	}
}

func isStaticMirrorPod(item pod, node, name string) bool {
	if item.Metadata.Namespace != "kube-system" || item.Metadata.Name != name+"-"+node {
		return false
	}
	_, mirror := item.Metadata.Annotations["kubernetes.io/config.mirror"]
	return mirror
}

func daemonSetOwner(item pod) string {
	for _, owner := range item.Metadata.OwnerReferences {
		if strings.EqualFold(owner.Kind, "DaemonSet") {
			return owner.Name
		}
	}
	return ""
}

func isCNI(item pod) bool {
	values := []string{item.Metadata.Name, daemonSetOwner(item)}
	for key, value := range item.Metadata.Labels {
		values = append(values, key, value)
	}
	for _, value := range values {
		value = strings.ToLower(value)
		if value == "cilium" || strings.HasPrefix(value, "cilium-") || value == "calico-node" || strings.HasPrefix(value, "calico-node-") || strings.Contains(value, "flannel") || value == "weave-net" || strings.HasPrefix(value, "weave-net-") {
			return true
		}
	}
	return false
}

func podReady(item pod) bool {
	if item.Status.Phase == "Succeeded" {
		return true
	}
	if item.Status.Phase != "Running" {
		return false
	}
	for _, condition := range item.Status.Conditions {
		if condition.Type == "Ready" {
			return condition.Status == "True"
		}
	}
	return false
}

// clusterPodHealthy is the whole-cluster counterpart to podReady.  A
// Kubernetes mirror Pod for a static manifest can be Running without a
// Ready condition because the manifest has no readiness probe.  The
// kubelet's mirror annotation is the authoritative, bounded signal that this
// is such a Pod; accepting every Running Pod without a Ready condition would
// make the full verify silently ignore ordinary unhealthy workloads.
func clusterPodHealthy(item pod) bool {
	if podReady(item) {
		return true
	}
	if item.Status.Phase != "Running" || len(item.Status.Conditions) != 0 {
		return false
	}
	_, mirror := item.Metadata.Annotations["kubernetes.io/config.mirror"]
	return mirror
}
