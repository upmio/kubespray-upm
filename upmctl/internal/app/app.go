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
	"github.com/upmio/kubespray-upm/upmctl/internal/clusterhealth"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
	upmdisruption "github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/clustervagrant"
	getenvironment "github.com/upmio/kubespray-upm/upmctl/internal/executor/environment"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/kubectlmaintenance"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstop"
	upminventory "github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/managedenv"
	"github.com/upmio/kubespray-upm/upmctl/internal/nodehealth"
	"github.com/upmio/kubespray-upm/upmctl/internal/noderecovery"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/readiness"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	upmstatus "github.com/upmio/kubespray-upm/upmctl/internal/status"
	"github.com/upmio/kubespray-upm/upmctl/internal/terminal"
	upmtopology "github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vagrantlock"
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
	vm                             *vm.Service
	commandRunner                  runner.Runner
	vmStart                        *vmstart.Executor
	vmStop                         *vmstop.Executor
	clusterVagrant                 *clustervagrant.Executor
	environmentExecutor            *getenvironment.Executor
	environmentGuestBaseline       func(context.Context, string, string, string, getenvironment.GuestBaselineExpectation, getenvironment.Environment) (getenvironment.GuestBaselineState, error)
	environmentStoragePrecondition func(context.Context, string, string, string, getenvironment.GuestBaselineExpectation, getenvironment.Environment) (getenvironment.StoragePreconditionState, error)
	kubectlMaintenance             *kubectlmaintenance.Executor
	vagrantExecutable              string
	kubectlExecutable              string
	ansibleExecutable              string
	disruptionChecker              *upmdisruption.Checker
	observe                        func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error)
	postcondition                  func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence
	postconditionNow               func() time.Time
	postconditionWait              func(context.Context, time.Duration) error
	postconditionTimeout           time.Duration
	postconditionInterval          time.Duration
	mutationEnv                    func() (vmstart.Environment, error)
	clusterNodeHealth              func(context.Context, upmcontext.Deployment, upmconfig.Config, string) postconditionEvidence
	clusterVerify                  func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence
	// environmentVerify is the final read-only health boundary for the
	// environment workflows.  VM/Node identity is observed by the normal
	// environment runtime; this callback adds the cluster-wide CNI and
	// critical-DaemonSet proof required before a deploy/add/remove Operation
	// can be marked successful.
	environmentVerify func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.List) postconditionEvidence
	interactiveSSH    func(context.Context, string, string, string, []string) error
}

type ConfigValidation struct {
	Context    upmcontext.Deployment `json:"context"`
	Validation upmconfig.Result      `json:"validation"`
	Executable bool                  `json:"executable"`
}

func New(commandRunner runner.Runner) *Service {
	return newService(commandRunner, false)
}

// NewProduction is the CLI constructor.  In addition to the mutation
// executors' absolute paths, it binds the read-only VM observer to canonical
// Vagrant, virsh, and kubectl paths so a service launched by ssh/systemd/CI
// cannot silently observe a different PATH (or fail only during preflight).
func NewProduction(commandRunner runner.Runner) *Service {
	return newService(commandRunner, true)
}

