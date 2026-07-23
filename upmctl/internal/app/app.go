package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	upmapproval "github.com/upmio/kubespray-upm/upmctl/internal/approval"
	"github.com/upmio/kubespray-upm/upmctl/internal/buildinfo"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
	upmdisruption "github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/clustervagrant"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/kubectlmaintenance"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstop"
	upminventory "github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/managedenv"
	"github.com/upmio/kubespray-upm/upmctl/internal/nodehealth"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/readiness"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	upmstatus "github.com/upmio/kubespray-upm/upmctl/internal/status"
	upmtopology "github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

type Capability struct {
	Name        string `json:"name"`
	Available   bool   `json:"available"`
	Description string `json:"description"`
}

type Capabilities struct {
	Phase        string       `json:"phase"`
	Capabilities []Capability `json:"capabilities"`
}

type Error struct {
	Code        string
	Message     string
	Details     map[string]any
	Remediation string
	ExitCode    int
}

func (e *Error) Error() string { return e.Message }

type Service struct {
	vm                    *vm.Service
	commandRunner         runner.Runner
	vmStart               *vmstart.Executor
	vmStop                *vmstop.Executor
	clusterVagrant        *clustervagrant.Executor
	kubectlMaintenance    *kubectlmaintenance.Executor
	vagrantExecutable     string
	kubectlExecutable     string
	disruptionChecker     *upmdisruption.Checker
	observe               func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error)
	postcondition         func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence
	postconditionNow      func() time.Time
	postconditionWait     func(context.Context, time.Duration) error
	postconditionTimeout  time.Duration
	postconditionInterval time.Duration
	mutationEnv           func() (vmstart.Environment, error)
}

type ConfigValidation struct {
	Context    upmcontext.Deployment `json:"context"`
	Validation upmconfig.Result      `json:"validation"`
	Executable bool                  `json:"executable"`
}

func New(commandRunner runner.Runner) *Service {
	vmService := vm.NewService(commandRunner)
	executor, _ := vmstart.New(commandRunner)
	stopExecutor, _ := vmstop.New(commandRunner)
	clusterExecutor, _ := clustervagrant.New(commandRunner)
	maintenanceExecutor, _ := kubectlmaintenance.New(commandRunner)
	vagrantExecutable, _ := resolveExecutable("vagrant")
	kubectlExecutable, _ := resolveExecutable("kubectl")
	disruptionChecker, _ := upmdisruption.New(commandRunner)
	service := &Service{
		vm: vmService, commandRunner: commandRunner, vmStart: executor, vmStop: stopExecutor, clusterVagrant: clusterExecutor, kubectlMaintenance: maintenanceExecutor,
		vagrantExecutable: vagrantExecutable, kubectlExecutable: kubectlExecutable, disruptionChecker: disruptionChecker,
		mutationEnv:      hostMutationEnvironment,
		postconditionNow: time.Now, postconditionWait: waitContext,
		postconditionTimeout: defaultVerifyTimeout, postconditionInterval: 5 * time.Second,
	}
	service.observe = vmService.List
	service.postcondition = unavailablePostconditionEvidence
	if checker, err := nodehealth.New(commandRunner); err == nil {
		if kubectlExecutable != "" {
			service.postcondition = func(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config, machine vm.Machine) postconditionEvidence {
				result, checkErr := checker.Check(ctx, nodehealth.Request{KubectlExecutable: kubectlExecutable, Kubeconfig: deployment.Kubeconfig, Node: machine.Name, CriticalDaemonSets: requiredCriticalDaemonSets(config), Timeout: 30 * time.Second})
				codes := make([]string, 0, len(result.Findings)+1)
				for _, finding := range result.Findings {
					codes = append(codes, finding.Code)
				}
				if checkErr != nil && len(codes) == 0 {
					codes = append(codes, "UPMCTL_NODE_HEALTH_OBSERVATION_FAILED")
				}
				cni, daemons := result.CNIHealthy, result.CriticalDaemonSetsHealthy
				return postconditionEvidence{CNIHealthy: &cni, CriticalDaemonSetsHealthy: &daemons, Complete: checkErr == nil && result.Complete, Codes: codes}
			}
		}
	}
	return service
}

func waitContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func requiredCriticalDaemonSets(config upmconfig.Config) []string {
	result := []string{config.NetworkPlugin + "-node"}
	if config.NetworkPlugin == "cilium" {
		result[0] = "cilium"
	}
	if config.NetworkPlugin != "cilium" || !config.Cilium.KubeProxyReplacement {
		result = append(result, "kube-proxy")
	}
	return result
}

func resolveExecutable(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(filepath.Clean(absolute))
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(canonical)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s is not a canonical regular executable", name)
	}
	return filepath.Clean(canonical), nil
}

func (s *Service) Version() buildinfo.Info {
	return buildinfo.Current()
}

