package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/clusterhealth"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/clustervagrant"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

type clusterRuntime struct {
	Deployment upmcontext.Deployment
	Config     upmconfig.Config
	Observed   vm.List
	Digest     string
}

type clusterVerifyEvidence struct {
	Complete bool
	Codes    []string
}

// executeClusterWorkflow is the released R3 cluster executor.  It deliberately
// shares the durable journal protocol with the ordinary lifecycle executor,
// but every command is a Vagrant-only node step and every observation is
// whole-environment identity checked.  The application, not Vagrant's exit
// code, decides whether a step is complete.
func (s *Service) executeClusterWorkflow(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, claim admission.PlanClaim, intent operation.Operation, request ApplyRequest, requestedAt time.Time, store *operation.Store, lease *envlock.Lease, clock func() time.Time) (ApplyResult, *Error) {
	return s.executeClusterWorkflowFrom(ctx, cwd, deployment, candidate, claim, intent, request, requestedAt, store, lease, clock, 1, 0, 0, nil, true, true)
}

// executeClusterWorkflowFrom runs the immutable cluster workflow from the
// first unproven step. A non-nil initial runtime is the fresh RECOVERY
// observation supplied by the action-specific resume protocol; in that mode
// the original Plan observed-state digest is intentionally not required to
// match because earlier admitted steps have already changed power state.
func (s *Service) executeClusterWorkflowFrom(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, claim admission.PlanClaim, intent operation.Operation, request ApplyRequest, requestedAt time.Time, store *operation.Store, lease *envlock.Lease, clock func() time.Time, attempt, startIndex, completed int, initialRuntime *clusterRuntime, requirePlanBasis, verifyAdmission bool) (ApplyResult, *Error) {
	if store == nil || lease == nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", "cluster execution requires durable Operation and environment lease", "inspect the immutable admission state before retrying", 70)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "UPMCTL_CONFIG_INVALID", "config.rb is no longer safe and complete before cluster execution", []string{"no Vagrant command was run"}, clock)
	}
	var initial clusterRuntime
	if initialRuntime != nil {
		initial = *initialRuntime
	} else {
		var appErr *Error
		initial, appErr = s.clusterRuntimeObservation(ctx, cwd, deployment, candidate, intent, requirePlanBasis)
		if appErr != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "CLUSTER_EXECUTION_OBSERVATION_FAILED", appErr.Message, []string{"fresh cluster identity observation failed before the first command"}, clock)
		}
	}
	if requirePlanBasis && initial.Digest != candidate.Basis.ObservedStateDigest {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "UPMCTL_PLAN_BASIS_DRIFT", "cluster observed state changed before the first command", []string{"generate a new cluster Plan"}, clock)
	}
	if verifyAdmission {
		if _, appErr := s.verifyClusterAdmission(initial.Deployment, initial.Config, candidate, initial.Observed); appErr != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", appErr.Code, appErr.Message, []string{"fresh cluster admission failed"}, clock)
		}
	}
	if intent.Action == operation.ActionClusterRestart && !clusterBaselineBootIDsPresent(intent) {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "UPMCTL_CLUSTER_BOOT_ID_UNAVAILABLE", "cluster restart requires a boot ID for every bound node", []string{"restore Kubernetes Node bootID observation"}, clock)
	}

	if startIndex < 0 || startIndex >= len(intent.Workflow) {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "UPMCTL_OPERATION_INVALID", "cluster workflow step index is outside the immutable workflow", []string{"inspect the durable Operation journal"}, clock)
	}
	if initialRuntime == nil {
		preStep := intent.Workflow[startIndex]
		pre := clusterObservationPayload("PRE_EXECUTION", initial, preStep.Resource, true, postconditionEvidence{}, clock())
		if _, _, err := store.Append(intent.OperationID, attempt, clock(), pre); err != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
		}
	}
	environment, err := s.mutationEnv()
	if err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "MUTATION_ENVIRONMENT_INVALID", "the fixed Vagrant mutation environment could not be established", []string{"no Vagrant command was run"}, clock)
	}

	for index := startIndex; index < len(intent.Workflow); index++ {
		step := intent.Workflow[index]
		if err := lease.Validate(); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "the environment lease changed at a cluster command boundary", []string{"do not replay the cluster workflow"}, clock)
		}
		runtime, observationErr := s.clusterRuntimeObservation(ctx, cwd, deployment, candidate, intent, false)
		if observationErr != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "CLUSTER_OBSERVATION_FAILED", observationErr.Message, []string{"inspect the durable Operation and cluster state"}, clock)
		}
		deployment = runtime.Deployment
		target, found := findMachine(runtime.Observed, step.Resource)
		if !found || !clusterStepPrecondition(intent, step, target) {
			status, sideEffect := "FAILED", "NOT_STARTED"
			if completed > 0 {
				status, sideEffect = "PARTIAL", "MAY_HAVE_STARTED"
			}
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, sideEffect, "CLUSTER_STEP_PRECONDITION_FAILED", fmt.Sprintf("cluster step %s is not safe for the observed %s state", step.StepID, step.Resource), []string{"the next fixed Vagrant command was not run"}, clock)
		}

		startedAt := clock()
		if _, _, err := store.Append(intent.OperationID, attempt, startedAt, operation.StepRunning{Type: operation.PayloadStepRunning, StepID: step.StepID, StepCode: step.StepCode, StartedAt: startedAt.UTC().Format(time.RFC3339Nano)}); err != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
		}
		if err := lease.Validate(); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "the environment lease changed immediately before a cluster command", []string{"do not replay the step"}, clock)
		}

		command, commandErr := s.executeClusterStep(ctx, intent, step, runtime, environment)
		receipt, receiptErr := appendLifecycleCommandReceiptAtAttempt(store, intent.OperationID, attempt, step.StepID, command, clock)
		if receiptErr != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), receiptErr)
		}
		if err := lease.Validate(); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "the environment lease changed after a cluster command receipt", []string{"inspect the command receipt; do not replay"}, clock)
		}

		post, postErr := s.clusterRuntimeObservation(ctx, cwd, deployment, candidate, intent, false)
		if postErr != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "CLUSTER_POSTCONDITION_UNKNOWN", postErr.Message, []string{"the command receipt is durable but the final power state is unknown"}, clock)
		}
		deployment = post.Deployment
		postTarget, found := findMachine(post.Observed, step.Resource)
		if !found {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "CLUSTER_TARGET_MISSING", "the cluster step target disappeared from read-only observation", []string{"do not replay the Vagrant command"}, clock)
		}
		health := postconditionEvidence{}
		if step.StepCode == operation.StepCodeClusterUp {
			health = s.clusterNodeHealth(ctx, post.Deployment, post.Config, step.Resource)
			// Vagrant returning zero only proves that the domain was started. A
			// newly booted guest can still be SSH reachable while kubelet/API
			// registration and the node health gates are converging. Wait on fresh
			// observations under the same lease instead of treating that normal
			// convergence window as a failed step. No Vagrant command is replayed.
			post, health, postErr = s.waitForClusterUpPostcondition(ctx, cwd, deployment, candidate, intent, step, lease, post, health)
			if postErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "CLUSTER_POSTCONDITION_UNKNOWN", postErr.Message, []string{"the command receipt is durable but cluster health verification did not finish"}, clock)
			}
			deployment = post.Deployment
			postTarget, found = findMachine(post.Observed, step.Resource)
			if !found {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "CLUSTER_TARGET_MISSING", "the cluster step target disappeared during postcondition verification", []string{"do not replay the Vagrant command"}, clock)
			}
		}
		// Starting a fixed cluster is deliberately sequential: each target must
		// prove its own Node, CNI, and critical-DaemonSet health before the next
		// Vagrant command may run. The node checker is target-scoped, so VMs that
		// have not started yet do not block this boundary. The final step still
		// receives the independent full-cluster verification below.
		complete := commandErr == nil && command.successfulExit() && clusterStepCompletionPostcondition(intent, step, postTarget, health)
		if complete && index == len(intent.Workflow)-1 {
			verification, verifyErr := s.waitForClusterFullVerify(ctx, cwd, deployment, candidate, intent, lease, post)
			if verifyErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "CLUSTER_POSTCONDITION_UNKNOWN", verifyErr.Message, []string{"the command receipt is durable but full cluster verification did not finish"}, clock)
			}
			post = verification.Runtime
			deployment = post.Deployment
			postTarget, found = findMachine(post.Observed, step.Resource)
			if !found {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "CLUSTER_TARGET_MISSING", "the cluster step target disappeared during full cluster verification", []string{"do not replay the Vagrant command"}, clock)
			}
			health.Codes = append(health.Codes, verification.Evidence.Codes...)
			complete = commandErr == nil && command.successfulExit() && clusterStepCompletionPostcondition(intent, step, postTarget, health) && verification.Evidence.Complete
		}
		postPayload := clusterObservationPayload("POST_EXECUTION", post, step.Resource, complete, health, clock())
		if _, _, err := store.Append(intent.OperationID, attempt, clock(), postPayload); err != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
		}
		if err := lease.Validate(); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "the environment lease changed before cluster step completion", []string{"inspect the durable Operation"}, clock)
		}
		if complete {
			if _, _, err := store.Append(intent.OperationID, attempt, clock(), operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: step.StepID, ObservationDigest: postPayload.ObservedStateDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: clock().UTC().Format(time.RFC3339Nano)}); err != nil {
				return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
			}
			completed++
			continue
		}
		status, sideEffect, reason, message := clusterStepFailure(step, command, commandErr, completed)
		evidence := []string{"no automatic rollback or replay was attempted"}
		evidence = append(evidence, health.Codes...)
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, sideEffect, reason, message, boundedEvidence(evidence), clock)
	}
	return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "SUCCEEDED", "STARTED", "CLUSTER_WORKFLOW_SUCCEEDED", "every fixed cluster Vagrant step and full postcondition verification completed", []string{"all managed VM identities remained bound", "full cluster power and readiness verification passed"}, clock)
}

