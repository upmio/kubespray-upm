package app

// This file contains the read-only verification/report surface.  It is kept
// separate from lifecycle execution deliberately: verify and report may be
// called by an operator or a Skill at any time and must never create a Plan,
// Approval, Claim, Operation, lock, or target-environment side effect.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/clusterhealth"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// NodeView is the stable, secret-free projection used by node list/status and
// the report.  It intentionally contains observations already collected by
// the VM service and does not expose kubectl output or credentials.
type NodeView struct {
	Name          string `json:"name"`
	Index         int    `json:"index"`
	Role          string `json:"role"`
	Health        string `json:"health"`
	VagrantState  string `json:"vagrantState"`
	LibvirtState  string `json:"libvirtState"`
	Kubernetes    string `json:"kubernetesState"`
	Ready         bool   `json:"ready"`
	Unschedulable bool   `json:"unschedulable"`
	NodeUID       string `json:"nodeUid,omitempty"`
	InternalIP    string `json:"internalIp,omitempty"`
	BootID        string `json:"bootId,omitempty"`
	LibvirtUUID   string `json:"libvirtUuid,omitempty"`
	SSHState      string `json:"sshState"`
	Expected      bool   `json:"expected"`
	Managed       bool   `json:"managed"`
}

type NodeListResult struct {
	EnvironmentID string       `json:"environmentId"`
	Workspace     string       `json:"workspace"`
	CheckedAt     string       `json:"checkedAt"`
	Complete      bool         `json:"complete"`
	Nodes         []NodeView   `json:"nodes"`
	Findings      []vm.Finding `json:"findings"`
}

type VerificationResult struct {
	EnvironmentID string                `json:"environmentId"`
	Workspace     string                `json:"workspace"`
	CheckedAt     string                `json:"checkedAt"`
	Complete      bool                  `json:"complete"`
	Status        string                `json:"status"`
	Nodes         []NodeView            `json:"nodes"`
	ClusterHealth clusterhealth.Result  `json:"clusterHealth"`
	Findings      []VerificationFinding `json:"findings"`
}

type VerificationFinding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Scope    string `json:"scope"`
	Resource string `json:"resource,omitempty"`
	Message  string `json:"message"`
}

// Report is intentionally a current-state report when no Operation is
// supplied.  An Apply operation already has its immutable before/after
// journal; report generation must not invent a before state or mutate it.
type Report struct {
	ReportVersion string             `json:"reportVersion"`
	GeneratedAt   string             `json:"generatedAt"`
	EnvironmentID string             `json:"environmentId"`
	Workspace     string             `json:"workspace"`
	Complete      bool               `json:"complete"`
	Verification  VerificationResult `json:"verification"`
	Notes         []string           `json:"notes"`
}

func (s *Service) ListNodes(ctx context.Context, cwd, workspace string, now time.Time) (NodeListResult, *Error) {
	list, appErr := s.ListVMs(ctx, cwd, workspace)
	if appErr != nil {
		return NodeListResult{}, appErr
	}
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return NodeListResult{}, appErr
	}
	result := NodeListResult{EnvironmentID: deployment.EnvironmentID, Workspace: list.Workspace, CheckedAt: now.UTC().Format(time.RFC3339Nano), Complete: list.Sources.Vagrant == "observed" && list.Sources.Libvirt == "observed", Nodes: projectNodes(list), Findings: append([]vm.Finding(nil), list.Findings...)}
	for _, machine := range list.Machines {
		if machine.Health == "UNKNOWN" || machine.Health == "INCONSISTENT" || machine.Health == "ORPHANED" || machine.Health == "MISSING" {
			result.Complete = false
		}
	}
	return result, nil
}

func (s *Service) NodeStatus(ctx context.Context, cwd, workspace, node string, now time.Time) (NodeView, *Error) {
	if !validNodeName(node) {
		return NodeView{}, &Error{Code: "UPMCTL_NODE_INVALID", Message: fmt.Sprintf("node %q is invalid", node), Remediation: "use a managed node name such as k8s-3", ExitCode: 2}
	}
	result, appErr := s.ListNodes(ctx, cwd, workspace, now)
	if appErr != nil {
		return NodeView{}, appErr
	}
	for _, value := range result.Nodes {
		if value.Name == node {
			return value, nil
		}
	}
	return NodeView{}, &Error{Code: "UPMCTL_NODE_NOT_FOUND", Message: fmt.Sprintf("node %q was not found", node), Details: map[string]any{"node": node}, Remediation: "run upmctl node list and use an exact managed node name", ExitCode: 3}
}