func newService(commandRunner runner.Runner, production bool) *Service {
	vagrantExecutable, _ := resolveExecutable("vagrant")
	kubectlExecutable, _ := resolveExecutable("kubectl")
	ansibleExecutable, _ := resolveExecutable("ansible-playbook")
	virshExecutable, _ := resolveExecutable("virsh")
	// Vagrant/libvirt does not reliably support concurrent entry into one
	// workspace. The same wrapper is used by every mutation executor; VM
	// observation holds a larger coherent window through the same context.
	vagrantRunner := vagrantlock.NewSerializingRunner(commandRunner)
	var vmService *vm.Service
	if production {
		vmService = vm.NewServiceWithExecutables(vagrantRunner, vagrantExecutable, virshExecutable, kubectlExecutable)
	} else {
		vmService = vm.NewService(vagrantRunner)
	}
	executor, _ := vmstart.New(vagrantRunner)
	stopExecutor, _ := vmstop.New(vagrantRunner)
	clusterExecutor, _ := clustervagrant.New(vagrantRunner)
	environmentExecutor, _ := getenvironment.New(vagrantRunner)
	maintenanceExecutor, _ := kubectlmaintenance.New(commandRunner)
	disruptionChecker, _ := upmdisruption.New(commandRunner)
	interactiveVagrantSSH := func(ctx context.Context, executable, workspace, node string, environment []string) error {
		return vagrantlock.WithWorkspace(ctx, workspace, func(lockedContext context.Context) error {
			return terminal.RunVagrantSSH(lockedContext, executable, workspace, node, environment)
		})
	}
	mutationEnvironment := func() (vmstart.Environment, error) {
		return nil, errors.New("mutation environment is unavailable outside production composition")
	}
	if production {
		mutationEnvironment = hostMutationEnvironment
	}
	service := &Service{
		vm: vmService, commandRunner: commandRunner, vmStart: executor, vmStop: stopExecutor, clusterVagrant: clusterExecutor, environmentExecutor: environmentExecutor, kubectlMaintenance: maintenanceExecutor,
		vagrantExecutable: vagrantExecutable, kubectlExecutable: kubectlExecutable, ansibleExecutable: ansibleExecutable, disruptionChecker: disruptionChecker,
		mutationEnv: mutationEnvironment, interactiveSSH: interactiveVagrantSSH,
		postconditionNow: time.Now, postconditionWait: waitContext,
		postconditionTimeout: defaultVerifyTimeout, postconditionInterval: 5 * time.Second,
	}
	service.observe = vmService.List
	service.environmentGuestBaseline = environmentExecutor.InspectGuestBaseline
	service.environmentStoragePrecondition = environmentExecutor.InspectStoragePrecondition
	service.postcondition = unavailablePostconditionEvidence
	if checker, err := clusterhealth.New(commandRunner); err == nil && kubectlExecutable != "" {
		service.clusterNodeHealth = func(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config, node string) postconditionEvidence {
			result, checkErr := checker.CheckNode(ctx, clusterhealth.NodeRequest{KubectlExecutable: kubectlExecutable, Kubeconfig: deployment.Kubeconfig, Node: node, CriticalDaemonSets: requiredCriticalDaemonSets(config), RequiredStaticPods: clusterhealth.RequiredM1StaticPodsForNode(node), RequireEtcdReadyz: node == "k8s-1", Timeout: 30 * time.Second})
			codes := make([]string, 0, len(result.Findings)+1)
			for _, finding := range result.Findings {
				codes = append(codes, finding.Code)
			}
			if checkErr != nil && len(codes) == 0 {
				codes = append(codes, "UPMCTL_CLUSTER_NODE_HEALTH_OBSERVATION_FAILED")
			}
			cni, daemons := result.CNIHealthy, result.CriticalDaemonSetsHealthy
			return postconditionEvidence{CNIHealthy: &cni, CriticalDaemonSetsHealthy: &daemons, Complete: checkErr == nil && result.Complete, Codes: codes}
		}
		service.clusterVerify = func(ctx context.Context, runtime clusterRuntime, intent operation.Operation) clusterVerifyEvidence {
			result, checkErr := checker.CheckCluster(ctx, clusterhealth.ClusterRequest{KubectlExecutable: kubectlExecutable, Kubeconfig: runtime.Deployment.Kubeconfig, Nodes: managedClusterNodes(runtime.Observed), CriticalDaemonSets: requiredCriticalDaemonSets(runtime.Config), Timeout: 2 * time.Minute})
			return clusterVerifyEvidence{Complete: checkErr == nil && result.Complete, Codes: clusterHealthFindingCodes(result.Findings)}
		}
		service.environmentVerify = func(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config, observed vm.List) postconditionEvidence {
			// The environment workflow can reach its final verify step before
			// Managed State is rebound (cluster.deploy).  Use the immutable
			// configured topology rather than the transient managed flag so the
			// health query still covers every expected Node.
			nodes := make([]string, 0, len(config.ExpectedNodes()))
			for _, node := range config.ExpectedNodes() {
				nodes = append(nodes, node.Name)
			}
			result, checkErr := checker.CheckCluster(ctx, clusterhealth.ClusterRequest{KubectlExecutable: kubectlExecutable, Kubeconfig: deployment.Kubeconfig, Nodes: nodes, CriticalDaemonSets: requiredCriticalDaemonSets(config), Timeout: 2 * time.Minute})
			codes := clusterHealthFindingCodes(result.Findings)
			if checkErr != nil && len(codes) == 0 {
				codes = append(codes, "UPMCTL_ENVIRONMENT_HEALTH_OBSERVATION_FAILED")
			}
			cni, daemons := result.CNIHealthy, result.CriticalDaemonSetsHealthy
			return postconditionEvidence{CNIHealthy: &cni, CriticalDaemonSetsHealthy: &daemons, Complete: checkErr == nil && result.Complete, Codes: codes}
		}
	}
	if service.clusterNodeHealth == nil {
		service.clusterNodeHealth = func(context.Context, upmcontext.Deployment, upmconfig.Config, string) postconditionEvidence {
			return postconditionEvidence{Complete: false, Codes: []string{"UPMCTL_CLUSTER_NODE_HEALTH_UNAVAILABLE"}}
		}
	}
	if service.clusterVerify == nil {
		service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
			return clusterVerifyEvidence{Complete: false, Codes: []string{"UPMCTL_CLUSTER_FULL_VERIFY_UNAVAILABLE"}}
		}
	}
	if service.environmentVerify == nil {
		service.environmentVerify = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.List) postconditionEvidence {
			return postconditionEvidence{Complete: false, Codes: []string{"UPMCTL_ENVIRONMENT_HEALTH_OBSERVATION_UNAVAILABLE"}}
		}
	}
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
		Phase: "phase-m1-environment-lifecycle",
		Capabilities: []Capability{
			{Name: "environment.adopt", Available: true, Description: "safely adopt an existing legacy libvirt Vagrant workspace without executing it"},
			{Name: "context.discover", Available: true, Description: "discover repository and deployment workspace"},
			{Name: "config.init", Available: true, Description: "interactively create a validated digest-bound environment configuration"},
			{Name: "config.validate", Available: true, Description: "parse and validate the supported config.rb subset without executing Ruby"},
			{Name: "status", Available: true, Description: "aggregate context, config and managed VM observed state"},
			{Name: "vm.observe.basic", Available: true, Description: "list and query VM state for digest-bound managed workspaces"},
			{Name: "vm.observe.full", Available: true, Description: "correlate topology, identity, IP, resources, disks and SSH endpoint metadata"},
			{Name: "vm.inspect", Available: true, Description: "return the complete Phase 1b read-only VM inspection"},
			{Name: "vm.ssh", Available: true, Description: "open a human-only interactive SSH session to an observed managed running VM"},
			{Name: "node.observe", Available: true, Description: "list and inspect Kubernetes node projections correlated with VM observations"},
			{Name: "plan.vm.start", Available: true, Description: "create an immutable VM start plan for later admission"},
			{Name: "plan.vm.stop", Available: true, Description: "create an immutable Phase 3a ordinary-Worker VM stop Plan with inventory and disruption evidence"},
			{Name: "plan.vm.restart", Available: true, Description: "create an immutable Phase 3a ordinary-Worker VM restart Plan with inventory, disruption and boot-ID evidence"},
			{Name: "plan.cluster.lifecycle", Available: true, Description: "create immutable fixed-topology R3 cluster start, stop, or restart Plans"},
			{Name: "plan.cluster.deploy-destroy", Available: true, Description: "create immutable R3 cluster deploy or destroy Plans"},
			{Name: "plan.node.add-remove", Available: true, Description: "create immutable R3 tail-worker add or R2 remove Plans, one node per Plan"},
			{Name: "plan.node.recover-add", Available: true, Description: "create a new audited cleanup Plan for a terminal partial/interrupted node.add Operation"},
			{Name: "plan.node.recover-remove", Available: true, Description: "create an audited topology repair Plan for a terminal partial/interrupted node.remove Operation"},
			{Name: "plan.get", Available: true, Description: "read and inspect an immutable persisted Plan"},
			{Name: "plan.validate", Available: true, Description: "validate Plan integrity, expiry and local workspace bindings"},
			{Name: "preflight.plan", Available: true, Description: "re-observe read-only state and report current Apply readiness"},
			{Name: "plan.apply", Available: true, Description: "apply an approved Plan through fixed Vagrant/Kubespray/Kubernetes executors"},
			{Name: "approval.manage", Available: true, Description: "prepare, grant, inspect, list and revoke immutable approval evidence; normal grant is human-TTY and tagged test candidates may use the explicit audited test-auto path"},
			{Name: "approval.test-auto", Available: upmapproval.TestAutoApprovalBuildEnabled, Description: "test-only non-interactive Approval path; requires the upmctl_test build tag, exact environment authorization, and a private runtime log"},
			{Name: "operation.get", Available: true, Description: "strictly rebuild and inspect an immutable Operation journal"},
			{Name: "operation.manage", Available: true, Description: "cancel before step start; observation-resume covers vm.start and fixed cluster start/stop/restart receipt boundaries; worker lifecycle and other workflows never replay"},
			{Name: "executor.vm.start", Available: true, Description: "start an existing stopped ordinary Worker without provisioning"},
			{Name: "vm.mutate", Available: true, Description: "limited to approved ordinary-Worker vm.start and Phase 3a vm.stop/vm.restart workflows"},
			{Name: "cluster.deploy", Available: true, Description: "provision or destroy the fixed libvirt cluster through Vagrant and postcondition verification"},
			{Name: "node.scale", Available: true, Description: "add the next or remove the highest ordinary Worker through Vagrant and Kubespray"},
			{Name: "verify", Available: true, Description: "run bounded read-only VM and Kubernetes cluster health verification"},
			{Name: "report.generate", Available: true, Description: "generate a current-state operational report from verification evidence"},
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
	// node.remove.recover is the one deliberately narrow exception to the
	// normal Managed Environment discovery gate.  Its admitted boundary is
	// precisely a terminal node.remove VM destroy where the source config has
	// moved to the lower topology while Managed State still contains the old
	// tail identity.  context.Discover therefore (correctly) reports
	// INVALID_MANAGED until the recovery Plan publishes the allowlisted
	// inventory/config/state repair.  Read only preflight may still use the
	// structurally valid state snapshot and the Plan environment ID; no other
	// action is allowed to enter this path.
	recoveryRuntime, recoveryPreflightErr := environmentRuntime{}, (*Error)(nil)
	isNodeRemoveRecovery := candidate.Action == upmplan.ActionNodeRemoveRecovery
	if isNodeRemoveRecovery {
		recoveryRuntime, recoveryPreflightErr = s.nodeRemoveRecoveryRuntimeObservation(ctx, deployment, candidate, false)
		if recoveryPreflightErr != nil {
			return readiness.PreflightResult{}, recoveryPreflightErr
		}
		current = nodeRemoveRecoveryCurrentState(recoveryRuntime)
		current.ObservedStateDigest = recoveryRuntime.Digest
		current.ObservedStateStatus = readiness.StateValid
		current.ObservedStateSafe = nodeRemoveRecoveryObservationSafe(recoveryRuntime, candidate)
		if proofErr := verifyNodeRemoveRecoveryDestroyProof(recoveryRuntime.Deployment.Workspace, candidate.EnvironmentID, candidate.Target.Name, candidate.RecoveryOfOperationID, recoveryRuntime.Observed, recoveryRuntime.Digest, clock().UTC()); proofErr != nil {
			return readiness.PreflightResult{}, proofErr
		}
		clusterState = clusterPreflightState(recoveryRuntime.Deployment.Workspace, recoveryRuntime.Config, candidate, recoveryRuntime.Observed)
	} else if deployment.Managed && deployment.Trust == upmcontext.TrustManagedValid && validation.Safe && validation.Valid && validation.Complete {
		// Use the Application Service observation seam. Production initializes it
		// to vm.Service.List, while tests can supply a deterministic read-only
		// observation without changing the preflight contract.
		observed, err := s.observe(ctx, deployment, validation.Config)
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
		if candidate.Action == upmplan.ActionNodeAddRecovery && nodeAddRecoveryPlanNeedsKubespray(candidate) {
			if recoveryErr := s.verifyNodeAddRecoveryDisruptionDigest(ctx, environmentRuntime{Deployment: deployment, Config: validation.Config, Observed: observed, Digest: observedDigest}, candidate.Target.Name, candidate.Basis.DisruptionDigest); recoveryErr != nil {
				return readiness.PreflightResult{}, recoveryErr
			}
		}
		if candidate.Action == upmplan.ActionClusterDestroy && failedDeployResidualDestroySafe(environmentRuntime{Deployment: deployment, Config: validation.Config, Observed: observed}) {
			// See failedDeployResidualDestroySafe: a complete live
			// Vagrant/libvirt identity proof is sufficient for the one fixed
			// cleanup workflow when Kubernetes never became available during a
			// failed deploy. Approval must see the same narrow exception as Apply;
			// otherwise an administrator cannot enter the audited recovery path.
			current.ObservedStateSafe = true
		}
		// A fully stopped cluster is the intentional boundary for
		// cluster.start.  Its Kubernetes API and per-node Kubernetes
		// observations are necessarily unavailable, so the generic running
		// cluster safety predicate would reject the very baseline that the
		// start Plan is meant to restore.  Keep the exception narrow: the
		// aggregate cluster preflight must first prove a uniform STOPPED state
		// and the dedicated cluster predicate must accept the Vagrant/libvirt
		// identities and negative probes.  All other actions remain fail-closed
		// on the generic observed-state predicate above.
		if candidate.Action == upmplan.ActionClusterStart {
			clusterState = clusterPreflightState(deployment.Workspace, validation.Config, candidate, observed)
			if clusterState.PowerState == "STOPPED" && clusterState.PowerStateSafe && clusterObservationSafe(candidate.Action, observed, clusterState.PowerState) {
				current.ObservedStateSafe = true
			}
		}
		if candidate.Action == upmplan.ActionClusterDeploy && emptyDeployBaselineSafe(observed) {
			// A destroyed workspace is represented by config-declared
			// not_created placeholders, missing Vagrant identities and an
			// unavailable Kubernetes API.  That is a safe deploy baseline even
			// though it is not a healthy running-cluster observation.
			current.ObservedStateSafe = true
		}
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
		if environmentApprovalCandidate(candidate) {
			if clusterState == nil {
				clusterState = clusterPreflightState(deployment.Workspace, validation.Config, candidate, observed)
			}
		}
	}

	// Re-read all local bindings and the immutable Plan after observation so a
	// concurrent local edit cannot pass on values captured before the check.
	finalDeployment, finalErr := s.DiscoverContext(cwd, workspace)
	if finalErr != nil {
		return readiness.PreflightResult{}, finalErr
	}
	if isNodeRemoveRecovery {
		// Re-read the source bindings through the same narrow recovery reader at
		// the end of preflight.  This preserves fail-closed digest comparison if
		// config/state changes while the read-only observation is in flight,
		// without requiring the ordinary discovery trust bit to be valid.
		finalRecovery, recoveryErr := nodeRemoveRecoveryLocalCurrentState(finalDeployment)
		if recoveryErr != nil {
			return readiness.PreflightResult{}, recoveryErr
		}
		current.EnvironmentID = finalRecovery.EnvironmentID
		current.ConfigDigest, current.ConfigStatus = finalRecovery.ConfigDigest, finalRecovery.ConfigStatus
		current.ManagedStateDigest, current.ManagedStateStatus = finalRecovery.ManagedStateDigest, finalRecovery.ManagedStateStatus
	} else {
		finalLocal := localCurrentState(finalDeployment)
		current.EnvironmentID = finalLocal.EnvironmentID
		current.ConfigDigest, current.ConfigStatus = finalLocal.ConfigDigest, finalLocal.ConfigStatus
		current.ManagedStateDigest, current.ManagedStateStatus = finalLocal.ManagedStateDigest, finalLocal.ManagedStateStatus
	}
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
		ExecutorAvailable: phase2b2b1WorkerStart(candidate) || phase3aLifecycleExecutionCandidate(candidate) || clusterApprovalCandidate(candidate) || environmentExecutionCandidate(candidate), ConcurrencyAvailable: true,
		AdmissionStatus: admissionStatus, OperationStatus: operationStatus, Maintenance: lifecycleState, Cluster: clusterState,
	}), nil
}

