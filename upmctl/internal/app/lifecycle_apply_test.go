package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// lifecycleApplyRunner is deliberately a small stateful process boundary. It
// models only the externally observable transitions that each fixed command
// is allowed to cause, while the Service continues to own all admission,
// journal and postcondition decisions.
type lifecycleApplyRunner struct {
	mu sync.Mutex

	kubectlExecutable                 string
	vagrantExecutable                 string
	phase                             lifecycleApplyPhase
	commands                          []runner.Command
	responses                         map[string]lifecycleMutationResponse
	afterMutation                     func(string)
	drainEvidenceUnsafe               bool
	drainEvidenceStaticInfrastructure bool
	nodePayloadOverride               string
	blockMutation                     string
	blockEntered                      chan<- struct{}
	blockRelease                      <-chan struct{}
	blockOnce                         sync.Once
}

type lifecycleApplyPhase string

const (
	lifecyclePhaseRunning    lifecycleApplyPhase = "running"
	lifecyclePhaseCordoned   lifecycleApplyPhase = "cordoned"
	lifecyclePhaseDrained    lifecycleApplyPhase = "drained"
	lifecyclePhaseStopped    lifecycleApplyPhase = "stopped"
	lifecyclePhaseRestarted  lifecycleApplyPhase = "restarted"
	lifecyclePhaseUncordoned lifecycleApplyPhase = "uncordoned"
)

type lifecycleMutationResponse struct {
	result  runner.Result
	err     error
	advance bool
}

func newLifecycleApplyRunner(kubectlExecutable, vagrantExecutable string) *lifecycleApplyRunner {
	return &lifecycleApplyRunner{
		kubectlExecutable: kubectlExecutable,
		vagrantExecutable: vagrantExecutable,
		phase:             lifecyclePhaseRunning,
		responses:         map[string]lifecycleMutationResponse{},
	}
}

func (r *lifecycleApplyRunner) Run(_ context.Context, command runner.Command) (runner.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commands = append(r.commands, command)

	if command.Executable == r.kubectlExecutable && len(command.Args) >= 4 &&
		command.Args[0] == "--kubeconfig" && command.Args[2] == "get" {
		return r.queryResult(command.Args[3])
	}

	key := lifecycleMutationKey(command)
	response, found := r.responses[key]
	if !found {
		response = lifecycleMutationResponse{result: runner.Result{Started: true, ExitCode: 0}, advance: true}
	}
	if key != "" && key == r.blockMutation && r.blockEntered != nil && r.blockRelease != nil {
		r.blockOnce.Do(func() { close(r.blockEntered) })
		<-r.blockRelease
	}
	if response.advance && response.result.Started && response.result.ExitCode == 0 && response.err == nil {
		r.advance(key)
	}
	if r.afterMutation != nil && key != "" {
		r.afterMutation(key)
	}
	return response.result, response.err
}

func (r *lifecycleApplyRunner) queryResult(resource string) (runner.Result, error) {
	var payload string
	switch resource {
	case "nodes":
		payload = lifecycleNodesForPhase(r.phase)
		if r.nodePayloadOverride != "" {
			payload = r.nodePayloadOverride
		}
	case "pods":
		if r.phase == lifecyclePhaseDrained && r.drainEvidenceUnsafe {
			payload = `{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"remaining-workload","namespace":"default","uid":"pod-remaining"},"spec":{"nodeName":"k8s-3"},"status":{"phase":"Running"}}]}`
		} else if r.phase == lifecyclePhaseDrained && r.drainEvidenceStaticInfrastructure {
			payload = `{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"nginx-proxy-k8s-3","namespace":"kube-system","uid":"pod-nginx-proxy","annotations":{"kubernetes.io/config.mirror":"x"},"ownerReferences":[{"kind":"Node","name":"k8s-3","controller":true}]},"spec":{"nodeName":"k8s-3"},"status":{"phase":"Running"}}]}`
		} else {
			payload = emptyKubernetesList("v1", "PodList")
		}
	case "poddisruptionbudgets.policy":
		payload = emptyKubernetesList("policy/v1", "PodDisruptionBudgetList")
	case "persistentvolumes":
		payload = emptyKubernetesList("v1", "PersistentVolumeList")
	case "persistentvolumeclaims":
		payload = emptyKubernetesList("v1", "PersistentVolumeClaimList")
	case "storageclasses.storage.k8s.io":
		payload = emptyKubernetesList("storage.k8s.io/v1", "StorageClassList")
	case "volumeattachments.storage.k8s.io":
		payload = emptyKubernetesList("storage.k8s.io/v1", "VolumeAttachmentList")
	default:
		return runner.Result{}, fmt.Errorf("unexpected lifecycle read resource %q", resource)
	}
	return runner.Result{Started: true, ExitCode: 0, Stdout: payload}, nil
}