func (s *Service) Capabilities() Capabilities {
	return Capabilities{
		Phase: "phase-3c-cluster-lifecycle-in-progress",
		Capabilities: []Capability{
			{Name: "environment.adopt", Available: true, Description: "safely adopt an existing legacy libvirt Vagrant workspace without executing it"},
			{Name: "context.discover", Available: true, Description: "discover repository and deployment workspace"},
			{Name: "config.validate", Available: true, Description: "parse and validate the supported config.rb subset without executing Ruby"},
			{Name: "status", Available: true, Description: "aggregate context, config and managed VM observed state"},
			{Name: "vm.observe.basic", Available: true, Description: "list and query VM state for digest-bound managed workspaces"},
			{Name: "vm.observe.full", Available: true, Description: "correlate topology, identity, IP, resources, disks and SSH endpoint metadata"},
			{Name: "vm.inspect", Available: true, Description: "return the complete Phase 1b read-only VM inspection"},
			{Name: "plan.vm.start", Available: true, Description: "create an immutable VM start plan for later admission"},
			{Name: "plan.vm.stop", Available: true, Description: "create an immutable Phase 3a ordinary-Worker VM stop Plan with inventory and disruption evidence"},
			{Name: "plan.vm.restart", Available: true, Description: "create an immutable Phase 3a ordinary-Worker VM restart Plan with inventory, disruption and boot-ID evidence"},
			{Name: "plan.cluster.lifecycle", Available: true, Description: "create immutable fixed-topology R3 cluster start, stop, or restart Plans; human Approval, read-only Preflight, and admission-only Apply are available; VM/Kubernetes execution is not released"},
			{Name: "plan.get", Available: true, Description: "read and inspect an immutable persisted Plan"},
			{Name: "plan.validate", Available: true, Description: "validate Plan integrity, expiry and local workspace bindings"},
			{Name: "preflight.plan", Available: true, Description: "re-observe read-only state and report current Apply readiness"},
			{Name: "plan.apply", Available: true, Description: "apply an approved ordinary-Worker vm.start, vm.stop, or vm.restart Plan through fixed executors"},
			{Name: "approval.manage", Available: true, Description: "prepare, grant, inspect, list and revoke immutable local human approval evidence; R3 cluster Approval is audit-only until its executor is delivered"},
			{Name: "operation.get", Available: true, Description: "strictly rebuild and inspect an immutable Operation journal"},
			{Name: "operation.manage", Available: true, Description: "cancel before step start; observation-resume is limited to vm.start and lifecycle workflows never replay"},
			{Name: "executor.vm.start", Available: true, Description: "start an existing stopped ordinary Worker without provisioning"},
			{Name: "vm.mutate", Available: true, Description: "limited to approved ordinary-Worker vm.start and Phase 3a vm.stop/vm.restart workflows"},
			{Name: "cluster.deploy", Available: false, Description: "planned for a later phase"},
			{Name: "node.scale", Available: false, Description: "planned for a later phase"},
			{Name: "addon.manage", Available: false, Description: "planned for a later phase"},
			{Name: "mcp.server", Available: false, Description: "V1 reserves the adapter contract only"},
		},
	}
}

type EnvironmentAdoptionEvidence struct {
	Reason          string
	Terminal        string
	ChallengeDigest string
	RequestID       string
	CLIVersion      string
}

func (s *Service) PrepareEnvironmentAdoption(cwd, workspace, environmentID string) (managedenv.State, *Error) {
	if workspace == "" {
		return managedenv.State{}, &Error{Code: "UPMCTL_WORKSPACE_REQUIRED", Message: "environment adopt requires an explicit --workspace", Remediation: "pass the existing legacy deployment workspace with --workspace PATH", ExitCode: 2}
	}
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return managedenv.State{}, appErr
	}
	state, err := managedenv.Prepare(deployment.Workspace, environmentID)
	if err != nil {
		return managedenv.State{}, managedEnvironmentError(err, deployment.Workspace)
	}
	return state, nil
}

func (s *Service) AdoptEnvironment(cwd, workspace, environmentID string, evidence EnvironmentAdoptionEvidence, now time.Time) (managedenv.State, *Error) {
	state, appErr := s.PrepareEnvironmentAdoption(cwd, workspace, environmentID)
	if appErr != nil {
		return managedenv.State{}, appErr
	}
	actor, actorErr := observeLocalActor()
	if actorErr != nil {
		return managedenv.State{}, actorErr
	}
	state, err := managedenv.BindAdoption(state, managedenv.ActorObservation{
		Subject: actor.Subject, UID: actor.UID, Username: actor.Username, Hostname: actor.Hostname,
	}, managedenv.PresenceObservation{
		Terminal: evidence.Terminal, ChallengeDigest: evidence.ChallengeDigest,
	}, evidence.Reason, evidence.RequestID, evidence.CLIVersion, now)
	if err != nil {
		return managedenv.State{}, &Error{Code: "UPMCTL_ADOPTION_EVIDENCE_INVALID", Message: err.Error(), Remediation: "rerun adoption directly from a local controlling terminal", ExitCode: 3}
	}
	store := managedenv.NewStore(state.Workspace)
	if _, err := store.Save(state); err != nil {
		return managedenv.State{}, managedEnvironmentError(err, state.Workspace)
	}
	finalDeployment, err := upmcontext.Discover(cwd, state.Workspace)
	if err != nil || !finalDeployment.Managed || finalDeployment.Trust != upmcontext.TrustManagedValid || finalDeployment.EnvironmentID != environmentID {
		message := "published managed environment identity did not pass strict readback validation"
		if err != nil {
			message = err.Error()
		}
		_ = store.Rollback(state)
		return managedenv.State{}, &Error{Code: "UPMCTL_MANAGED_STATE_STORE_FAILED", Message: message, Details: map[string]any{"workspace": state.Workspace}, Remediation: "do not execute the workspace; inspect .upmctl/state.json and its bound source files", ExitCode: 70}
	}
	return state, nil
}

func managedEnvironmentError(err error, workspace string) *Error {
	failure := managedenv.FailureOf(err)
	details := map[string]any{"workspace": workspace}
	switch failure.Code {
	case managedenv.FailureInvalidEnvironmentID:
		return &Error{Code: "UPMCTL_ENVIRONMENT_ID_INVALID", Message: failure.Reason, Details: details, Remediation: "use an ID such as env-lab-01", ExitCode: 2}
	case managedenv.FailureAlreadyControlled, managedenv.FailureStateExists:
		return &Error{Code: "UPMCTL_ENVIRONMENT_ALREADY_CONTROLLED", Message: failure.Reason, Details: details, Remediation: "inspect the existing .upmctl state; adoption never overwrites or merges control-state", ExitCode: 3}
	case managedenv.FailureConfigInvalid:
		return &Error{Code: "UPMCTL_CONFIG_INVALID", Message: failure.Reason, Details: details, Remediation: "make config.rb pass safe, complete config validation before adoption", ExitCode: 3}
	case managedenv.FailureUnsupportedProvider:
		return &Error{Code: "UPMCTL_PROVIDER_UNSUPPORTED", Message: failure.Reason, Details: details, Remediation: "adopt only a workspace whose expected machines have libvirt Vagrant metadata and no other provider metadata", ExitCode: 3}
	case managedenv.FailureMetadataInvalid:
		return &Error{Code: "UPMCTL_VAGRANT_METADATA_INVALID", Message: failure.Reason, Details: details, Remediation: "repair missing, unknown, unsafe, invalid, or duplicate Vagrant libvirt machine identities", ExitCode: 3}
	case managedenv.FailureUnsafeWorkspace:
		return &Error{Code: "UPMCTL_WORKSPACE_UNSAFE", Message: failure.Reason, Details: details, Remediation: "use a real local workspace with bounded regular files and no symlinked identity paths", ExitCode: 3}
	default:
		return &Error{Code: "UPMCTL_MANAGED_STATE_STORE_FAILED", Message: failure.Reason, Details: details, Remediation: "inspect workspace ownership, .upmctl path identity, permissions, and free space", ExitCode: 70}
	}
}