// clusterPreflightState re-binds only the fixed M1 inventory and aggregate
// power state. It performs no Kubernetes mutation and does not create any
// control-plane artifact. The generic observed-state digest check binds the
// complete VM identity set independently.
func clusterPreflightState(workspace string, config upmconfig.Config, candidate upmplan.Plan, observed vm.List) *readiness.ClusterCurrentState {
	result := &readiness.ClusterCurrentState{InventoryStatus: readiness.StateUnavailable}
	var inventoryResult upminventory.Result
	var err error
	if candidate.Action == upmplan.ActionNodeAddRecovery {
		inventoryResult, err = loadNodeAddRecoveryInventory(workspace, lifecycleExpectedNodeNames(config), candidate.Target.Name)
	} else if candidate.Action == upmplan.ActionNodeRemoveRecovery {
		inventoryResult, err = loadNodeRemoveRecoveryInventory(workspace, lifecycleExpectedNodeNames(config), candidate.Target.Name)
	} else {
		inventoryResult, err = upminventory.Load(workspace, lifecycleExpectedNodeNames(config))
	}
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
	if candidate.Action == upmplan.ActionClusterDeploy && emptyDeployBaselineSafe(observed) {
		result.PowerState = "EMPTY"
		result.PowerStateSafe = true
		return result
	}
	if candidate.Action == upmplan.ActionClusterDestroy || candidate.Action == upmplan.ActionNodeAddRecovery {
		// Destroy is the explicit cleanup boundary for a degraded or partial
		// environment Operation. It must still prove every bound identity and
		// a valid Vagrant/libvirt power state for every machine, but a mixed
		// running/stopped topology is an expected recovery state and must not
		// make cleanup impossible. node.add recovery shares this cleanup-only
		// power predicate because a partial Worker may be RUNNING_DEGRADED.
		result.PowerState = environmentPowerState(observed, binding)
		result.PowerStateSafe = environmentPowerStateSafeForDestroy(observed, binding)
	} else if candidate.Action == upmplan.ActionNodeRemoveRecovery {
		// The recovery inventory intentionally still contains the removed tail
		// until the admitted reconcile step publishes the reduced topology.  Its
		// absence is therefore safe and must not be evaluated as a live bound VM.
		result.PowerState = "RECOVERY"
		result.PowerStateSafe = nodeRemoveRecoveryPowerStateSafe(observed, binding, candidate.Target.Name)
	} else {
		result.PowerState = clusterPowerState(observed, binding)
		result.PowerStateSafe = result.PowerState == "RUNNING" || result.PowerState == "STOPPED"
	}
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

// nodeRemoveRecoveryLocalCurrentState reads only the structurally valid
// Managed Environment snapshot and the current config file.  It intentionally
// does not require context.Discover's source-file digest trust bit: that bit
// is the stale witness repaired by the recovery workflow itself.  The helper
// is private to node.remove.recover preflight/approval and must not be reused
// by ordinary plans.
func nodeRemoveRecoveryLocalCurrentState(deployment upmcontext.Deployment) (readiness.CurrentState, *Error) {
	result := readiness.CurrentState{ConfigStatus: readiness.StateUnavailable, ManagedStateStatus: readiness.StateUnavailable, ObservedStateStatus: readiness.StateUnavailable}
	if deployment.Workspace == "" || deployment.ConfigFile == "" || deployment.StateFile == "" {
		return result, applyError("UPMCTL_WORKSPACE_NOT_FOUND", "node.remove recovery requires an explicit deployment workspace", "pass the exact recovery workspace", 3)
	}
	state, err := managedenv.NewStore(deployment.Workspace).Read()
	if err != nil {
		return result, applyError("UPMCTL_MANAGED_STATE_INVALID", err.Error(), "restore a structurally valid Managed State snapshot before recovery", 3)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return result, applyError("UPMCTL_CONFIG_INVALID", "config.rb is not safe and complete during node.remove recovery preflight", "repair config.rb before continuing", 3)
	}
	digest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		return result, applyError("UPMCTL_MANAGED_STATE_INVALID", err.Error(), "restore the bound Managed State file before recovery", 3)
	}
	result.EnvironmentID = state.EnvironmentID
	result.ConfigDigest, result.ConfigStatus = validation.Digest, readiness.StateValid
	result.ManagedStateDigest, result.ManagedStateStatus = digest, readiness.StateValid
	return result, nil
}