// executeClusterStep is the only call site allowed to cross the cluster
// Vagrant mutation boundary.  It constructs no user-controlled argv.
func (s *Service) executeClusterStep(ctx context.Context, intent operation.Operation, step operation.WorkflowStep, runtime clusterRuntime, environment vmstart.Environment) (lifecycleCommandEvidence, error) {
	phase := clustervagrant.PhaseHalt
	if step.StepCode == operation.StepCodeClusterUp {
		phase = clustervagrant.PhaseStart
	}
	target, found := findMachine(runtime.Observed, step.Resource)
	if !found {
		return lifecycleCommandEvidence{Outcome: "START_ERROR"}, fmt.Errorf("cluster target %q is not observed", step.Resource)
	}
	initialState := clustervagrant.StateRunningHealthy
	if phase == clustervagrant.PhaseStart {
		initialState = clustervagrant.StateStopped
	}
	result, err := s.clusterVagrant.Execute(ctx, clustervagrant.Request{Action: intent.Action, RiskLevel: intent.RiskLevel, Phase: phase, Provider: clustervagrant.Provider, Target: step.Resource, TopologyBound: true, TargetExists: target.Managed && target.Expected && target.Identity.LibvirtUUID != "", InitialState: initialState, VagrantExecutable: s.vagrantExecutable, Workspace: runtime.Deployment.Workspace, Environment: clustervagrant.Environment(environment), Timeout: clusterTimeout(phase)})
	return lifecycleCommandEvidence{Outcome: string(result.Outcome), ExitCode: result.ExitCode, Started: result.Started, Stdout: result.Stdout, Stderr: result.Stderr, StdoutTruncated: result.StdoutTruncated, StderrTruncated: result.StderrTruncated}, err
}