func (s *Service) GetPlan(cwd, workspace, planID string, now time.Time) (readiness.PlanInspection, *Error) {
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return readiness.PlanInspection{}, appErr
	}
	if deployment.Workspace == "" {
		return readiness.PlanInspection{}, workspaceNotFound(deployment)
	}
	candidate, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil {
		return readiness.PlanInspection{}, appErr
	}
	inspection, err := readiness.BuildInspection(candidate, now)
	if err != nil {
		return readiness.PlanInspection{}, invalidPlanError(planID, err)
	}
	return inspection, nil
}

func (s *Service) ValidatePlan(cwd, workspace, planID string, now time.Time) (readiness.PlanValidation, *Error) {
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return readiness.PlanValidation{}, appErr
	}
	if deployment.Workspace == "" {
		return readiness.PlanValidation{}, workspaceNotFound(deployment)
	}
	candidate, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil {
		return readiness.PlanValidation{}, appErr
	}
	current := localCurrentState(deployment)
	return readiness.BuildValidation(readiness.ValidationInput{Plan: candidate, Now: now, Current: current}), nil
}

func (s *Service) PreflightPlan(ctx context.Context, cwd, workspace, planID string, clock func() time.Time) (readiness.PreflightResult, *Error) {
	if clock == nil {
		clock = time.Now
	}
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return readiness.PreflightResult{}, appErr
	}
	if deployment.Workspace == "" {
		return readiness.PreflightResult{}, workspaceNotFound(deployment)
	}
	candidate, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil {
		return readiness.PreflightResult{}, appErr
	}
	current := localCurrentState(deployment)
	validation := upmconfig.Result{}
	var lifecycleState *readiness.MaintenanceCurrentState
	var clusterState *readiness.ClusterCurrentState
	if deployment.ConfigFile != "" {
		validation = upmconfig.ParseFile(deployment.ConfigFile)
	}
	if deployment.Managed && deployment.Trust == upmcontext.TrustManagedValid && validation.Safe && validation.Valid && validation.Complete {
		observed, err := s.vm.List(ctx, deployment, validation.Config)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return readiness.PreflightResult{}, &Error{Code: "UPMCTL_INTERRUPTED", Message: err.Error(), Remediation: "rerun preflight with a longer --timeout", ExitCode: 6}
			}
			return readiness.PreflightResult{}, &Error{Code: "UPMCTL_VM_OBSERVE_FAILED", Message: err.Error(), Remediation: "restore read-only observation before rerunning preflight", ExitCode: 4}
		}
		observedDigest, err := upmplan.ObservedDigest(observed)
		if err != nil {
			return readiness.PreflightResult{}, &Error{Code: "UPMCTL_PREFLIGHT_FAILED", Message: err.Error(), ExitCode: 70}
		}
		current.ObservedStateDigest = observedDigest
		current.ObservedStateStatus = readiness.StateValid
		current.ObservedStateSafe = observedStateSafe(observed)
		if candidate.Action == upmplan.ActionVMStop || candidate.Action == upmplan.ActionVMRestart {
			admission, lifecycleErr := s.verifyLifecycleAdmission(ctx, deployment, validation.Config, candidate, observed)
			// A lifecycle admission failure is an expected, operator-actionable
			// readiness outcome (inventory/PDB/identity/scheduling drift), not an
			// opaque failure of `preflight`. Preserve interruption as an actual
			// request interruption; all other cases are rendered as BLOCKED checks.
			if lifecycleErr != nil && lifecycleErr.Code == "UPMCTL_INTERRUPTED" {
				return readiness.PreflightResult{}, lifecycleErr
			}
			lifecycleState = lifecyclePreflightState(admission, lifecycleErr)
		}
		if clusterApprovalCandidate(candidate) {
			clusterState = clusterPreflightState(deployment.Workspace, validation.Config, candidate, observed)
		}
	}

	// Re-read all local bindings and the immutable Plan after observation so a
	// concurrent local edit cannot pass on values captured before the check.
	finalDeployment, finalErr := s.DiscoverContext(cwd, workspace)
	if finalErr != nil {
		return readiness.PreflightResult{}, finalErr
	}
	finalLocal := localCurrentState(finalDeployment)
	current.EnvironmentID = finalLocal.EnvironmentID
	current.ConfigDigest, current.ConfigStatus = finalLocal.ConfigDigest, finalLocal.ConfigStatus
	current.ManagedStateDigest, current.ManagedStateStatus = finalLocal.ManagedStateDigest, finalLocal.ManagedStateStatus
	finalPlan, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil {
		return readiness.PreflightResult{}, appErr
	}
	if !reflect.DeepEqual(finalPlan, candidate) {
		return readiness.PreflightResult{}, invalidPlanError(planID, fmt.Errorf("Plan changed while preflight was observing the environment"))
	}
	checkedAt := clock()
	approvalStatus, _, claim, approvalErr := inspectApprovalState(finalDeployment.Workspace, finalPlan, checkedAt)
	if approvalErr != nil {
		return readiness.PreflightResult{}, approvalErr
	}
	admissionStatus, operationStatus, operationErr := preflightOperationState(finalDeployment.Workspace, finalPlan, approvalStatus, claim, checkedAt)
	if operationErr != nil {
		return readiness.PreflightResult{}, operationErr
	}
	return readiness.BuildPreflight(readiness.PreflightInput{
		Plan: candidate, Now: checkedAt, Current: current, ApprovalStatus: approvalStatus,
		ExecutorAvailable: phase2b2b1WorkerStart(candidate) || phase3aLifecycleExecutionCandidate(candidate), ConcurrencyAvailable: true,
		AdmissionStatus: admissionStatus, OperationStatus: operationStatus, Maintenance: lifecycleState, Cluster: clusterState,
	}), nil
}