func nodeRemoveRecoveryCurrentState(runtime environmentRuntime) readiness.CurrentState {
	result, _ := nodeRemoveRecoveryLocalCurrentState(runtime.Deployment)
	return result
}

// nodeRemoveRecoveryObservationSafe proves the exact read-only boundary that
// a topology repair may consume: the current topology remains fully bound and
// healthy, the removed tail is absent (or an explicit not-created placeholder),
// and no unexpected/duplicate/invalid source finding exists.  A missing target
// is expected here; treating it as the generic MISSING health would make the
// only supported repair path impossible.
func nodeRemoveRecoveryObservationSafe(runtime environmentRuntime, candidate upmplan.Plan) bool {
	observed := runtime.Observed
	if observed.Sources.Vagrant != "observed" || observed.Sources.Libvirt != "observed" || observed.Sources.KubernetesAPI != "reachable" {
		return false
	}
	for _, finding := range observed.Findings {
		if strings.Contains(finding.Code, "UNEXPECTED") || strings.Contains(finding.Code, "DUPLICATE") || strings.Contains(finding.Code, "INVALID") || strings.Contains(finding.Code, "UNAVAILABLE") {
			return false
		}
	}
	targetFound := false
	for _, machine := range observed.Machines {
		if machine.Name == candidate.Target.Name {
			targetFound = true
			// The stale Managed State UUID may still be projected for the
			// removed tail.  It is not a live identity unless the current
			// libvirt/Vagrant/domain/SSH observations prove that a guest exists.
			if machine.Sources["libvirt"] == "observed" || machine.Identity.DomainName != "" || machine.Network.SSHState == "reachable" || machine.VagrantState == "running" || machine.LibvirtState == "running" || machine.Kubernetes.Present || machine.Kubernetes.UID != "" {
				return false
			}
			continue
		}
		if !machine.Expected || !machine.Managed || machine.Identity.LibvirtUUID == "" || machine.Health != "RUNNING_HEALTHY" || machine.VagrantState != "running" || machine.LibvirtState != "running" || !machine.Kubernetes.Present || !machine.Kubernetes.Ready {
			return false
		}
	}
	// The observer may omit an absent target entirely; that is equivalent to
	// the explicit not-created placeholder and remains safe.
	_ = targetFound
	return true
}

func nodeRemoveRecoveryPowerStateSafe(observed vm.List, binding upmtopology.Binding, target string) bool {
	if len(binding.Nodes) == 0 {
		return false
	}
	for _, node := range binding.Nodes {
		machine, found := findMachine(observed, node.Name)
		if node.Name == target {
			if !found {
				continue
			}
			if machine.Sources["libvirt"] == "observed" || machine.Identity.DomainName != "" || machine.Network.SSHState == "reachable" || machine.VagrantState == "running" || machine.LibvirtState == "running" || machine.Kubernetes.Present || machine.Kubernetes.UID != "" {
				return false
			}
			continue
		}
		if !found || !machine.Expected || !machine.Managed || machine.Identity.VagrantMachine != node.Name || machine.Identity.LibvirtUUID == "" || machine.VagrantState != "running" || machine.LibvirtState != "running" || machine.Health != "RUNNING_HEALTHY" || !machine.Kubernetes.Present || !machine.Kubernetes.Ready {
			return false
		}
	}
	return true
}