func (r *lifecycleApplyRunner) advance(key string) {
	switch key {
	case "cordon":
		r.phase = lifecyclePhaseCordoned
	case "drain":
		r.phase = lifecyclePhaseDrained
	case "halt":
		r.phase = lifecyclePhaseStopped
	case "up":
		r.phase = lifecyclePhaseRestarted
	case "uncordon":
		r.phase = lifecyclePhaseUncordoned
	}
}

func (r *lifecycleApplyRunner) observation(pre vm.List) vm.List {
	r.mu.Lock()
	phase := r.phase
	r.mu.Unlock()
	observed := cloneVMList(pre)
	target, found := machineByName(&observed, "k8s-3")
	if !found {
		return observed
	}
	switch phase {
	case lifecyclePhaseCordoned, lifecyclePhaseDrained:
		target.Kubernetes.Unschedulable = true
	case lifecyclePhaseStopped:
		target.Health, target.Consistency = "STOPPED", "consistent"
		target.VagrantState, target.LibvirtState, target.KubernetesState = "poweroff", "shut off", "not-ready"
		target.Power.Vagrant, target.Power.Libvirt = "poweroff", "shut off"
		target.Network.SSHState = "unavailable"
		target.Kubernetes.Unschedulable = true
		target.Kubernetes.Ready, target.Kubernetes.State = false, "not-ready"
	case lifecyclePhaseRestarted:
		setLifecycleRestartedTarget(target, true)
	case lifecyclePhaseUncordoned:
		setLifecycleRestartedTarget(target, false)
	}
	return observed
}

func setLifecycleRestartedTarget(target *vm.Machine, cordoned bool) {
	target.Health, target.Consistency = "RUNNING_HEALTHY", "consistent"
	target.VagrantState, target.LibvirtState, target.KubernetesState = "running", "running", "ready"
	target.Power.Vagrant, target.Power.Libvirt = "running", "running"
	target.Network.SSHState = "reachable"
	target.Kubernetes.Unschedulable = cordoned
	target.Kubernetes.Ready, target.Kubernetes.State = true, "ready"
	target.Kubernetes.BootID = "boot-k8s-3-restarted"
}

func (r *lifecycleApplyRunner) mutationCalls() []runner.Command {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]runner.Command, 0, len(r.commands))
	for _, command := range r.commands {
		if lifecycleMutationKey(command) != "" {
			result = append(result, command)
		}
	}
	return result
}

func lifecycleMutationKey(command runner.Command) string {
	if len(command.Args) == 0 {
		return ""
	}
	if command.Executable != "" && filepath.Base(command.Executable) == "vagrant" {
		switch command.Args[0] {
		case "halt", "up":
			return command.Args[0]
		}
	}
	if len(command.Args) >= 3 && command.Args[0] == "--kubeconfig" {
		switch command.Args[2] {
		case "cordon", "drain", "uncordon":
			return command.Args[2]
		}
	}
	return ""
}

func lifecycleNodesForPhase(phase lifecycleApplyPhase) string {
	result := lifecycleNodeList()
	if phase == lifecyclePhaseCordoned || phase == lifecyclePhaseDrained || phase == lifecyclePhaseStopped || phase == lifecyclePhaseRestarted {
		result = strings.Replace(result,
			`{"metadata":{"name":"k8s-3","uid":"node-uid-3"}`,
			`{"metadata":{"name":"k8s-3","uid":"node-uid-3"},"spec":{"unschedulable":true}`,
			1,
		)
	}
	if phase == lifecyclePhaseStopped {
		result = strings.Replace(result, `{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.100.103"}]`, `{"type":"Ready","status":"False"}],"addresses":[{"type":"InternalIP","address":"192.168.100.103"}]`, 1)
	}
	if phase == lifecyclePhaseRestarted || phase == lifecyclePhaseUncordoned {
		result = strings.Replace(result, `"bootID":"boot-k8s-3"`, `"bootID":"boot-k8s-3-restarted"`, 1)
	}
	return result
}