// clusterPreflightState re-binds only the fixed M1 inventory and aggregate
// power state. It performs no Kubernetes mutation and does not create any
// control-plane artifact. The generic observed-state digest check binds the
// complete VM identity set independently.
func clusterPreflightState(workspace string, config upmconfig.Config, candidate upmplan.Plan, observed vm.List) *readiness.ClusterCurrentState {
	result := &readiness.ClusterCurrentState{InventoryStatus: readiness.StateUnavailable}
	inventoryResult, err := upminventory.Load(workspace, lifecycleExpectedNodeNames(config))
	if err != nil {
		switch {
		case errors.Is(err, upminventory.ErrInvalid), errors.Is(err, upminventory.ErrUnsafe):
			result.InventoryStatus, result.FailureCode = readiness.StateInvalid, readiness.CodeClusterTopologyInvalid
		default:
			result.FailureCode = readiness.CodeClusterTopologyUnavailable
		}
		return result
	}
	result.InventoryDigest, result.InventoryStatus = inventoryResult.SemanticDigest, readiness.StateValid
	binding, err := upmtopology.Bind(inventoryResult)
	if err != nil {
		result.InventoryStatus, result.FailureCode = readiness.StateInvalid, readiness.CodeClusterTopologyInvalid
		return result
	}
	result.TopologySafe = true
	result.PowerState = clusterPowerState(observed, binding)
	result.PowerStateSafe = result.PowerState == "RUNNING" || result.PowerState == "STOPPED"
	if !result.PowerStateSafe {
		result.FailureCode = readiness.CodeClusterPowerState
	}
	return result
}

// preflightOperationState projects the immutable Admission/Operation pair
// without mutating it. CLAIMED is reported only when the exact Claim and its
// Operation both validate. An intent left before Claim publication remains an
// OPEN, permanently blocked Operation; it is never disguised as CLAIMED and
// never treated as READY for ordinary Apply.
func preflightOperationState(workspace string, candidate upmplan.Plan, approvalStatus string, claim *admission.PlanClaim, checkedAt time.Time) (string, string, *Error) {
	switch approvalStatus {
	case readiness.ApprovalClaimed:
		if claim == nil {
			return "INVALID", "", applyError("UPMCTL_OPERATION_INVALID", "CLAIMED approval state is missing its Plan Claim", "inspect immutable Admission and Operation storage", 3)
		}
		inspection, err := operation.NewStore(workspace).Inspect(claim.OperationID, checkedAt)
		if err != nil {
			return "INVALID", "", applyError("UPMCTL_OPERATION_INVALID", "Claimed Operation cannot be reconstructed: "+err.Error(), "do not replay Apply; inspect immutable Admission and Operation storage", 3)
		}
		if _, err := operation.AttachClaim(inspection, *claim); err != nil {
			return "INVALID", "", applyError("UPMCTL_OPERATION_INVALID", err.Error(), "do not replay Apply; inspect exact Claim and Operation bindings", 3)
		}
		return "CLAIMED", inspection.Status, nil
	case readiness.ApprovalRevoked:
		return "REVOKED", "", nil
	case readiness.ApprovalInvalid:
		return "INVALID", "", nil
	case readiness.ApprovalApproved:
		approved, err := upmapproval.NewStore(workspace).ReadByPlan(candidate.PlanID)
		if err != nil {
			return "INVALID", "", applyError("UPMCTL_APPROVAL_INVALID", err.Error(), "inspect immutable Approval storage", 3)
		}
		operationID, err := admission.DeriveOperationID(candidate.PlanID, approved.ApprovalID, candidate.EnvironmentID, candidate.Action, candidate.ApprovalScope)
		if err != nil {
			return "INVALID", "", applyError("UPMCTL_OPERATION_INVALID", err.Error(), "generate a new Plan and Approval", 3)
		}
		inspection, err := operation.NewStore(workspace).Inspect(operationID, checkedAt)
		if errors.Is(err, operation.ErrOperationNotFound) {
			return "OPEN", "", nil
		}
		if err != nil {
			return "INVALID", "", applyError("UPMCTL_OPERATION_INVALID", err.Error(), "do not replay Apply; inspect immutable Operation storage", 3)
		}
		if inspection.Operation.PlanBinding.PlanID != candidate.PlanID || inspection.Operation.PlanBinding.PlanDigest != candidate.PlanDigest || inspection.Operation.ApprovalBinding.ApprovalID != approved.ApprovalID || inspection.Operation.ApprovalBinding.ApprovalDigest != approved.ApprovalDigest {
			return "INVALID", "", applyError("UPMCTL_OPERATION_INVALID", "Existing Operation does not match the Plan and Approval", "do not replay Apply; inspect immutable Operation storage", 3)
		}
		if inspection.Journal.EntryCount != 0 && !(inspection.Terminal != nil && (inspection.Status == "BLOCKED" || inspection.Status == "FAILED") && inspection.SideEffectState == "NOT_STARTED") {
			return "INVALID", "", applyError("UPMCTL_OPERATION_INVALID", "Operation journal exists without its exact Plan Claim", "do not replay Apply; inspect the crash boundary", 3)
		}
		return "OPEN", inspection.Status, nil
	default:
		return "OPEN", "", nil
	}
}

func phase2b2b1WorkerStart(candidate upmplan.Plan) bool {
	if candidate.Action != upmplan.ActionVMStart || candidate.Disposition != upmplan.DispositionActionRequired || candidate.RiskLevel != "R1" || candidate.Target.Kind != "VirtualMachine" {
		return false
	}
	name := candidate.Target.Name
	return len(name) == len("k8s-3") && name >= "k8s-3" && name <= "k8s-8"
}