// emptyDeployBaselineSafe recognizes the one intentionally non-healthy
// observation that may enter cluster.deploy approval: every declared machine
// is explicitly absent, no managed identity/domain/Node is present, and the
// read-only Vagrant/libvirt sources are available.  It is kept separate from
// observedStateSafe so lifecycle, verify and running-cluster Plans remain
// fail-closed on UNKNOWN or missing identity findings.
func emptyDeployBaselineSafe(observed vm.List) bool {
	if observed.Sources.Vagrant != "observed" || observed.Sources.Libvirt != "observed" || observed.Sources.KubernetesAPI == "reachable" || len(observed.Machines) == 0 {
		return false
	}
	for _, finding := range observed.Findings {
		switch finding.Code {
		case "VAGRANT_METADATA_ID_MISSING", vm.FindingCodeKubernetesAPIUnavailable, vm.FindingCodeKubernetesAPITimeout, "KUBECONFIG_NOT_FOUND":
			continue
		default:
			if strings.Contains(finding.Code, "UNEXPECTED") || strings.Contains(finding.Code, "DUPLICATE") || strings.Contains(finding.Code, "INVALID") || strings.Contains(finding.Code, "UNAVAILABLE") {
				return false
			}
		}
	}
	for _, machine := range observed.Machines {
		// Vagrant status reports the declared machine name even when its
		// provider domain is not created; that name is not a live identity.
		if !machine.Expected || !machine.Managed || machine.Identity.LibvirtUUID != "" || machine.Identity.DomainName != "" || (machine.Identity.VagrantMachine != "" && machine.Identity.VagrantMachine != machine.Name) || machine.Kubernetes.Present || machine.Kubernetes.UID != "" || machine.VagrantState != "not_created" || (machine.LibvirtState != "unknown" && machine.LibvirtState != "not_created" && machine.LibvirtState != "") {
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
	observed, err := s.observe(ctx, deployment, validation.Config)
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
	if appErr := bindPlanEnvironmentConfig(deployment, &created); appErr != nil {
		return upmplan.Plan{}, appErr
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
	if appErr := bindPlanEnvironmentConfig(deployment, &created); appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if created.Disposition == upmplan.DispositionActionRequired {
		if _, err := upmplan.NewStore(deployment.Workspace).Save(created); err != nil {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_STORE_FAILED", Message: err.Error(), Remediation: "inspect the private .upmctl/plans control-state directory", ExitCode: 4}
		}
	}
	return created, nil
}

// PlanEnvironmentMutation creates the immutable Plan used by cluster deploy/
// destroy and one-tail-Worker add/remove. It performs only bounded, read-only
// observation; the fixed command boundary is selected later by Apply.
func (s *Service) PlanEnvironmentMutation(ctx context.Context, cwd, workspace, action, node string, now time.Time) (upmplan.Plan, *Error) {
	validAction := action == upmplan.ActionClusterDeploy || action == upmplan.ActionClusterDestroy || action == upmplan.ActionNodeAdd || action == upmplan.ActionNodeRemove
	if !validAction {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: "unsupported environment mutation Plan action", ExitCode: 70}
	}
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_WORKSPACE_UNTRUSTED", Message: "environment mutation planning requires a digest-bound Managed Environment", Remediation: "adopt or repair the intended workspace before planning a mutation", ExitCode: 3}
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_CONFIG_INVALID", Message: "config.rb is not safe and complete for environment mutation planning", Details: map[string]any{"findings": validation.Findings}, Remediation: "repair config.rb before planning", ExitCode: 3}
	}
	expected := lifecycleExpectedNodeNames(validation.Config)
	inventoryResult, err := upminventory.Load(deployment.Workspace, expected)
	if err != nil {
		return upmplan.Plan{}, lifecycleInventoryError(err)
	}
	observed, err := s.vm.List(ctx, deployment, validation.Config)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_INTERRUPTED", Message: err.Error(), Remediation: "rerun planning with a longer --timeout", ExitCode: 6}
		}
		return upmplan.Plan{}, &Error{Code: "UPMCTL_VM_OBSERVE_FAILED", Message: err.Error(), Remediation: "restore read-only Vagrant/libvirt/Kubernetes observation", ExitCode: 4}
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_MANAGED_STATE_INVALID", Message: err.Error(), Remediation: "repair Managed Environment identity", ExitCode: 3}
	}
	input := upmplan.EnvironmentMutationInput{EnvironmentID: deployment.EnvironmentID, ConfigDigest: validation.Digest, ManagedStateDigest: managedDigest, ObservedStateDigest: observedDigest, InventoryDigest: inventoryResult.SemanticDigest, Observed: observed, NodeCount: validation.Config.NodeCount, Prefix: validation.Config.Prefix, Node: node, Action: action, Now: now, TTL: upmplan.DefaultTTL}
	var created upmplan.Plan
	switch action {
	case upmplan.ActionClusterDeploy:
		created, err = upmplan.NewClusterDeploy(input)
	case upmplan.ActionClusterDestroy:
		created, err = upmplan.NewClusterDestroy(input)
	case upmplan.ActionNodeAdd:
		created, err = upmplan.NewNodeAdd(input)
	case upmplan.ActionNodeRemove:
		created, err = upmplan.NewNodeRemove(input)
	}
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	if appErr := bindPlanEnvironmentConfig(deployment, &created); appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if created.Disposition == upmplan.DispositionActionRequired {
		if _, err := upmplan.NewStore(deployment.Workspace).Save(created); err != nil {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_STORE_FAILED", Message: err.Error(), Remediation: "inspect the private .upmctl/plans control-state directory", ExitCode: 4}
		}
	}
	return created, nil
}