func lifecycleApplyFixture(t *testing.T, action string) (string, upmplan.Plan, *Service, *lifecycleApplyRunner) {
	t.Helper()
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	plannerRunner := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	planner := New(plannerRunner)
	planner.kubectlExecutable = kubectlExecutable
	createdAt := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	var (
		candidate upmplan.Plan
		appErr    *Error
	)
	switch action {
	case upmplan.ActionVMStop:
		candidate, appErr = planner.PlanVMStop(context.Background(), workspace, workspace, "k8s-3", createdAt)
	case upmplan.ActionVMRestart:
		candidate, appErr = planner.PlanVMRestart(context.Background(), workspace, workspace, "k8s-3", createdAt)
	default:
		t.Fatalf("unsupported fixture action %q", action)
	}
	if appErr != nil {
		t.Fatalf("create lifecycle Plan: %#v", appErr)
	}
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatalf("observe lifecycle fixture: %#v", appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-lifecycle-approval")

	vagrantExecutable := lifecycleVagrantExecutable(t)
	commandRunner := newLifecycleApplyRunner(kubectlExecutable, vagrantExecutable)
	service := New(commandRunner)
	service.vagrantExecutable = vagrantExecutable
	service.kubectlExecutable = kubectlExecutable
	service.mutationEnv = func() (vmstart.Environment, error) {
		return vmstart.Environment{"HOME=/tmp"}, nil
	}
	service.observe = func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error) {
		return commandRunner.observation(pre), nil
	}
	healthy := true
	service.postcondition = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence {
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: true}
	}
	return workspace, candidate, service, commandRunner
}

func TestApplyLifecycleStopRunsClosedWorkflowAndPreservesCordon(t *testing.T) {
	workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMStop)
	now := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-lifecycle-stop-success", CLIVersion: "0.1.0-test"}, fixedClock(now))
	if appErr != nil {
		t.Fatalf("ApplyPlan(vm.stop) error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "lifecycle-stop" || result.Operation.Recovery.ResumeAvailable || result.Operation.Recovery.ResumeRequired {
		t.Fatalf("vm.stop operation = %#v", result.Operation)
	}
	assertLifecycleMutationOrder(t, commandRunner.mutationCalls(), commandRunner.kubectlExecutable, commandRunner.vagrantExecutable, []string{"cordon", "drain", "halt"})
	assertLifecycleWorkflowJournal(t, result, []string{"lifecycle-cordon", "lifecycle-drain", "lifecycle-stop"})
}