// phase3aLifecycleExecutionCandidate deliberately adds an exact node-name
// check around the immutable Plan contract.  Do not rely on lexical ranges
// alone: for example, k8s-30 sorts between k8s-3 and k8s-8 but is not an M1
// ordinary Worker target.
func phase3aLifecycleExecutionCandidate(candidate upmplan.Plan) bool {
	return lifecycleExecutionCandidate(candidate) && phase3aOrdinaryWorkerName(candidate.Target.Name)
}

// planOnlyCapabilityError is intentionally shared by Application callers,
// rather than relying on CLI routing. Lifecycle Plans outside the released
// Phase 3a ordinary-Worker executor boundary remain auditable planning
// artifacts and cannot enter Approval or Apply.
func planOnlyCapabilityError(candidate upmplan.Plan) *Error {
	if (candidate.Action != upmplan.ActionVMStop && candidate.Action != upmplan.ActionVMRestart) || phase3aLifecycleExecutionCandidate(candidate) {
		return nil
	}
	return &Error{
		Code:    readiness.CodePlanOnlyCapability,
		Message: fmt.Sprintf("%s is planning-only for this target; human approval and Apply are unavailable", candidate.Action),
		Details: map[string]any{
			"planId": candidate.PlanID,
			"action": candidate.Action,
		},
		Remediation: "Phase 3a executes only ordinary R2 Workers k8s-3 through k8s-8; inspect the immutable Plan and do not run legacy mutation scripts as a fallback",
		ExitCode:    3,
	}
}

func readStoredPlan(workspace, planID string) (upmplan.Plan, *Error) {
	candidate, err := upmplan.NewStore(workspace).Read(planID)
	if err == nil {
		if contractErr := upmplan.ValidateActionContract(candidate); contractErr != nil {
			return upmplan.Plan{}, invalidPlanError(planID, contractErr)
		}
		return candidate, nil
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_NOT_FOUND", Message: fmt.Sprintf("Plan %q was not found", planID), Details: map[string]any{"planId": planID}, Remediation: "generate a new ACTION_REQUIRED Plan in this workspace", ExitCode: 3}
	case errors.Is(err, upmplan.ErrUnsafeStore):
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_STORE_UNSAFE", Message: err.Error(), Details: map[string]any{"planId": planID}, Remediation: "repair private .upmctl/plans ownership, permissions and path identity", ExitCode: 3}
	default:
		return upmplan.Plan{}, invalidPlanError(planID, err)
	}
}

func invalidPlanError(planID string, err error) *Error {
	return &Error{Code: "UPMCTL_PLAN_INVALID", Message: err.Error(), Details: map[string]any{"planId": planID}, Remediation: "discard the damaged Plan and generate a new one", ExitCode: 3}
}

func workspaceNotFound(deployment upmcontext.Deployment) *Error {
	return &Error{Code: "UPMCTL_WORKSPACE_NOT_FOUND", Message: "deployment workspace was not found", Details: map[string]any{"repositoryRoot": deployment.RepositoryRoot}, Remediation: "pass --workspace for the managed deployment", ExitCode: 3}
}

func localCurrentState(deployment upmcontext.Deployment) readiness.CurrentState {
	current := readiness.CurrentState{EnvironmentID: deployment.EnvironmentID, ConfigStatus: readiness.StateUnavailable, ManagedStateStatus: readiness.StateUnavailable, ObservedStateStatus: readiness.StateUnavailable}
	if deployment.ConfigFile != "" {
		validation := upmconfig.ParseFile(deployment.ConfigFile)
		if validation.Safe && validation.Valid && validation.Complete {
			current.ConfigDigest, current.ConfigStatus = validation.Digest, readiness.StateValid
		} else {
			current.ConfigStatus = readiness.StateInvalid
		}
	}
	if deployment.StateFile != "" {
		managedDigest, err := managedStateDigest(deployment.StateFile)
		if err == nil {
			current.ManagedStateDigest, current.ManagedStateStatus = managedDigest, readiness.StateValid
		} else if _, statErr := os.Lstat(deployment.StateFile); errors.Is(statErr, os.ErrNotExist) {
			current.ManagedStateStatus = readiness.StateUnavailable
		} else {
			current.ManagedStateStatus = readiness.StateInvalid
		}
	}
	return current
}

func observedStateSafe(observed vm.List) bool {
	if observed.Sources.Vagrant != "observed" || observed.Sources.Libvirt != "observed" || observed.Sources.Kubernetes != "observed" || observed.Sources.KubernetesAPI != "reachable" {
		return false
	}
	for _, finding := range observed.Findings {
		if strings.Contains(finding.Code, "UNEXPECTED") || strings.Contains(finding.Code, "DUPLICATE") || strings.Contains(finding.Code, "INVALID") || strings.Contains(finding.Code, "UNAVAILABLE") {
			return false
		}
	}
	for _, machine := range observed.Machines {
		switch machine.Health {
		case "ORPHANED", "INCONSISTENT", "MISSING", "UNKNOWN":
			return false
		}
	}
	return true
}

func (s *Service) PlanVMStart(ctx context.Context, cwd, workspace, node string, now time.Time) (upmplan.Plan, *Error) {
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid {
		return upmplan.Plan{}, &Error{
			Code: "UPMCTL_WORKSPACE_UNTRUSTED", Message: "Plan generation requires a digest-bound Managed Environment",
			Details:     map[string]any{"workspace": deployment.Workspace, "trust": deployment.Trust},
			Remediation: "migrate the workspace to a valid .upmctl/state.json before generating plans", ExitCode: 3,
		}
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return upmplan.Plan{}, &Error{
			Code: "UPMCTL_CONFIG_INVALID", Message: "config.rb is not safe and complete for Plan generation",
			Details:     map[string]any{"status": validation.Status, "findings": validation.Findings},
			Remediation: "fix config validation findings before generating a Plan", ExitCode: 3,
		}
	}
	observed, err := s.vm.List(ctx, deployment, validation.Config)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_INTERRUPTED", Message: err.Error(), Remediation: "rerun Plan generation with a longer --timeout", ExitCode: 6}
		}
		return upmplan.Plan{}, &Error{Code: "UPMCTL_VM_OBSERVE_FAILED", Message: err.Error(), Remediation: "restore read-only Vagrant, libvirt and Kubernetes observation before generating a Plan", ExitCode: 4}
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_MANAGED_STATE_INVALID", Message: err.Error(), Remediation: "rediscover and repair the Managed Environment identity", ExitCode: 3}
	}
	created, err := upmplan.NewVMStart(upmplan.VMStartInput{
		EnvironmentID: deployment.EnvironmentID, ConfigDigest: validation.Digest,
		ManagedStateDigest: managedDigest, ObservedStateDigest: observedDigest,
		Observed: observed, Node: node, Now: now, TTL: upmplan.DefaultTTL,
	})
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	if created.Disposition == upmplan.DispositionActionRequired {
		if _, err := upmplan.NewStore(deployment.Workspace).Save(created); err != nil {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_STORE_FAILED", Message: err.Error(), Remediation: "inspect the private .upmctl/plans control-state directory", ExitCode: 4}
		}
	}
	return created, nil
}