// PlanNodeAddRecovery creates a new cleanup Plan from a terminal partial or
// interrupted node.add Operation. It is deliberately separate from ordinary
// node.remove and never advertises resume/replay of the old Operation.
func (s *Service) PlanNodeAddRecovery(ctx context.Context, cwd, workspace, node, operationID string, now time.Time) (upmplan.Plan, *Error) {
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_WORKSPACE_UNTRUSTED", Message: "node.add recovery planning requires a digest-bound Managed Environment", Remediation: "adopt or repair the intended workspace before planning recovery", ExitCode: 3}
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_CONFIG_INVALID", Message: "config.rb is not safe and complete for node.add recovery planning", Details: map[string]any{"findings": validation.Findings}, Remediation: "repair config.rb before planning recovery", ExitCode: 3}
	}
	if node == "" {
		node = fmt.Sprintf("%s-%d", validation.Config.Prefix, validation.Config.NodeCount)
	}
	fullExpected := lifecycleExpectedNodeNames(validation.Config)
	inventoryResult, err := loadNodeAddRecoveryInventory(deployment.Workspace, fullExpected, node)
	if err != nil {
		return upmplan.Plan{}, lifecycleInventoryError(err)
	}
	observed, err := s.vm.List(ctx, deployment, validation.Config)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_VM_OBSERVE_FAILED", Message: err.Error(), Remediation: "restore read-only Vagrant/libvirt/Kubernetes observation", ExitCode: 4}
	}
	recoveryNeedsKubespray, recoveryErr := s.nodeAddRecoveryNeedsKubespray(deployment, operationID, node, observed, inventoryResult, now)
	if recoveryErr != nil {
		return upmplan.Plan{}, recoveryErr
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_MANAGED_STATE_INVALID", Message: err.Error(), Remediation: "repair the bound Managed Environment identity", ExitCode: 3}
	}
	binding, bindErr := upmtopology.Bind(inventoryResult)
	if bindErr != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_CLUSTER_TOPOLOGY_INVALID", Message: bindErr.Error(), Remediation: "restore the fixed Kubespray inventory before planning recovery", ExitCode: 3}
	}
	runtime := environmentRuntime{Deployment: deployment, Config: validation.Config, Observed: observed, Digest: observedDigest, Inventory: inventoryResult, Topology: binding}
	var recoveryMaintenance *upmplan.MaintenanceEvidence
	if recoveryNeedsKubespray {
		safety, disruptionErr := s.observeNodeAddRecoveryDisruption(ctx, runtime, node)
		if disruptionErr != nil {
			return upmplan.Plan{}, disruptionErr
		}
		evidence, evidenceErr := upmplan.NewMaintenanceEvidence(binding, safety)
		if evidenceErr != nil {
			return upmplan.Plan{}, &Error{Code: "UPMCTL_RECOVERY_DISRUPTION_UNSAFE", Message: evidenceErr.Error(), Remediation: "resolve workload, PDB, storage, attachment, or capacity blockers before planning recovery", ExitCode: 3}
		}
		recoveryMaintenance = &evidence
	}
	input := upmplan.EnvironmentMutationInput{EnvironmentID: deployment.EnvironmentID, ConfigDigest: validation.Digest, ManagedStateDigest: managedDigest, ObservedStateDigest: observedDigest, InventoryDigest: inventoryResult.SemanticDigest, Observed: observed, NodeCount: validation.Config.NodeCount, Prefix: validation.Config.Prefix, Node: node, Now: now, TTL: upmplan.DefaultTTL, RecoveryNeedsKubespray: recoveryNeedsKubespray, RecoveryMaintenance: recoveryMaintenance}
	created, err := upmplan.NewNodeAddRecovery(input, operationID)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), Remediation: "use the exact interrupted node.add Operation ID and current tail worker", ExitCode: 70}
	}
	if appErr := bindPlanEnvironmentConfig(deployment, &created); appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if err := s.verifyNodeAddRecoveryAdmission(deployment, created, runtime); err != nil {
		return upmplan.Plan{}, err
	}
	if _, err := upmplan.NewStore(deployment.Workspace).Save(created); err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_STORE_FAILED", Message: err.Error(), Remediation: "inspect the private .upmctl/plans control-state directory", ExitCode: 4}
	}
	return created, nil
}

// PlanNodeRemoveRecovery creates a new audited control-state repair Plan for
// a terminal node.remove Operation whose target VM is already absent while
// the generated inventory and Managed State still contain the old tail.
func (s *Service) PlanNodeRemoveRecovery(ctx context.Context, cwd, workspace, node, operationID string, now time.Time) (upmplan.Plan, *Error) {
	raw, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if raw.Workspace == "" {
		return upmplan.Plan{}, workspaceNotFound(raw)
	}
	state, err := managedenv.NewStore(raw.Workspace).Read()
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_MANAGED_STATE_INVALID", Message: err.Error(), Remediation: "restore a valid Managed State snapshot before planning node.remove recovery", ExitCode: 3}
	}
	validation := upmconfig.ParseFile(raw.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete || validation.Config.NodeCount >= 8 {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_CONFIG_INVALID", Message: "node.remove recovery requires a safe current config with room for the removed tail declaration", Details: map[string]any{"findings": validation.Findings}, Remediation: "inspect config.rb and the interrupted node.remove Operation", ExitCode: 3}
	}
	if node == "" {
		node = fmt.Sprintf("%s-%d", validation.Config.Prefix, validation.Config.NodeCount+1)
	}
	currentExpected := lifecycleExpectedNodeNames(validation.Config)
	recoveryExpected := append([]string(nil), currentExpected...)
	recoveryExpected = append(recoveryExpected, node)
	inventoryResult, err := upminventory.Load(raw.Workspace, recoveryExpected)
	if err != nil {
		return upmplan.Plan{}, lifecycleInventoryError(err)
	}
	if !inventoryContainsNode(inventoryResult, node) {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_RECOVERY_INVENTORY_INVALID", Message: "generated inventory does not contain the removed tail declaration", Remediation: "inspect the interrupted node.remove Operation and inventory", ExitCode: 3}
	}
	deployment := recoveryManagedDeployment(raw, state)
	observed, err := s.vm.List(ctx, deployment, validation.Config)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_VM_OBSERVE_FAILED", Message: err.Error(), Remediation: "restore read-only Vagrant, libvirt and Kubernetes observation", ExitCode: 4}
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), ExitCode: 70}
	}
	managedDigest, err := managedStateDigest(raw.StateFile)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_MANAGED_STATE_INVALID", Message: err.Error(), Remediation: "inspect the Managed State file before recovery", ExitCode: 3}
	}
	if proofErr := verifyNodeRemoveRecoveryDestroyProof(raw.Workspace, state.EnvironmentID, node, operationID, observed, observedDigest, now.UTC()); proofErr != nil {
		return upmplan.Plan{}, proofErr
	}
	input := upmplan.EnvironmentMutationInput{EnvironmentID: state.EnvironmentID, ConfigDigest: validation.Digest, ManagedStateDigest: managedDigest, ObservedStateDigest: observedDigest, InventoryDigest: inventoryResult.SemanticDigest, Observed: observed, NodeCount: validation.Config.NodeCount, Prefix: validation.Config.Prefix, Node: node, Now: now, TTL: upmplan.DefaultTTL}
	created, err := upmplan.NewNodeRemoveRecovery(input, operationID)
	if err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_FAILED", Message: err.Error(), Remediation: "use the exact removed tail and interrupted Operation", ExitCode: 70}
	}
	if appErr := bindPlanEnvironmentConfig(deployment, &created); appErr != nil {
		return upmplan.Plan{}, appErr
	}
	runtime := environmentRuntime{Deployment: deployment, Config: validation.Config, Observed: observed, Digest: observedDigest, Inventory: inventoryResult}
	if err := validateNodeRemoveRecoveryBoundary(runtime, created); err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_RECOVERY_PRECONDITION_FAILED", Message: err.Error(), Remediation: "wait until the removed VM and Kubernetes Node are absent, then re-observe", ExitCode: 3}
	}
	if _, err := upmplan.NewStore(raw.Workspace).Save(created); err != nil {
		return upmplan.Plan{}, &Error{Code: "UPMCTL_PLAN_STORE_FAILED", Message: err.Error(), Remediation: "inspect the private .upmctl/plans control-state directory", ExitCode: 4}
	}
	return created, nil
}