func TestApplyLifecycleRestartRunsClosedWorkflowAndRestoresScheduling(t *testing.T) {
	workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
	now := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-lifecycle-restart-success", CLIVersion: "0.1.0-test"}, fixedClock(now))
	if appErr != nil {
		t.Fatalf("ApplyPlan(vm.restart) error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "lifecycle-uncordon" || result.Operation.Recovery.ResumeAvailable || result.Operation.Recovery.ResumeRequired {
		t.Fatalf("vm.restart operation = %#v", result.Operation)
	}
	assertLifecycleMutationOrder(t, commandRunner.mutationCalls(), commandRunner.kubectlExecutable, commandRunner.vagrantExecutable, []string{"cordon", "drain", "halt", "up", "uncordon"})
	assertLifecycleWorkflowJournal(t, result, []string{"lifecycle-cordon", "lifecycle-drain", "lifecycle-stop", "lifecycle-start", "lifecycle-uncordon"})
}

func TestApplyLifecyclePersistsEveryCommandOutcomeAndNeverContinuesPastFailure(t *testing.T) {
	type outcomeFixture struct {
		name           string
		response       lifecycleMutationResponse
		wantOutcome    string
		wantStatus     string
		wantReasonBase string
	}
	outcomes := []outcomeFixture{
		{
			name:           "nonzero",
			response:       lifecycleMutationResponse{result: runner.Result{Started: true, ExitCode: 17}, err: errors.New("command exited 17")},
			wantOutcome:    "EXITED",
			wantStatus:     "PARTIAL",
			wantReasonBase: "LIFECYCLE_COMMAND_FAILED",
		},
		{
			name:           "zero-exit-with-error",
			response:       lifecycleMutationResponse{result: runner.Result{Started: true, ExitCode: 0}, err: errors.New("runner reported a contradictory execution error")},
			wantOutcome:    "EXITED",
			wantStatus:     "PARTIAL",
			wantReasonBase: "LIFECYCLE_POSTCONDITION_FAILED",
		},
		{
			name:           "timed-out",
			response:       lifecycleMutationResponse{result: runner.Result{Started: true, ExitCode: -1}, err: context.DeadlineExceeded},
			wantOutcome:    "TIMED_OUT",
			wantStatus:     "INTERRUPTED",
			wantReasonBase: "LIFECYCLE_COMMAND_OUTCOME_UNKNOWN",
		},
		{
			name:           "signaled",
			response:       lifecycleMutationResponse{result: runner.Result{Started: true, ExitCode: -1}, err: context.Canceled},
			wantOutcome:    "SIGNALED",
			wantStatus:     "INTERRUPTED",
			wantReasonBase: "LIFECYCLE_COMMAND_OUTCOME_UNKNOWN",
		},
		{
			name:           "unknown",
			response:       lifecycleMutationResponse{result: runner.Result{Started: true, ExitCode: -1}, err: errors.New("terminal process state unavailable")},
			wantOutcome:    "UNKNOWN",
			wantStatus:     "INTERRUPTED",
			wantReasonBase: "LIFECYCLE_COMMAND_OUTCOME_UNKNOWN",
		},
		{
			name:           "start-error",
			response:       lifecycleMutationResponse{result: runner.Result{Started: false, ExitCode: -1}, err: errors.New("process did not start")},
			wantOutcome:    "START_ERROR",
			wantStatus:     "PARTIAL",
			wantReasonBase: "LIFECYCLE_COMMAND_FAILED",
		},
	}
	steps := []struct {
		mutation string
		stepID   string
	}{
		{mutation: "cordon", stepID: "lifecycle-cordon"},
		{mutation: "drain", stepID: "lifecycle-drain"},
		{mutation: "halt", stepID: "lifecycle-stop"},
		{mutation: "up", stepID: "lifecycle-start"},
		{mutation: "uncordon", stepID: "lifecycle-uncordon"},
	}
	for index, step := range steps {
		for _, outcome := range outcomes {
			t.Run(step.mutation+"/"+outcome.name, func(t *testing.T) {
				workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
				commandRunner.responses[step.mutation] = outcome.response
				result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
					ApplyRequest{RequestID: "req-lifecycle-" + step.mutation + "-" + outcome.name, CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
				if appErr != nil {
					t.Fatalf("ApplyPlan() error = %#v", appErr)
				}
				wantStatus, wantReason := outcome.wantStatus, outcome.wantReasonBase
				if outcome.name == "start-error" && index == 0 {
					wantStatus, wantReason = "FAILED", "LIFECYCLE_COMMAND_START_FAILED"
				}
				if result.Operation.Status != wantStatus || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != wantReason {
					t.Fatalf("terminal = %#v, want status/reason %s/%s", result.Operation, wantStatus, wantReason)
				}
				calls := commandRunner.mutationCalls()
				wantMutations := make([]string, index+1)
				for callIndex := range wantMutations {
					wantMutations[callIndex] = steps[callIndex].mutation
				}
				assertLifecycleMutationActions(t, calls, wantMutations)
				assertLifecycleWorkflowJournal(t, result, lifecycleStepIDs(steps[:index]))
				receipt, found := lifecycleCommandReceipt(result, step.stepID)
				if !found || receipt.Outcome != outcome.wantOutcome {
					t.Fatalf("command receipt for %s = %#v, found=%t, want outcome %s", step.stepID, receipt, found, outcome.wantOutcome)
				}
			})
		}
	}
}

func TestApplyLifecycleLostLeaseAfterAnyCommandReceiptNeverAdvancesOrSucceeds(t *testing.T) {
	steps := []struct {
		mutation string
		stepID   string
	}{
		{mutation: "cordon", stepID: "lifecycle-cordon"},
		{mutation: "drain", stepID: "lifecycle-drain"},
		{mutation: "halt", stepID: "lifecycle-stop"},
		{mutation: "up", stepID: "lifecycle-start"},
		{mutation: "uncordon", stepID: "lifecycle-uncordon"},
	}
	for index, step := range steps {
		t.Run(step.mutation, func(t *testing.T) {
			workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
			var tamperErr error
			commandRunner.afterMutation = func(action string) {
				if action != step.mutation || tamperErr != nil {
					return
				}
				path := filepath.Join(workspace, ".upmctl", "locks", candidate.EnvironmentID, "fencing", "00000000000000000001.token")
				tamperErr = os.Chmod(path, 0o644)
			}
			result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
				ApplyRequest{RequestID: "req-lifecycle-lease-loss-" + step.mutation, CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
			if tamperErr != nil {
				t.Fatalf("tamper fencing token: %v", tamperErr)
			}
			if appErr != nil {
				t.Fatalf("ApplyPlan() error = %#v", appErr)
			}
			if result.Operation.Status != "INTERRUPTED" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_LEASE_LOST" {
				t.Fatalf("lease-loss Operation = %#v", result.Operation)
			}
			wantMutations := make([]string, index+1)
			for callIndex := range wantMutations {
				wantMutations[callIndex] = steps[callIndex].mutation
			}
			assertLifecycleMutationActions(t, commandRunner.mutationCalls(), wantMutations)
			assertLifecycleWorkflowJournal(t, result, lifecycleStepIDs(steps[:index]))
			if receipt, found := lifecycleCommandReceipt(result, step.stepID); !found || receipt.Outcome != "EXITED" || receipt.ExitCode == nil || *receipt.ExitCode != 0 {
				t.Fatalf("lost-lease receipt = %#v, found=%t", receipt, found)
			}
		})
	}
}

func TestApplyLifecycleRestartWaitsForBoundedHealthConvergenceBeforeUncordon(t *testing.T) {
	workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
	current := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
	service.postconditionNow = func() time.Time { return current }
	service.postconditionTimeout = 10 * time.Second
	service.postconditionInterval = time.Second
	waits := 0
	service.postconditionWait = func(context.Context, time.Duration) error {
		waits++
		current = current.Add(time.Second)
		return nil
	}
	healthCalls := 0
	service.postcondition = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence {
		healthCalls++
		healthy := healthCalls >= 2
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: healthy}
	}

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-lifecycle-health-converges", CLIVersion: "0.1.0-test"}, fixedClock(current))
	if appErr != nil || result.Operation.Status != "SUCCEEDED" {
		t.Fatalf("ApplyPlan(restart) = %#v, %#v", result, appErr)
	}
	if waits != 1 || healthCalls < 3 {
		t.Fatalf("health convergence waits/calls = %d/%d, want 1 and at least 3", waits, healthCalls)
	}
	assertLifecycleMutationActions(t, commandRunner.mutationCalls(), []string{"cordon", "drain", "halt", "up", "uncordon"})
}

func TestApplyLifecycleRestartHealthTimeoutDoesNotUncordon(t *testing.T) {
	workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
	current := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
	service.postconditionNow = func() time.Time { return current }
	service.postconditionTimeout = 2 * time.Second
	service.postconditionInterval = time.Second
	service.postconditionWait = func(context.Context, time.Duration) error {
		current = current.Add(time.Second)
		return nil
	}
	service.postcondition = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence {
		unhealthy := false
		return postconditionEvidence{CNIHealthy: &unhealthy, CriticalDaemonSetsHealthy: &unhealthy, Complete: false, Codes: []string{"UPMCTL_TEST_HEALTH_PENDING"}}
	}

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-lifecycle-health-timeout", CLIVersion: "0.1.0-test"}, fixedClock(current))
	if appErr != nil || result.Operation.Status != "PARTIAL" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "LIFECYCLE_POSTCONDITION_FAILED" {
		t.Fatalf("ApplyPlan(restart) = %#v, %#v", result, appErr)
	}
	if !containsString(result.Operation.Terminal.Evidence, "UPMCTL_POSTCONDITION_TIMEOUT") {
		t.Fatalf("timeout terminal evidence = %#v", result.Operation.Terminal)
	}
	assertLifecycleMutationActions(t, commandRunner.mutationCalls(), []string{"cordon", "drain", "halt", "up"})
	assertLifecycleWorkflowJournal(t, result, []string{"lifecycle-cordon", "lifecycle-drain", "lifecycle-stop"})
}

func TestApplyLifecycleDrainWithoutFreshWorkloadRemovalEvidenceNeverHalts(t *testing.T) {
	workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
	commandRunner.drainEvidenceUnsafe = true
	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-lifecycle-drain-evidence-missing", CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
	if appErr != nil || result.Operation.Status != "PARTIAL" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "DRAIN_POSTCONDITION_FAILED" {
		t.Fatalf("ApplyPlan(restart) = %#v, %#v", result, appErr)
	}
	assertLifecycleMutationActions(t, commandRunner.mutationCalls(), []string{"cordon", "drain"})
	assertLifecycleWorkflowJournal(t, result, []string{"lifecycle-cordon"})
	if receipt, found := lifecycleCommandReceipt(result, "lifecycle-drain"); !found || receipt.Outcome != "EXITED" || receipt.ExitCode == nil || *receipt.ExitCode != 0 {
		t.Fatalf("drain receipt = %#v, found=%t", receipt, found)
	}
}

func TestApplyLifecycleDrainAcceptsKnownStaticInfrastructurePod(t *testing.T) {
	workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
	commandRunner.drainEvidenceStaticInfrastructure = true
	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-lifecycle-static-infrastructure", CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
	if appErr != nil || result.Operation.Status != "SUCCEEDED" {
		t.Fatalf("ApplyPlan(restart with static infrastructure) = %#v, %#v", result, appErr)
	}
	assertLifecycleMutationActions(t, commandRunner.mutationCalls(), []string{"cordon", "drain", "halt", "up", "uncordon"})
	for _, entry := range result.Operation.Journal.Entries {
		if observation, ok := entry.Payload.(operation.ObservationRecorded); ok && observation.Phase == "POST_EXECUTION" && observation.Target.WorkloadsDrained != nil {
			if !*observation.Target.WorkloadsDrained {
				t.Fatalf("static infrastructure pod was not considered drained: %#v", observation.Target)
			}
			return
		}
	}
	t.Fatal("drain postcondition observation was not recorded")
}

func TestLifecycleOperationResumeIsExplicitlyUnavailableAndNeverReplays(t *testing.T) {
	workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
	commandRunner.responses["halt"] = lifecycleMutationResponse{result: runner.Result{Started: true, ExitCode: 17}, err: errors.New("halt exited 17")}
	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-lifecycle-no-resume", CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
	if appErr != nil || result.Operation.Status != "PARTIAL" {
		t.Fatalf("ApplyPlan(restart) = %#v, %#v", result, appErr)
	}
	beforeCalls := len(commandRunner.mutationCalls())
	repeated, repeatErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-lifecycle-repeat-after-partial", CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 30, 0, time.UTC)))
	if repeatErr != nil || repeated.Disposition != applyReusedTerminal || repeated.Operation.Status != "PARTIAL" || len(commandRunner.mutationCalls()) != beforeCalls {
		t.Fatalf("repeated lifecycle Apply = %#v, %#v, calls=%#v", repeated, repeatErr, commandRunner.mutationCalls())
	}
	resumeRunner := &countingRunner{}
	_, resumeErr := New(resumeRunner).ResumeOperation(context.Background(), workspace, workspace, result.Operation.Operation.OperationID, fixedClock(time.Date(2026, 7, 17, 8, 4, 0, 0, time.UTC)))
	if resumeErr == nil || resumeErr.Code != "UPMCTL_LIFECYCLE_RESUME_UNAVAILABLE" {
		t.Fatalf("ResumeOperation() error = %#v", resumeErr)
	}
	if resumeRunner.calls != 0 || len(commandRunner.mutationCalls()) != beforeCalls {
		t.Fatalf("lifecycle resume used a runner or replayed mutation: resume=%d mutations=%#v", resumeRunner.calls, commandRunner.mutationCalls())
	}
}

func TestApplyLifecycleConcurrentInvocationsMutateOnceAndReturnExistingOperation(t *testing.T) {
	workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
	entered := make(chan struct{})
	release := make(chan struct{})
	commandRunner.blockMutation = "cordon"
	commandRunner.blockEntered = entered
	commandRunner.blockRelease = release
	now := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
	type outcome struct {
		result ApplyResult
		err    *Error
	}
	firstDone := make(chan outcome, 1)
	go func() {
		result, err := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
			ApplyRequest{RequestID: "req-lifecycle-concurrent-first", CLIVersion: "0.1.0-test"}, fixedClock(now))
		firstDone <- outcome{result: result, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first lifecycle Apply did not reach the cordon mutation boundary")
	}
	secondDone := make(chan outcome, 1)
	go func() {
		result, err := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
			ApplyRequest{RequestID: "req-lifecycle-concurrent-second", CLIVersion: "0.1.0-test"}, fixedClock(now))
		secondDone <- outcome{result: result, err: err}
	}()
	close(release)
	var first, second outcome
	select {
	case first = <-firstDone:
	case <-time.After(10 * time.Second):
		t.Fatal("first lifecycle Apply did not finish")
	}
	select {
	case second = <-secondDone:
	case <-time.After(10 * time.Second):
		t.Fatal("second lifecycle Apply did not finish")
	}
	if first.err != nil || first.result.Operation.Status != "SUCCEEDED" {
		t.Fatalf("first Apply = %#v, %#v", first.result, first.err)
	}
	if second.err != nil || second.result.Disposition != applyReusedTerminal || second.result.Operation.Operation.OperationID != first.result.Operation.Operation.OperationID || second.result.Operation.Status != "SUCCEEDED" {
		t.Fatalf("second Apply = %#v, %#v", second.result, second.err)
	}
	assertLifecycleMutationActions(t, commandRunner.mutationCalls(), []string{"cordon", "drain", "halt", "up", "uncordon"})
}