// PlanVMStop produces only an immutable M1 maintenance Plan. It performs
// fixed read-only inventory and Kubernetes disruption observations, but never
// cordons, drains, halts, provisions, or otherwise changes the environment.
func (s *Service) PlanVMStop(ctx context.Context, cwd, workspace, node string, now time.Time) (upmplan.Plan, *Error) {
	return s.planVMLifecycle(ctx, cwd, workspace, node, now, upmplan.ActionVMStop)
}

// PlanVMRestart produces only an immutable M1 maintenance Plan. Restart
// execution is intentionally unavailable until its separate executor and
// fresh-Apply safety gates are implemented.
func (s *Service) PlanVMRestart(ctx context.Context, cwd, workspace, node string, now time.Time) (upmplan.Plan, *Error) {
	return s.planVMLifecycle(ctx, cwd, workspace, node, now, upmplan.ActionVMRestart)
}

// PlanClusterLifecycle creates only an immutable R3 cluster lifecycle Plan.
// It observes the trusted workspace but never runs Vagrant or kubectl mutation.
func (s *Service) PlanClusterLifecycle(ctx context.Context, cwd, workspace, action string, now time.Time) (upmplan.Plan, *Error) {
	if action != upmplan.ActionClusterStart && action != upmplan.ActionClusterStop && action != upmplan.ActionClusterRestart {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: "unsupported cluster lifecycle Plan action", ExitCode: 70}
	}
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_WORKSPACE_UNTRUSTED", Message: "cluster lifecycle planning requires a digest-bound Managed Environment", Remediation: "adopt or repair the intended workspace before planning a cluster lifecycle", ExitCode: 3}
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_CONFIG_INVALID", Message: "config.rb is not safe and complete for cluster lifecycle planning", Remediation: "fix config validation findings before generating a cluster Plan", ExitCode: 3}
	}
	inventoryResult, err := upminventory.Load(deployment.Workspace, lifecycleExpectedNodeNames(validation.Config))
	if err != nil {
		return upmplan.Plan{}, lifecycleInventoryError(err)
	}
	binding, err := upmtopology.Bind(inventoryResult)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_CLUSTER_TOPOLOGY_UNSUPPORTED", Message: err.Error(), Remediation: "cluster lifecycle requires the fixed single control-plane and single etcd M1 topology", ExitCode: 3}
	}
	observed, err := s.vm.List(ctx, deployment, validation.Config)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_VM_OBSERVE_FAILED", Message: err.Error(), Remediation: "restore safe read-only VM observation before planning a cluster lifecycle", ExitCode: 4}
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_MANAGED_STATE_INVALID", Message: err.Error(), Remediation: "repair the bound Managed Environment identity", ExitCode: 3}
	}
	created, err := upmplan.NewClusterLifecycle(upmplan.ClusterLifecycleInput{EnvironmentID: deployment.EnvironmentID, ConfigDigest: validation.Digest, ManagedStateDigest: managedDigest, ObservedStateDigest: observedDigest, Topology: binding, Action: action, PowerState: clusterPowerState(observed, binding), Now: now})
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	if created.Disposition == upmplan.DispositionActionRequired {
		if _, err := upmplan.NewStore(deployment.Workspace).Save(created); err != nil {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_STORE_FAILED", Message: err.Error(), Remediation: "inspect the private .upmctl/plans control-state directory", ExitCode: 4}
		}
	}
	return created, nil
}

func clusterPowerState(observed vm.List, binding upmtopology.Binding) string {
	running, stopped := 0, 0
	for _, node := range binding.Nodes {
		machine, found := findMachine(observed, node.Name)
		if !found {
			return "MIXED"
		}
		switch machine.Health {
		case "RUNNING_HEALTHY":
			running++
		case "STOPPED":
			stopped++
		default:
			return "MIXED"
		}
	}
	if running == len(binding.Nodes) {
		return "RUNNING"
	}
	if stopped == len(binding.Nodes) {
		return "STOPPED"
	}
	return "MIXED"
}