func verifyNodeRemoveRecoveryDestroyProof(workspace, environmentID, node, operationID string, observed vm.List, observedDigest string, checkedAt time.Time) *Error {
	old, err := operation.NewStore(workspace).Inspect(operationID, checkedAt.UTC())
	if err != nil {
		return &Error{Code: "UPMCTL_RECOVERY_OPERATION_INVALID", Message: err.Error(), Remediation: "use the exact interrupted node.remove Operation ID", ExitCode: 3}
	}
	artifact, err := admission.NewStore(workspace).Read(old.Operation.PlanBinding.PlanID)
	if err != nil || artifact.Claim == nil {
		return &Error{Code: "UPMCTL_RECOVERY_DESTROY_PROOF_INVALID", Message: "the old Operation has no readable integrity-valid PlanClaim artifact", Details: map[string]any{"proofCode": noderecovery.ProofCodeClaimInvalid}, Remediation: "restore the exact immutable admissions/<planId>.json Claim artifact; do not reconstruct or bypass it", ExitCode: 3}
	}
	absenceTarget := operation.TargetObservation{Name: node, Health: "MISSING", VagrantState: "not_created", LibvirtState: "not_created", SSHState: "not-applicable", KubernetesState: "missing"}
	if machine, found := findMachine(observed, node); found {
		payload := observationPayload("RECOVERY_PROOF", machine, observedDigest, true, nil, nil, checkedAt.UTC())
		absenceTarget = payload.Target
		if machine.Identity.LibvirtUUID == "" {
			absenceTarget.LibvirtUUID = nil
		}
		if machine.Identity.KubernetesNodeUID == "" {
			absenceTarget.KubernetesNodeUID = nil
		}
		if machine.Network.InternalIP == "" {
			absenceTarget.InternalIP = nil
		}
		if !machine.Kubernetes.Present {
			absenceTarget.NodeReady = nil
		}
	}
	_, proofErr := noderecovery.ProveNodeRemoveDestroy(noderecovery.DestroyProofInput{
		Operation: old.Operation, Journal: old.Journal.Entries, Claim: *artifact.Claim, EnvironmentID: environmentID, Target: node,
		FreshAbsence: noderecovery.FreshAbsence{
			ObservedAt: checkedAt.UTC(), ObservationComplete: observed.Sources.Vagrant == "observed" && observed.Sources.Libvirt == "observed" && observed.Sources.KubernetesAPI == "reachable", Target: absenceTarget,
		},
		CheckedAt: checkedAt.UTC(),
	})
	if proofErr == nil {
		return nil
	}
	details := map[string]any{}
	var typed *noderecovery.ProofError
	if errors.As(proofErr, &typed) {
		details["proofCode"] = typed.Code
	}
	return &Error{Code: "UPMCTL_RECOVERY_DESTROY_PROOF_INVALID", Message: proofErr.Error(), Details: details, Remediation: "use only the exact node.remove Operation whose journal proves a successful VM destroy receipt and fresh three-source absence", ExitCode: 3}
}

// nodeAddRecoveryNeedsKubespray derives the cleanup shape from immutable
// journal evidence plus the current read-only target observation.  A recovery
// Plan must never guess whether scale touched Kubernetes: the fixed
// remove-node playbook is required when the target Node is currently present.
// If an earlier recovery attempt already removed that Node, the fresh absence
// witness is authoritative and the next recovery Plan must not replay
// remove-node before Vagrant destroy.  The generated Plan records that
// decision in its immutable step list.
func (s *Service) nodeAddRecoveryNeedsKubespray(deployment upmcontext.Deployment, operationID, target string, observed vm.List, inventoryResult upminventory.Result, now time.Time) (bool, *Error) {
	old, err := operation.NewStore(deployment.Workspace).Inspect(operationID, now.UTC())
	if err != nil {
		return false, &Error{Code: "UPMCTL_RECOVERY_OPERATION_INVALID", Message: err.Error(), Remediation: "inspect the interrupted node.add Operation and use its exact ID", ExitCode: 3}
	}
	if old.Operation.Action != upmplan.ActionNodeAdd || old.Operation.EnvironmentBinding.EnvironmentID != deployment.EnvironmentID || old.Operation.Target.Name != target || !oneOfOperationStatus(old.Status, "PARTIAL", "INTERRUPTED") {
		return false, &Error{Code: "UPMCTL_RECOVERY_OPERATION_INVALID", Message: "recovery must reference a terminal partial or interrupted node.add Operation for the same target and environment", Remediation: "use the exact interrupted node.add Operation ID", ExitCode: 3}
	}
	vmCompleted := false
	for _, entry := range old.Journal.Entries {
		switch payload := entry.Payload.(type) {
		case operation.StepRunning:
			if payload.StepID == "environment-01" && payload.StepCode == operation.StepCodeNodeAddVM {
				// A durable STEP_RUNNING alone is not a successful VM boundary,
				// but it proves that cleanup may be required if observation finds
				// an identity left behind.
			}
		case operation.CommandCompleted:
			if payload.StepID == "environment-01" && payload.Outcome == "EXITED" && payload.ExitCode != nil && *payload.ExitCode == 0 {
				vmCompleted = true
			}
		case operation.StepCompleted:
			if payload.StepID == "environment-01" {
				vmCompleted = true
			}
		}
	}
	if !vmCompleted {
		return false, &Error{Code: "UPMCTL_RECOVERY_OPERATION_INVALID", Message: "the referenced Operation does not prove a successful node.add VM boundary", Remediation: "inspect the journal and use a recovery path only after the target VM identity is observable", ExitCode: 3}
	}
	machine, found := findMachine(observed, target)
	if !found || machine.Identity.LibvirtUUID == "" || (machine.VagrantState != "running" && machine.LibvirtState != "running" && machine.VagrantState != "poweroff" && machine.LibvirtState != "shut off") {
		return false, &Error{Code: "UPMCTL_RECOVERY_TARGET_INVALID", Message: "recovery requires an observable tail VM identity before cleanup", Remediation: "restore a complete read-only Vagrant/libvirt observation before generating recovery", ExitCode: 3}
	}
	nodePresent := machine.Kubernetes.Present
	// The current Kubernetes Node presence is the safe discriminator: present means the
	// removal step is still required; absent means a prior attempt already
	// removed it (or scale never registered it), so the next fixed boundary is
	// Vagrant destroy.
	needsKubespray := nodePresent
	if needsKubespray && !inventoryContainsNode(inventoryResult, target) {
		return false, &Error{Code: "UPMCTL_RECOVERY_INVENTORY_INVALID", Message: "recovery needs remove-node but the admitted inventory does not contain the partial Worker", Remediation: "restore the generated inventory through the node.add recovery boundary", ExitCode: 3}
	}
	return needsKubespray, nil
}

