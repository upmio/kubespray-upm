package app

import (
	"fmt"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// buildClusterOperationIntent constructs, but does not persist, the R3
// cluster Operation. It is intentionally separate from Apply until the Claim,
// per-node receipt, and full verification protocol is complete.
func (s *Service) buildClusterOperationIntent(deployment upmcontext.Deployment, candidate upmplan.Plan, approved approval.Approval, claim admission.PlanClaim, observed vm.List, request ApplyRequest, leaseID string, leaseToken uint64, createdAt time.Time) (operation.Operation, error) {
	if !clusterApprovalCandidate(candidate) {
		return operation.Operation{}, fmt.Errorf("cluster Plan is not a closed R3 approval candidate")
	}
	if s.clusterVagrant == nil || s.vagrantExecutable == "" {
		return operation.Operation{}, fmt.Errorf("closed cluster Vagrant executor or canonical executable is unavailable")
	}
	workspaceDigest, err := upmdigest.Sum(deployment.Workspace)
	if err != nil {
		return operation.Operation{}, err
	}
	vagrantDigest, err := upmdigest.Sum(s.vagrantExecutable)
	if err != nil {
		return operation.Operation{}, err
	}
	baseline, err := operation.NewClusterBaselineSnapshot(observed)
	if err != nil {
		return operation.Operation{}, err
	}
	workflow, err := clusterOperationWorkflow(candidate)
	if err != nil {
		return operation.Operation{}, err
	}
	return operation.NewIntent(operation.Operation{
		OperationID: claim.OperationID, CreatedAt: createdAt.UTC().Format(time.RFC3339Nano), RequestID: request.RequestID, CLIVersion: request.CLIVersion,
		PlanBinding:        operation.PlanBinding{PlanID: candidate.PlanID, PlanDigest: candidate.PlanDigest},
		ApprovalBinding:    operation.ApprovalBinding{ApprovalID: approved.ApprovalID, ApprovalDigest: approved.ApprovalDigest},
		ClaimBinding:       operation.ClaimBinding{ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt},
		EnvironmentBinding: operation.EnvironmentBinding{EnvironmentID: deployment.EnvironmentID, WorkspaceDigest: workspaceDigest, ManagedEnvironmentDigest: candidate.Basis.ManagedStateDigest},
		Action:             candidate.Action, RiskLevel: candidate.RiskLevel, Scope: candidate.ApprovalScope, Target: operation.Target{Kind: "Cluster", Name: "cluster", Role: "cluster"},
		Basis: candidate.Basis, Baseline: baseline, Fencing: operation.Fencing{LockID: leaseID, Token: leaseToken},
		Executor: operation.Executor{ClusterBinding: &operation.ClusterExecutionBinding{VagrantExecutablePathDigest: vagrantDigest, WorkspaceDigest: workspaceDigest, VagrantEnvironmentPolicy: operation.EnvironmentPolicyVagrantCleanAllowlist, HaltExecutionTimeoutSeconds: operation.LifecycleHaltExecutionTimeoutSeconds, StartExecutionTimeoutSeconds: operation.LifecycleStartExecutionTimeoutSeconds, PostconditionTimeoutSeconds: operation.LifecyclePostconditionTimeoutSeconds}},
		Workflow: workflow,
	})
}

func clusterOperationWorkflow(candidate upmplan.Plan) ([]operation.WorkflowStep, error) {
	if err := upmplan.ValidateActionContract(candidate); err != nil {
		return nil, err
	}
	result := make([]operation.WorkflowStep, 0, len(candidate.Steps)-1)
	for index, step := range candidate.Steps[1:] {
		var (
			stepCode, command, suffix string
		)
		switch step.Code {
		case "VAGRANT_HALT":
			stepCode, command, suffix = operation.StepCodeClusterHalt, operation.CommandVagrantStop, "halt"
		case "VAGRANT_UP_NO_PROVISION":
			stepCode, command, suffix = operation.StepCodeClusterUp, operation.CommandVagrantStart, "start"
		default:
			return nil, fmt.Errorf("cluster Plan contains unsupported operation step %q", step.Code)
		}
		result = append(result, operation.WorkflowStep{StepID: fmt.Sprintf("cluster-%02d-%s", index+1, suffix), StepCode: stepCode, CommandKind: command, Resource: step.Resource, RequiredReceipt: operation.ReceiptCommand})
	}
	return result, nil
}