func (s *Service) planVMLifecycle(ctx context.Context, cwd, workspace, node string, now time.Time, action string) (upmplan.Plan, *Error) {
	if action != upmplan.ActionVMStop && action != upmplan.ActionVMRestart {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: "unsupported M1 VM lifecycle Plan action", ExitCode: 70}
	}
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid {
		return upmplan.Plan{}, &Error{
			Code: "UPMCTL_WORKSPACE_UNTRUSTED", Message: "M1 lifecycle Plan generation requires a digest-bound Managed Environment",
			Details:     map[string]any{"workspace": deployment.Workspace, "trust": deployment.Trust},
			Remediation: "migrate the workspace to a valid .upmctl/state.json before generating lifecycle plans", ExitCode: 3,
		}
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return upmplan.Plan{}, &Error{
			Code: "UPMCTL_CONFIG_INVALID", Message: "config.rb is not safe and complete for M1 lifecycle Plan generation",
			Details:     map[string]any{"status": validation.Status, "findings": validation.Findings},
			Remediation: "fix config validation findings before generating a lifecycle Plan", ExitCode: 3,
		}
	}
	// Inventory is local, safety-critical input. Reject it before invoking any
	// Vagrant, libvirt, or Kubernetes observer so a missing or unsafe inventory
	// cannot cause even an otherwise read-only external command.
	expectedNodes := lifecycleExpectedNodeNames(validation.Config)
	inventoryResult, err := upminventory.Load(deployment.Workspace, expectedNodes)
	if err != nil {
		return upmplan.Plan{}, lifecycleInventoryError(err)
	}
	observed, err := s.vm.List(ctx, deployment, validation.Config)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_INTERRUPTED", Message: err.Error(), Remediation: "rerun lifecycle Plan generation with a longer --timeout", ExitCode: 6}
		}
		return upmplan.Plan{}, &Error{Code: "UPMCTL_VM_OBSERVE_FAILED", Message: err.Error(), Remediation: "restore read-only Vagrant, libvirt and Kubernetes observation before generating a lifecycle Plan", ExitCode: 4}
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_MANAGED_STATE_INVALID", Message: err.Error(), Remediation: "rediscover and repair the Managed Environment identity", ExitCode: 3}
	}

	input := upmplan.VMLifecycleInput{
		EnvironmentID: deployment.EnvironmentID, ConfigDigest: validation.Digest,
		ManagedStateDigest: managedDigest, ObservedStateDigest: observedDigest,
		Observed: observed, Inventory: inventoryResult, Node: node, Now: now, TTL: upmplan.DefaultTTL,
	}

	// Bind the fixed M1 inventory before reading Kubernetes disruption data. An
	// unsupported topology is a valid, non-persisted BLOCKED Plan and does not
	// justify any additional cluster probing.
	if _, topologyErr := upmtopology.Bind(inventoryResult); topologyErr != nil {
		return finalizeVMLifecyclePlan(deployment.Workspace, action, input)
	}
	if s.disruptionChecker == nil || s.kubectlExecutable == "" {
		return upmplan.Plan{}, &Error{
			Code: "UPMCTL_DISRUPTION_PREFLIGHT_UNAVAILABLE", Message: "M1 lifecycle Plan generation requires a canonical kubectl executable",
			Remediation: "install kubectl as a regular executable on PATH, then rerun the read-only lifecycle Plan", ExitCode: 4,
		}
	}
	// context.Discover deliberately preserves the spelling supplied by the
	// administrator. On systems where a safe workspace is reached through a
	// directory alias (for example /var -> /private/var on macOS), the closed
	// disruption checker still needs the canonical regular-file spelling. The
	// Managed Environment validation above has already bound this kubeconfig;
	// this conversion only removes an equivalent ancestor-path alias and never
	// follows a file symlink.
	kubeconfig, err := canonicalRegularFile(deployment.Kubeconfig)
	if err != nil {
		return upmplan.Plan{}, &Error{
			Code: "UPMCTL_KUBECONFIG_INVALID", Message: err.Error(),
			Remediation: "restore the digest-bound regular kubeconfig before generating a lifecycle Plan", ExitCode: 3,
		}
	}
	safety, err := s.disruptionChecker.Check(ctx, upmdisruption.Request{
		KubectlExecutable: s.kubectlExecutable, Kubeconfig: kubeconfig, Node: node, Timeout: 30 * time.Second,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_INTERRUPTED", Message: err.Error(), Remediation: "rerun lifecycle Plan generation with a longer --timeout", ExitCode: 6}
		}
		return upmplan.Plan{}, &Error{
			Code: "UPMCTL_DISRUPTION_PREFLIGHT_FAILED", Message: err.Error(),
			Remediation: "restore the bound kubeconfig and complete read-only Kubernetes safety observation before generating a lifecycle Plan", ExitCode: 4,
		}
	}
	input.Disruption = safety
	return finalizeVMLifecyclePlan(deployment.Workspace, action, input)
}

// canonicalRegularFile returns a canonical spelling for a real regular file
// while rejecting a final path symlink or a replacement race. It is used only
// after the owning Managed Environment has already proved the file is within
// its digest-bound workspace.
func canonicalRegularFile(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("bound kubeconfig is missing")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve bound kubeconfig: %w", err)
	}
	absolute = filepath.Clean(absolute)
	info, err := os.Lstat(absolute)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("bound kubeconfig is not a safe regular file")
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("canonicalize bound kubeconfig: %w", err)
	}
	canonical = filepath.Clean(canonical)
	canonicalInfo, err := os.Lstat(canonical)
	if err != nil || !canonicalInfo.Mode().IsRegular() || canonicalInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(info, canonicalInfo) {
		return "", fmt.Errorf("bound kubeconfig identity changed while canonicalizing")
	}
	return canonical, nil
}

func lifecycleExpectedNodeNames(config upmconfig.Config) []string {
	expected := config.ExpectedNodes()
	names := make([]string, 0, len(expected))
	for _, machine := range expected {
		names = append(names, machine.Name)
	}
	return names
}

func lifecycleInventoryError(err error) *Error {
	code, remediation, exitCode := "UPMCTL_INVENTORY_EVIDENCE_FAILED", "restore a safe generated Kubespray inventory before generating a lifecycle Plan", 4
	switch {
	case errors.Is(err, upminventory.ErrNotFound):
		code, remediation, exitCode = "UPMCTL_INVENTORY_NOT_FOUND", "generate the Vagrant Ansible inventory, then rerun lifecycle planning", 3
	case errors.Is(err, upminventory.ErrUnsafe):
		code, remediation, exitCode = "UPMCTL_INVENTORY_UNSAFE", "remove unsafe inventory paths or symlinks and regenerate inventory from the managed workspace", 3
	case errors.Is(err, upminventory.ErrInvalid):
		code, remediation, exitCode = "UPMCTL_INVENTORY_INVALID", "repair the generated inventory role membership and rerun lifecycle planning", 3
	}
	return &Error{Code: code, Message: err.Error(), Remediation: remediation, ExitCode: exitCode}
}

func finalizeVMLifecyclePlan(workspace, action string, input upmplan.VMLifecycleInput) (upmplan.Plan, *Error) {
	var (
		created upmplan.Plan
		err     error
	)
	switch action {
	case upmplan.ActionVMStop:
		created, err = upmplan.NewVMStop(input)
	case upmplan.ActionVMRestart:
		created, err = upmplan.NewVMRestart(input)
	default:
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: "unsupported M1 VM lifecycle Plan action", ExitCode: 70}
	}
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	if created.Disposition == upmplan.DispositionActionRequired {
		if _, err := upmplan.NewStore(workspace).Save(created); err != nil {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_STORE_FAILED", Message: err.Error(), Remediation: "inspect the private .upmctl/plans control-state directory", ExitCode: 4}
		}
	}
	return created, nil
}

func managedStateDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 1<<20 {
		return "", fmt.Errorf("managed state is not a safe regular file")
	}
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("open managed state: %w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return "", fmt.Errorf("managed state identity changed while reading")
	}
	contents, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil {
		return "", fmt.Errorf("read managed state: %w", err)
	}
	if len(contents) > 1<<20 {
		return "", fmt.Errorf("managed state exceeds maximum size")
	}
	var document json.RawMessage = contents
	value, err := upmdigest.Sum(document)
	if err != nil {
		return "", fmt.Errorf("digest managed state: %w", err)
	}
	return value, nil
}

func (s *Service) DiscoverContext(cwd, workspace string) (upmcontext.Deployment, *Error) {
	deployment, err := upmcontext.Discover(cwd, workspace)
	if err != nil {
		return upmcontext.Deployment{}, &Error{
			Code:        "UPMCTL_CONTEXT_NOT_FOUND",
			Message:     err.Error(),
			Remediation: "pass --workspace or run from the kubespray-upm repository",
			ExitCode:    3,
		}
	}
	return deployment, nil
}

func (s *Service) ValidateConfig(cwd, workspace string) (ConfigValidation, *Error) {
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return ConfigValidation{}, appErr
	}
	if deployment.Workspace == "" || deployment.ConfigFile == "" {
		return ConfigValidation{}, &Error{
			Code:        "UPMCTL_WORKSPACE_NOT_FOUND",
			Message:     "deployment workspace and config.rb were not found",
			Details:     map[string]any{"repositoryRoot": deployment.RepositoryRoot},
			Remediation: "create the deployment workspace or pass --workspace",
			ExitCode:    3,
		}
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	return ConfigValidation{
		Context:    deployment,
		Validation: validation,
		Executable: deployment.Managed && deployment.Trust == upmcontext.TrustManagedValid && validation.Safe && validation.Valid && validation.Complete,
	}, nil
}

func (s *Service) Status(ctx context.Context, cwd, workspace string) (upmstatus.Environment, *Error) {
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return upmstatus.Environment{}, appErr
	}
	validation := upmconfig.Result{Status: "NOT_FOUND", Findings: []upmconfig.Finding{}}
	if deployment.ConfigFile != "" {
		validation = upmconfig.ParseFile(deployment.ConfigFile)
	}
	if !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid || !validation.Safe || !validation.Valid || !validation.Complete {
		return upmstatus.Build(deployment, validation, nil), nil
	}
	observed, err := s.vm.List(ctx, deployment, validation.Config)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return upmstatus.Environment{}, &Error{
				Code:        "UPMCTL_INTERRUPTED",
				Message:     err.Error(),
				Remediation: "rerun status with a positive longer --timeout",
				ExitCode:    6,
			}
		}
		return upmstatus.Environment{}, &Error{
			Code:        "UPMCTL_STATUS_FAILED",
			Message:     err.Error(),
			Remediation: "inspect the managed workspace and external read-only dependencies",
			ExitCode:    4,
		}
	}
	status := upmstatus.Build(deployment, validation, &observed)
	return status, nil
}

func (s *Service) ListVMs(ctx context.Context, cwd, workspace string) (vm.List, *Error) {
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return vm.List{}, appErr
	}
	if deployment.Workspace == "" {
		return vm.List{}, &Error{
			Code:        "UPMCTL_WORKSPACE_NOT_FOUND",
			Message:     "deployment workspace was not found",
			Details:     map[string]any{"repositoryRoot": deployment.RepositoryRoot},
			Remediation: "create the deployment workspace or pass --workspace",
			ExitCode:    3,
		}
	}
	if !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid {
		return vm.List{}, &Error{
			Code:    "UPMCTL_WORKSPACE_UNTRUSTED",
			Message: "VM observation cannot execute Vagrant or kubeconfig from an untrusted workspace",
			Details: map[string]any{
				"workspace": deployment.Workspace,
				"trust":     deployment.Trust,
			},
			Remediation: "migrate the workspace to a digest-bound Managed Environment before executing VM observation",
			ExitCode:    3,
		}
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return vm.List{}, &Error{
			Code:    "UPMCTL_CONFIG_INVALID",
			Message: "config.rb is not safe and complete for Vagrant observation",
			Details: map[string]any{
				"status":   validation.Status,
				"findings": validation.Findings,
			},
			Remediation: "fix config validation findings before running VM observation",
			ExitCode:    3,
		}
	}
	list, err := s.vm.List(ctx, deployment, validation.Config)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return vm.List{}, &Error{
				Code:        "UPMCTL_INTERRUPTED",
				Message:     err.Error(),
				Remediation: "rerun observation with a positive longer --timeout",
				ExitCode:    6,
			}
		}
		return vm.List{}, &Error{
			Code:        "UPMCTL_VM_OBSERVE_FAILED",
			Message:     err.Error(),
			Remediation: "verify Vagrant is installed and the deployment workspace is valid",
			ExitCode:    4,
		}
	}
	return list, nil
}

func (s *Service) GetVM(ctx context.Context, cwd, workspace, name string) (vm.Machine, *Error) {
	list, appErr := s.ListVMs(ctx, cwd, workspace)
	if appErr != nil {
		return vm.Machine{}, appErr
	}
	for _, machine := range list.Machines {
		if machine.Name == name {
			return machine, nil
		}
	}
	return vm.Machine{}, &Error{
		Code:        "UPMCTL_VM_NOT_FOUND",
		Message:     fmt.Sprintf("VM %q was not found in the deployment workspace", name),
		Details:     map[string]any{"workspace": list.Workspace, "name": name},
		Remediation: "run upmctl vm list and use an exact managed VM name",
		ExitCode:    3,
	}
}

func CurrentDirectory() string {
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return cwd
}