func clusterTimeout(phase clustervagrant.Phase) time.Duration {
	if phase == clustervagrant.PhaseStart {
		return clustervagrant.StartExecutionTimeout
	}
	return clustervagrant.HaltExecutionTimeout
}

func (s *Service) clusterRuntimeObservation(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, intent operation.Operation, requirePlanBasis bool) (clusterRuntime, *Error) {
	fresh, appErr := s.DiscoverContext(cwd, deployment.Workspace)
	if appErr != nil {
		return clusterRuntime{}, appErr
	}
	if fresh.Workspace != deployment.Workspace || fresh.EnvironmentID != candidate.EnvironmentID || !fresh.Managed || fresh.Trust != upmcontext.TrustManagedValid {
		return clusterRuntime{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed Environment identity changed during cluster execution", "inspect the bound workspace and generate a new Plan", 3)
	}
	validation := upmconfig.ParseFile(fresh.ConfigFile)
	managedDigest, managedErr := managedStateDigest(fresh.StateFile)
	if !validation.Safe || !validation.Valid || !validation.Complete || validation.Digest != candidate.Basis.ConfigDigest || managedErr != nil || managedDigest != candidate.Basis.ManagedStateDigest {
		return clusterRuntime{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "Config or Managed State changed during cluster execution", "do not continue; generate a new cluster Plan", 3)
	}
	typedBinding, typedErr := loadEnvironmentConfigBinding(fresh)
	if typedErr != nil {
		return clusterRuntime{}, typedErr
	}
	if candidate.Basis.EnvironmentConfigDigest == "" || typedBinding.Digest != candidate.Basis.EnvironmentConfigDigest {
		return clusterRuntime{}, applyError("UPMCTL_ENVIRONMENT_CONFIG_DRIFT", "typed EnvironmentConfig changed during cluster execution", "do not continue; generate a new cluster Plan", 3)
	}
	observed, observeErr := s.observe(ctx, fresh, validation.Config)
	if observeErr != nil {
		if errors.Is(observeErr, context.Canceled) || errors.Is(observeErr, context.DeadlineExceeded) {
			return clusterRuntime{}, applyError("UPMCTL_INTERRUPTED", observeErr.Error(), "inspect the Operation before attempting any recovery", 6)
		}
		return clusterRuntime{}, applyError("UPMCTL_VM_OBSERVE_FAILED", observeErr.Error(), "restore complete Vagrant and libvirt observation", 4)
	}
	if err := operation.ValidateClusterIdentityBaseline(intent, observed); err != nil {
		return clusterRuntime{}, applyError("UPMCTL_CLUSTER_IDENTITY_DRIFT", err.Error(), "do not replay the cluster workflow; repair identity and create a new Plan", 3)
	}
	digest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return clusterRuntime{}, applyError("UPMCTL_OBSERVED_STATE_INVALID", err.Error(), "repair read-only observation before continuing", 3)
	}
	if requirePlanBasis && digest != candidate.Basis.ObservedStateDigest {
		return clusterRuntime{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "cluster observed state changed before the first command", "do not execute; generate a new cluster Plan", 3)
	}
	return clusterRuntime{Deployment: fresh, Config: validation.Config, Observed: observed, Digest: digest}, nil
}