func (s *Service) Verify(ctx context.Context, cwd, workspace string, now time.Time) (VerificationResult, *Error) {
	list, appErr := s.ListVMs(ctx, cwd, workspace)
	if appErr != nil {
		return VerificationResult{}, appErr
	}
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return VerificationResult{}, appErr
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	result := VerificationResult{EnvironmentID: deployment.EnvironmentID, Workspace: list.Workspace, CheckedAt: now.UTC().Format(time.RFC3339Nano), Status: "BLOCKED", Nodes: projectNodes(list), Findings: []VerificationFinding{}}
	for _, finding := range list.Findings {
		result.Findings = append(result.Findings, VerificationFinding{Code: finding.Code, Severity: finding.Severity, Scope: finding.Source, Resource: finding.Resource, Message: finding.Message})
	}
	if !validation.Safe || !validation.Valid || !validation.Complete {
		result.Findings = append(result.Findings, VerificationFinding{Code: "UPMCTL_CONFIG_INVALID", Severity: "error", Scope: "config", Message: "config.rb is not safe and complete"})
		return result, nil
	}
	if s.kubectlExecutable == "" || deployment.Kubeconfig == "" {
		result.Findings = append(result.Findings, VerificationFinding{Code: "CLUSTER_HEALTH_DEPENDENCY_UNAVAILABLE", Severity: "error", Scope: "kubernetes", Message: "kubectl or kubeconfig is unavailable"})
		return result, nil
	}
	checker, err := clusterhealth.New(s.commandRunner)
	if err != nil {
		result.Findings = append(result.Findings, VerificationFinding{Code: "CLUSTER_HEALTH_CHECKER_UNAVAILABLE", Severity: "error", Scope: "kubernetes", Message: "Kubernetes health checker is unavailable"})
		return result, nil
	}
	health, checkErr := checker.CheckCluster(ctx, clusterhealth.ClusterRequest{KubectlExecutable: s.kubectlExecutable, Kubeconfig: deployment.Kubeconfig, Nodes: managedClusterNodes(list), CriticalDaemonSets: requiredCriticalDaemonSets(validation.Config), Timeout: 2 * time.Minute})
	result.ClusterHealth = health
	for _, finding := range health.Findings {
		result.Findings = append(result.Findings, VerificationFinding{Code: finding.Code, Severity: finding.Severity, Scope: "kubernetes", Resource: finding.Resource, Message: finding.Message})
	}
	if checkErr != nil {
		result.Findings = append(result.Findings, VerificationFinding{Code: "CLUSTER_HEALTH_CHECK_FAILED", Severity: "error", Scope: "kubernetes", Message: "Kubernetes health queries did not complete"})
	}
	result.Complete = checkErr == nil && health.Complete && observedStateSafe(list)
	if result.Complete {
		result.Status = "VERIFIED"
	} else {
		result.Status = "BLOCKED"
	}
	sort.SliceStable(result.Findings, func(i, j int) bool { return result.Findings[i].Code < result.Findings[j].Code })
	return result, nil
}

func (s *Service) GenerateReport(ctx context.Context, cwd, workspace string, now time.Time) (Report, *Error) {
	verification, appErr := s.Verify(ctx, cwd, workspace, now)
	if appErr != nil {
		return Report{}, appErr
	}
	return Report{ReportVersion: "upmctl.report/v1", GeneratedAt: now.UTC().Format(time.RFC3339Nano), EnvironmentID: verification.EnvironmentID, Workspace: verification.Workspace, Complete: verification.Complete, Verification: verification, Notes: []string{"current-state report; operation before/after evidence remains in the immutable Operation journal"}}, nil
}

func projectNodes(list vm.List) []NodeView {
	result := make([]NodeView, 0, len(list.Machines))
	for _, machine := range list.Machines {
		result = append(result, NodeView{Name: machine.Name, Index: machine.Index, Role: machine.Role, Health: machine.Health, VagrantState: machine.VagrantState, LibvirtState: machine.LibvirtState, Kubernetes: machine.KubernetesState, Ready: machine.Kubernetes.Ready, Unschedulable: machine.Kubernetes.Unschedulable, NodeUID: machine.Identity.KubernetesNodeUID, InternalIP: machine.Network.InternalIP, BootID: machine.Kubernetes.BootID, LibvirtUUID: machine.Identity.LibvirtUUID, SSHState: machine.Network.SSHState, Expected: machine.Expected, Managed: machine.Managed})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Index < result[j].Index })
	return result
}

func validNodeName(value string) bool {
	if len(value) != 5 || !strings.HasPrefix(value, "k8s-") {
		return false
	}
	for _, ch := range value[4:] {
		if ch < '1' || ch > '8' {
			return false
		}
	}
	return true
}
