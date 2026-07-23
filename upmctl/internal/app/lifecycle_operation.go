package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// buildLifecycleOperationIntent constructs the full immutable workflow before
// the Claim is published. It has no mutation side effect. The single executor
// digest intentionally binds the ordered, canonical Vagrant/kubectl/
// kubeconfig path tuple; individual process boundaries still independently
// require canonical absolute paths through their closed executors.
func (s *Service) buildLifecycleOperationIntent(deployment upmcontext.Deployment, candidate upmplan.Plan, approved approval.Approval, claim admission.PlanClaim, observed vm.List, target vm.Machine, admitted lifecycleAdmission, request ApplyRequest, leaseID string, leaseToken uint64, createdAt time.Time) (operation.Operation, error) {
	if !lifecycleExecutionCandidate(candidate) {
		return operation.Operation{}, fmt.Errorf("lifecycle Plan is not executable in Phase 3a")
	}
	if s.vmStart == nil || s.vmStop == nil || s.kubectlMaintenance == nil || s.vagrantExecutable == "" || s.kubectlExecutable == "" || admitted.Kubeconfig == "" {
		return operation.Operation{}, fmt.Errorf("closed lifecycle executors or canonical execution bindings are unavailable")
	}
	workspaceDigest, err := upmdigest.Sum(deployment.Workspace)
	if err != nil {
		return operation.Operation{}, err
	}
	vagrantExecutableDigest, err := upmdigest.Sum(s.vagrantExecutable)
	if err != nil {
		return operation.Operation{}, err
	}
	kubectlExecutableDigest, err := upmdigest.Sum(s.kubectlExecutable)
	if err != nil {
		return operation.Operation{}, err
	}
	kubeconfigDigest, err := upmdigest.Sum(admitted.Kubeconfig)
	if err != nil {
		return operation.Operation{}, err
	}
	baseline, err := operation.NewBaselineSnapshot(observed, target.Name)
	if err != nil {
		return operation.Operation{}, err
	}
	nodeName, nodeUID := target.Identity.KubernetesNode, target.Identity.KubernetesNodeUID
	initialBootID := ""
	if candidate.Action == upmplan.ActionVMRestart {
		initialBootID = admitted.Disruption.Snapshot.TargetNode.BootID
	}
	intent := operation.Operation{
		OperationID: claim.OperationID, CreatedAt: createdAt.UTC().Format(time.RFC3339Nano), RequestID: request.RequestID, CLIVersion: request.CLIVersion,
		PlanBinding:        operation.PlanBinding{PlanID: candidate.PlanID, PlanDigest: candidate.PlanDigest},
		ApprovalBinding:    operation.ApprovalBinding{ApprovalID: approved.ApprovalID, ApprovalDigest: approved.ApprovalDigest},
		ClaimBinding:       operation.ClaimBinding{ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt},
		EnvironmentBinding: operation.EnvironmentBinding{EnvironmentID: deployment.EnvironmentID, WorkspaceDigest: workspaceDigest, ManagedEnvironmentDigest: candidate.Basis.ManagedStateDigest},
		Action:             candidate.Action, RiskLevel: candidate.RiskLevel, Scope: candidate.ApprovalScope,
		Target: operation.Target{Name: target.Name, VagrantMachine: target.Name, LibvirtUUID: strings.ToLower(target.Identity.LibvirtUUID), KubernetesNodeName: &nodeName, KubernetesNodeUID: &nodeUID, InternalIP: target.Network.InternalIP, InitialHealth: "RUNNING_HEALTHY", InitialBootID: initialBootID},
		Basis:  candidate.Basis, Baseline: baseline, Fencing: operation.Fencing{LockID: leaseID, Token: leaseToken},
		Executor: operation.Executor{LifecycleBinding: &operation.LifecycleExecutionBinding{
			VagrantExecutablePathDigest: vagrantExecutableDigest,
			KubectlExecutablePathDigest: kubectlExecutableDigest,
			KubeconfigPathDigest:        kubeconfigDigest,
			WorkspaceDigest:             workspaceDigest,
			VagrantEnvironmentPolicy:    operation.EnvironmentPolicyVagrantCleanAllowlist,
			KubectlEnvironmentPolicy:    operation.EnvironmentPolicyKubectlCleanAllowlist,
			TimeoutPolicy:               operation.FixedLifecycleTimeoutPolicy(),
		}},
		Workflow: lifecycleWorkflow(candidate.Action),
	}
	return operation.NewIntent(intent)
}

func lifecycleExecutionCandidate(candidate upmplan.Plan) bool {
	if candidate.Action != upmplan.ActionVMStop && candidate.Action != upmplan.ActionVMRestart {
		return false
	}
	if candidate.Disposition != upmplan.DispositionActionRequired || candidate.RiskLevel != "R2" || candidate.Target.Kind != "VirtualMachine" || candidate.Maintenance == nil || candidate.ApprovalScope != candidate.Action+":"+candidate.Target.Name {
		return false
	}
	role, found := candidate.Maintenance.Topology.Role(candidate.Target.Name)
	return found && role == "worker" && phase3aOrdinaryWorkerName(candidate.Target.Name)
}

func lifecycleWorkflow(action string) []operation.WorkflowStep {
	workflow := []operation.WorkflowStep{
		{StepID: "lifecycle-cordon", StepCode: operation.StepCodeNodeCordon, CommandKind: operation.CommandKubectlCordon, RequiredReceipt: operation.ReceiptCommand},
		{StepID: "lifecycle-drain", StepCode: operation.StepCodeNodeDrain, CommandKind: operation.CommandKubectlDrain, RequiredReceipt: operation.ReceiptCommand},
		{StepID: "lifecycle-stop", StepCode: operation.StepCodeVMStopGraceful, CommandKind: operation.CommandVagrantStop, RequiredReceipt: operation.ReceiptCommand},
	}
	if action == upmplan.ActionVMRestart {
		workflow = append(workflow,
			operation.WorkflowStep{StepID: "lifecycle-start", StepCode: operation.StepCodeVMStartNoProvision, CommandKind: operation.CommandVagrantStart, RequiredReceipt: operation.ReceiptCommand},
			operation.WorkflowStep{StepID: "lifecycle-uncordon", StepCode: operation.StepCodeNodeUncordon, CommandKind: operation.CommandKubectlUncordon, RequiredReceipt: operation.ReceiptCommand},
		)
	}
	return workflow
}