func clusterStepPrecondition(intent operation.Operation, step operation.WorkflowStep, target vm.Machine) bool {
	if !target.Expected || !target.Managed || target.Identity.LibvirtUUID == "" {
		return false
	}
	if step.StepCode == operation.StepCodeClusterHalt {
		return target.Health == "RUNNING_HEALTHY" && target.VagrantState == "running" && target.LibvirtState == "running"
	}
	if step.StepCode == operation.StepCodeClusterUp {
		return target.Health == "STOPPED" && strings.Contains(target.VagrantState, "poweroff") && strings.Contains(target.LibvirtState, "shut off")
	}
	return false
}

func clusterStepPostcondition(intent operation.Operation, step operation.WorkflowStep, target vm.Machine) bool {
	if target.Name != step.Resource || target.Identity.LibvirtUUID == "" {
		return false
	}
	if step.StepCode == operation.StepCodeClusterHalt {
		return target.Health == "STOPPED" && target.VagrantState == "poweroff" && target.LibvirtState == "shut off" && target.Network.SSHState == "unavailable"
	}
	if step.StepCode == operation.StepCodeClusterUp {
		if target.Health != "RUNNING_HEALTHY" || target.VagrantState != "running" || target.LibvirtState != "running" || target.Network.SSHState != "reachable" || !target.Kubernetes.Present || !target.Kubernetes.Ready || target.Kubernetes.BootID == "" {
			return false
		}
		if intent.Action == operation.ActionClusterRestart {
			for _, baseline := range intent.Baseline.VMs {
				if baseline.Name == target.Name {
					return baseline.BootID != "" && baseline.BootID != target.Kubernetes.BootID
				}
			}
			return false
		}
		return true
	}
	return false
}