func inventoryContainsNode(value upminventory.Result, target string) bool {
	for _, node := range value.Nodes {
		if node.Name == target {
			return true
		}
	}
	return false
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

func environmentPowerState(observed vm.List, binding upmtopology.Binding) string {
	running, stopped := 0, 0
	for _, node := range binding.Nodes {
		machine, found := findMachine(observed, node.Name)
		if !found || machine.Identity.LibvirtUUID == "" {
			return "MIXED"
		}
		switch {
		case machine.VagrantState == "running" && machine.LibvirtState == "running":
			running++
		case isStoppedPowerState(machine.VagrantState) && isStoppedPowerState(machine.LibvirtState):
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

// environmentPowerStateSafeForDestroy proves the bounded identity and power
// facts needed by the explicit cleanup workflow. Unlike cluster start/stop,
// destroy is intentionally allowed to recover a partially changed topology,
// so RUNNING, STOPPED, and MIXED aggregate states are all valid when every
// bound machine has a managed identity and a known Vagrant/libvirt power
// value. Missing or unknown identities remain fail-closed.
func environmentPowerStateSafeForDestroy(observed vm.List, binding upmtopology.Binding) bool {
	if len(binding.Nodes) == 0 {
		return false
	}
	for _, node := range binding.Nodes {
		machine, found := findMachine(observed, node.Name)
		if !found || !machine.Expected || !machine.Managed || machine.Identity.VagrantMachine != node.Name || strings.TrimSpace(machine.Identity.LibvirtUUID) == "" {
			return false
		}
		vagrantRunning := strings.EqualFold(strings.TrimSpace(machine.VagrantState), "running")
		libvirtRunning := strings.EqualFold(strings.TrimSpace(machine.LibvirtState), "running")
		vagrantStopped := isStoppedPowerState(machine.VagrantState)
		libvirtStopped := isStoppedPowerState(machine.LibvirtState)
		if !(vagrantRunning && libvirtRunning) && !(vagrantStopped && libvirtStopped) {
			return false
		}
	}
	return true
}

func isStoppedPowerState(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "stopped", "poweroff", "power off", "shutoff", "shut off":
		return true
	default:
		return false
	}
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
		return finalizeVMLifecyclePlan(deployment, action, input)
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
	return finalizeVMLifecyclePlan(deployment, action, input)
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

func finalizeVMLifecyclePlan(deployment upmcontext.Deployment, action string, input upmplan.VMLifecycleInput) (upmplan.Plan, *Error) {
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
	if appErr := bindPlanEnvironmentConfig(deployment, &created); appErr != nil {
		return upmplan.Plan{}, appErr
	}
	if created.Disposition == upmplan.DispositionActionRequired {
		if _, err := upmplan.NewStore(deployment.Workspace).Save(created); err != nil {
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
	// Status uses the same observer seam as lifecycle admission. This keeps
	// read-only Vagrant serialization and its stable error contract identical
	// across status, VM, node, verify, and report surfaces.
	observed, err := s.observe(ctx, deployment, validation.Config)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return upmstatus.Environment{}, &Error{
				Code:        "UPMCTL_INTERRUPTED",
				Message:     err.Error(),
				Remediation: "rerun status with a positive longer --timeout",
				ExitCode:    6,
			}
		}
		if errors.Is(err, vagrantlock.ErrBusy) {
			return upmstatus.Environment{}, vagrantBusyError(deployment.Workspace)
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

func vagrantBusyError(workspace string) *Error {
	return &Error{
		Code:        "UPMCTL_VAGRANT_BUSY",
		Message:     "Vagrant access is busy for this managed workspace",
		Details:     map[string]any{"workspace": workspace},
		Remediation: "wait for the other upmctl Vagrant command to finish, then retry; use --timeout to bound the wait",
		ExitCode:    3,
	}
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
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return vm.List{}, &Error{
				Code:        "UPMCTL_INTERRUPTED",
				Message:     err.Error(),
				Remediation: "rerun observation with a positive longer --timeout",
				ExitCode:    6,
			}
		}
		if errors.Is(err, vagrantlock.ErrBusy) {
			return vm.List{}, vagrantBusyError(deployment.Workspace)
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

// SSHVM opens a human-only break-glass session to one already observed,
// managed running VM. It deliberately lives outside Plan/Approval/Operation:
// the session is interactive and cannot provide command-level audit evidence,
// but it still uses the trusted workspace and fixed Vagrant argv boundary.
func (s *Service) SSHVM(ctx context.Context, cwd, workspace, name string) *Error {
	if !validNodeName(name) {
		return &Error{Code: "UPMCTL_VM_INVALID", Message: fmt.Sprintf("VM %q is invalid", name), Remediation: "use a managed VM name such as k8s-3", ExitCode: 2}
	}
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return appErr
	}
	if deployment.Workspace == "" {
		return workspaceNotFound(deployment)
	}
	list, appErr := s.ListVMs(ctx, deployment.Workspace, deployment.Workspace)
	if appErr != nil {
		return appErr
	}
	var machine vm.Machine
	found := false
	for _, candidate := range list.Machines {
		if candidate.Name == name {
			machine, found = candidate, true
			break
		}
	}
	if !found {
		return &Error{Code: "UPMCTL_VM_NOT_FOUND", Message: fmt.Sprintf("VM %q was not found in the deployment workspace", name), Details: map[string]any{"workspace": list.Workspace, "name": name}, Remediation: "run upmctl vm list and use an exact managed VM name", ExitCode: 3}
	}
	if !machine.Managed || machine.Identity.VagrantMachine != name || machine.Identity.LibvirtUUID == "" {
		return &Error{Code: "UPMCTL_VM_SSH_UNAVAILABLE", Message: "the requested VM is not a complete managed identity", Remediation: "repair Managed State, Vagrant metadata and libvirt identity before opening SSH", ExitCode: 3}
	}
	if machine.VagrantState != "running" || machine.LibvirtState != "running" {
		return &Error{Code: "UPMCTL_VM_NOT_RUNNING", Message: fmt.Sprintf("VM %q is not running", name), Remediation: "start the VM through an approved upmctl Plan before opening SSH", ExitCode: 3}
	}
	if s.interactiveSSH == nil || s.vagrantExecutable == "" {
		return &Error{Code: "UPMCTL_VM_SSH_UNAVAILABLE", Message: "interactive VM SSH is unavailable in this build", Remediation: "use a build with the local controlling-TTY SSH adapter", ExitCode: 3}
	}
	if s.mutationEnv == nil {
		return &Error{Code: "UPMCTL_MUTATION_ENVIRONMENT_INVALID", Message: "the fixed interactive environment could not be established", Remediation: "repair the local account home and Vagrant home directories", ExitCode: 4}
	}
	environment, err := s.mutationEnv()
	if err != nil {
		return &Error{Code: "UPMCTL_MUTATION_ENVIRONMENT_INVALID", Message: "the fixed interactive environment could not be established", Remediation: "repair the local account home and Vagrant home directories", ExitCode: 4}
	}
	if err := s.interactiveSSH(ctx, s.vagrantExecutable, list.Workspace, name, []string(environment)); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return &Error{Code: "UPMCTL_INTERRUPTED", Message: "interactive VM SSH was interrupted", Remediation: "inspect the guest session and rerun only from a local controlling terminal", ExitCode: 6}
		}
		return &Error{Code: "UPMCTL_VM_SSH_FAILED", Message: "interactive Vagrant SSH failed", Remediation: "inspect VM status and SSH reachability, then retry from the local controlling terminal", ExitCode: 4}
	}
	return nil
}

func CurrentDirectory() string {
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return cwd
}