func TestApplyLifecycleImmutableEvidenceDriftBlocksBeforeAnyMutation(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, workspace string, service *Service, commandRunner *lifecycleApplyRunner)
		code  string
	}{
		{
			name: "observed node identity",
			setup: func(t *testing.T, _ string, service *Service, _ *lifecycleApplyRunner) {
				t.Helper()
				baseObserve := service.observe
				service.observe = func(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config) (vm.List, error) {
					observed, err := baseObserve(ctx, deployment, config)
					if err != nil {
						return observed, err
					}
					target, found := machineByName(&observed, "k8s-3")
					if !found {
						t.Fatal("fixture target is missing")
					}
					target.Identity.KubernetesNodeUID = "node-uid-replaced"
					target.Kubernetes.UID = "node-uid-replaced"
					return observed, nil
				}
			},
			code: "UPMCTL_PLAN_BASIS_DRIFT",
		},
		{
			name: "inventory role binding",
			setup: func(t *testing.T, workspace string, _ *Service, _ *lifecycleApplyRunner) {
				t.Helper()
				path := filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory")
				contents := strings.Replace(validLifecycleInventory(), "[etcd]\nk8s-1", "[etcd]\nk8s-1\nk8s-3", 1)
				if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			code: "UPMCTL_INVENTORY_TOPOLOGY_DRIFT",
		},
		{
			name: "disruption boot identity",
			setup: func(t *testing.T, _ string, _ *Service, commandRunner *lifecycleApplyRunner) {
				t.Helper()
				commandRunner.nodePayloadOverride = strings.Replace(lifecycleNodeList(), `"bootID":"boot-k8s-3"`, `"bootID":"boot-k8s-3-drifted"`, 1)
			},
			code: "UPMCTL_DISRUPTION_DRIFT",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace, candidate, service, commandRunner := lifecycleApplyFixture(t, upmplan.ActionVMRestart)
			test.setup(t, workspace, service, commandRunner)
			_, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
				ApplyRequest{RequestID: "req-lifecycle-drift-" + strings.ReplaceAll(test.name, " ", "-"), CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
			if appErr == nil || appErr.Code != test.code {
				t.Fatalf("ApplyPlan() error = %#v, want %s", appErr, test.code)
			}
			if calls := commandRunner.mutationCalls(); len(calls) != 0 {
				t.Fatalf("immutable evidence drift invoked lifecycle mutations: %#v", calls)
			}
			if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", "operations")); !os.IsNotExist(err) {
				t.Fatalf("immutable evidence drift created Operation state: %v", err)
			}
		})
	}
}