type clusterFullVerification struct {
	Runtime  clusterRuntime
	Evidence clusterVerifyEvidence
}

func (s *Service) clusterFullVerify(ctx context.Context, runtime clusterRuntime, intent operation.Operation) bool {
	return s.clusterFullVerifyEvidence(ctx, runtime, intent).Complete
}

func (s *Service) clusterFullVerifyEvidence(ctx context.Context, runtime clusterRuntime, intent operation.Operation) clusterVerifyEvidence {
	if intent.Action == operation.ActionClusterStop {
		if runtime.Observed.Sources.Vagrant != "observed" || runtime.Observed.Sources.Libvirt != "observed" {
			return clusterVerifyEvidence{Complete: false, Codes: []string{"UPMCTL_CLUSTER_POWER_OBSERVATION_INCOMPLETE"}}
		}
		for _, machine := range runtime.Observed.Machines {
			if machine.Managed && !clusterStepPostcondition(intent, operation.WorkflowStep{StepCode: operation.StepCodeClusterHalt, Resource: machine.Name}, machine) {
				return clusterVerifyEvidence{Complete: false, Codes: []string{"UPMCTL_CLUSTER_POWER_POSTCONDITION_FAILED"}}
			}
		}
		return clusterVerifyEvidence{Complete: true}
	}
	if !observedStateSafe(runtime.Observed) || runtime.Observed.Sources.KubernetesAPI != "reachable" {
		return clusterVerifyEvidence{Complete: false, Codes: []string{"UPMCTL_CLUSTER_OBSERVATION_INCOMPLETE"}}
	}
	for _, machine := range runtime.Observed.Machines {
		if !machine.Managed || !clusterStepPostcondition(intent, operation.WorkflowStep{StepCode: operation.StepCodeClusterUp, Resource: machine.Name}, machine) {
			return clusterVerifyEvidence{Complete: false, Codes: []string{"UPMCTL_CLUSTER_NODE_POSTCONDITION_FAILED"}}
		}
	}
	return s.clusterVerify(ctx, runtime, intent)
}

// waitForClusterFullVerify gives the whole cluster a bounded read-only
// convergence window after the final Vagrant up. A running guest and a Ready
// Node can briefly precede a healthy CNI/DaemonSet view on another node. Each
// retry re-observes the bound workspace and reruns only the health checker; it
// never replays the already completed Vagrant step. The caller remains
// fail-closed when the deadline expires.
func (s *Service) waitForClusterFullVerify(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, intent operation.Operation, lease *envlock.Lease, current clusterRuntime) (clusterFullVerification, *Error) {
	evidence := s.clusterFullVerifyEvidence(ctx, current, intent)
	if evidence.Complete {
		return clusterFullVerification{Runtime: current, Evidence: evidence}, nil
	}
	if s.postconditionTimeout <= 0 {
		evidence.Codes = append(evidence.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
		return clusterFullVerification{Runtime: current, Evidence: evidence}, nil
	}
	now := s.postconditionNow
	if now == nil {
		now = time.Now
	}
	waiter := s.postconditionWait
	if waiter == nil {
		waiter = waitContext
	}
	verifyContext, cancel := context.WithTimeout(ctx, s.postconditionTimeout)
	defer cancel()
	deadline := now().Add(s.postconditionTimeout)
	for {
		if err := lease.Validate(); err != nil {
			return clusterFullVerification{Runtime: current, Evidence: evidence}, applyError("UPMCTL_ENVIRONMENT_LEASE_LOST", "The environment lock identity changed during full cluster verification", "do not complete or replay the cluster workflow", 3)
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			evidence.Codes = append(evidence.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
			return clusterFullVerification{Runtime: current, Evidence: evidence}, nil
		}
		waitFor := s.postconditionInterval
		if waitFor <= 0 || waitFor > remaining {
			waitFor = remaining
		}
		if err := waiter(verifyContext, waitFor); err != nil {
			if errors.Is(err, context.DeadlineExceeded) && verifyContext.Err() == context.DeadlineExceeded {
				evidence.Codes = append(evidence.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
				return clusterFullVerification{Runtime: current, Evidence: evidence}, nil
			}
			return clusterFullVerification{Runtime: current, Evidence: evidence}, lifecycleObservationError(err)
		}
		next, appErr := s.clusterRuntimeObservation(verifyContext, cwd, deployment, candidate, intent, false)
		if appErr != nil {
			if errors.Is(verifyContext.Err(), context.DeadlineExceeded) {
				evidence.Codes = append(evidence.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
				return clusterFullVerification{Runtime: current, Evidence: evidence}, nil
			}
			return clusterFullVerification{Runtime: current, Evidence: evidence}, appErr
		}
		current = next
		deployment = next.Deployment
		evidence = s.clusterFullVerifyEvidence(verifyContext, current, intent)
		if evidence.Complete {
			return clusterFullVerification{Runtime: current, Evidence: evidence}, nil
		}
	}
}

func clusterObservationPayload(phase string, runtime clusterRuntime, targetName string, complete bool, health postconditionEvidence, at time.Time) operation.ObservationRecorded {
	target, _ := findMachine(runtime.Observed, targetName)
	payload := observationPayload(phase, target, runtime.Digest, complete, health.CNIHealthy, health.CriticalDaemonSetsHealthy, at)
	return payload
}

func clusterHealthComplete(value postconditionEvidence) bool {
	return value.Complete && value.CNIHealthy != nil && *value.CNIHealthy && value.CriticalDaemonSetsHealthy != nil && *value.CriticalDaemonSetsHealthy
}

func clusterStepCompletionPostcondition(intent operation.Operation, step operation.WorkflowStep, target vm.Machine, health postconditionEvidence) bool {
	if !clusterStepPostcondition(intent, step, target) {
		return false
	}
	return step.StepCode != operation.StepCodeClusterUp || clusterHealthComplete(health)
}

// waitForClusterUpPostcondition gives each fixed cluster start step a bounded
// convergence window. The first observation after `vagrant up` commonly sees
// a running domain and reachable SSH before kubelet has registered the Node;
// retrying read-only observation is safe, while replaying the Vagrant command
// is explicitly forbidden. Every start step waits for its target-scoped
// CNI/DaemonSet health before the fixed workflow advances.
func (s *Service) waitForClusterUpPostcondition(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, intent operation.Operation, step operation.WorkflowStep, lease *envlock.Lease, current clusterRuntime, health postconditionEvidence) (clusterRuntime, postconditionEvidence, *Error) {
	target, found := findMachine(current.Observed, step.Resource)
	if found && clusterStepCompletionPostcondition(intent, step, target, health) {
		return current, health, nil
	}
	if s.postconditionTimeout <= 0 {
		health.Codes = append(health.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
		return current, health, nil
	}
	now := s.postconditionNow
	if now == nil {
		now = time.Now
	}
	waiter := s.postconditionWait
	if waiter == nil {
		waiter = waitContext
	}
	verifyContext, cancel := context.WithTimeout(ctx, s.postconditionTimeout)
	defer cancel()
	deadline := now().Add(s.postconditionTimeout)
	for {
		if err := lease.Validate(); err != nil {
			return current, health, applyError("UPMCTL_ENVIRONMENT_LEASE_LOST", "The environment lock identity changed during cluster postcondition verification", "do not complete or replay the cluster step", 3)
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			health.Codes = append(health.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
			return current, health, nil
		}
		waitFor := s.postconditionInterval
		if waitFor <= 0 || waitFor > remaining {
			waitFor = remaining
		}
		if err := waiter(verifyContext, waitFor); err != nil {
			if errors.Is(err, context.DeadlineExceeded) && verifyContext.Err() == context.DeadlineExceeded {
				health.Codes = append(health.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
				return current, health, nil
			}
			return current, health, lifecycleObservationError(err)
		}
		next, appErr := s.clusterRuntimeObservation(verifyContext, cwd, deployment, candidate, intent, false)
		if appErr != nil {
			if errors.Is(verifyContext.Err(), context.DeadlineExceeded) {
				health.Codes = append(health.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
				return current, health, nil
			}
			return current, health, appErr
		}
		current = next
		deployment = next.Deployment
		target, found = findMachine(current.Observed, step.Resource)
		if !found {
			continue
		}
		health = s.clusterNodeHealth(verifyContext, current.Deployment, current.Config, step.Resource)
		if clusterStepCompletionPostcondition(intent, step, target, health) {
			return current, health, nil
		}
	}
}

func clusterHealthFindingCodes(values []clusterhealth.Finding) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, value.Code)
	}
	return result
}

func managedClusterNodes(observed vm.List) []string {
	result := make([]string, 0, len(observed.Machines))
	for _, machine := range observed.Machines {
		if machine.Managed {
			result = append(result, machine.Name)
		}
	}
	return result
}

func clusterBaselineBootIDsPresent(intent operation.Operation) bool {
	for _, machine := range intent.Baseline.VMs {
		if machine.BootID == "" {
			return false
		}
	}
	return true
}

func clusterStepFailure(step operation.WorkflowStep, command lifecycleCommandEvidence, commandErr error, completed int) (string, string, string, string) {
	if command.Outcome == "UNKNOWN" || command.Outcome == "TIMED_OUT" || command.Outcome == "SIGNALED" || errors.Is(commandErr, context.Canceled) || errors.Is(commandErr, context.DeadlineExceeded) {
		return "INTERRUPTED", "MAY_HAVE_STARTED", "CLUSTER_COMMAND_OUTCOME_UNKNOWN", "the cluster command outcome cannot be proven"
	}
	if command.Outcome == "START_ERROR" && completed == 0 {
		return "FAILED", "MAY_HAVE_STARTED", "CLUSTER_COMMAND_START_FAILED", "the first cluster command could not start"
	}
	if step.StepCode == operation.StepCodeClusterUp && commandErr == nil && command.successfulExit() {
		return "PARTIAL", "MAY_HAVE_STARTED", "CLUSTER_POSTCONDITION_NOT_PROVEN", "the cluster start command succeeded but its health postcondition was not proven"
	}
	if completed > 0 {
		return "PARTIAL", "MAY_HAVE_STARTED", "CLUSTER_COMMAND_FAILED", "a cluster command failed after earlier VM state changes"
	}
	return "FAILED", "MAY_HAVE_STARTED", "CLUSTER_COMMAND_FAILED", "the cluster command did not satisfy its postcondition"
}