func lifecycleStepIDs(steps []struct {
	mutation string
	stepID   string
}) []string {
	result := make([]string, 0, len(steps))
	for _, step := range steps {
		result = append(result, step.stepID)
	}
	return result
}

func lifecycleCommandReceipt(result ApplyResult, stepID string) (operation.CommandCompleted, bool) {
	for _, entry := range result.Operation.Journal.Entries {
		if receipt, ok := entry.Payload.(operation.CommandCompleted); ok && receipt.StepID == stepID {
			return receipt, true
		}
	}
	return operation.CommandCompleted{}, false
}

func assertLifecycleMutationActions(t *testing.T, calls []runner.Command, want []string) {
	t.Helper()
	got := make([]string, 0, len(calls))
	for _, call := range calls {
		got = append(got, lifecycleMutationKey(call))
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("lifecycle mutations = %#v, want %#v; calls=%#v", got, want, calls)
	}
}

func assertLifecycleMutationOrder(t *testing.T, calls []runner.Command, kubectlExecutable, vagrantExecutable string, want []string) {
	t.Helper()
	if len(calls) != len(want) {
		t.Fatalf("lifecycle mutation count = %d, want %d; calls=%#v", len(calls), len(want), calls)
	}
	for index, action := range want {
		call := calls[index]
		if lifecycleMutationKey(call) != action || !call.CleanEnv || !call.RequireAbsoluteExecutable || call.MaxOutputBytes != runner.DefaultMutationMaxOutputBytes {
			t.Fatalf("mutation[%d] = %#v, want closed %s command", index, call, action)
		}
		switch action {
		case "cordon":
			assertLifecycleArgs(t, call, kubectlExecutable, []string{"--kubeconfig", call.Args[1], "cordon", "k8s-3"})
		case "drain":
			assertLifecycleArgs(t, call, kubectlExecutable, []string{"--kubeconfig", call.Args[1], "drain", "k8s-3", "--ignore-daemonsets", "--delete-emptydir-data", "--timeout=10m"})
		case "halt":
			assertLifecycleArgs(t, call, vagrantExecutable, []string{"halt", "k8s-3"})
		case "up":
			assertLifecycleArgs(t, call, vagrantExecutable, []string{"up", "k8s-3", "--provider=libvirt", "--no-provision"})
		case "uncordon":
			assertLifecycleArgs(t, call, kubectlExecutable, []string{"--kubeconfig", call.Args[1], "uncordon", "k8s-3"})
		}
	}
}

func assertLifecycleArgs(t *testing.T, call runner.Command, executable string, want []string) {
	t.Helper()
	if call.Executable != executable || fmt.Sprint(call.Args) != fmt.Sprint(want) {
		t.Fatalf("command = %#v, want executable=%q args=%#v", call, executable, want)
	}
}

func assertLifecycleWorkflowJournal(t *testing.T, result ApplyResult, steps []string) {
	t.Helper()
	completed := make([]string, 0, len(steps))
	for _, entry := range result.Operation.Journal.Entries {
		if value, ok := entry.Payload.(operation.StepCompleted); ok {
			completed = append(completed, value.StepID)
		}
	}
	if fmt.Sprint(completed) != fmt.Sprint(steps) {
		t.Fatalf("completed workflow steps = %#v, want %#v; journal=%#v", completed, steps, result.Operation.Journal.Entries)
	}
}
