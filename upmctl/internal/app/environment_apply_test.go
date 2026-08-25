package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/environmentconfig"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	getenvironment "github.com/upmio/kubespray-upm/upmctl/internal/executor/environment"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/kubectlmaintenance"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/managedenv"
	"github.com/upmio/kubespray-upm/upmctl/internal/noderecovery"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// environmentApplyRunner is deliberately permissive about read-only calls
// because environment Apply tests inject the observation surface. It still
// records every external mutation command and can fail one exact boundary.
type environmentApplyRunner struct {
	calls   []runner.Command
	failAt  int
	failRes runner.Result
	failErr error
	onRun   func(runner.Command)
}

func (r *environmentApplyRunner) Run(ctx context.Context, command runner.Command) (runner.Result, error) {
	if err := ctx.Err(); err != nil {
		return runner.Result{ExitCode: -1}, err
	}
	r.calls = append(r.calls, command)
	if r.onRun != nil {
		r.onRun(command)
	}
	if r.failAt > 0 && len(r.calls) == r.failAt {
		return r.failRes, r.failErr
	}
	return runner.Result{Started: true, ExitCode: 0}, nil
}

func TestEnvironmentClusterDeployApplyPersistsJournalAndManagedState(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionClusterDeploy, nil)
	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-deploy", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.SideEffectState != "STARTED" || result.Operation.LastCompletedStep != "environment-02" {
		t.Fatalf("cluster deploy operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 1 || !sameArgs(fixture.runner.calls[0].Args, []string{"up", "--provider=libvirt", "--no-parallel", "--provision"}) {
		t.Fatalf("cluster deploy mutation calls = %#v", fixture.runner.calls)
	}
	if !containsString(fixture.runner.calls[0].Env, "UPMCTL_ANSIBLE_PLAYBOOK="+fixture.service.ansibleExecutable) {
		t.Fatalf("cluster deploy did not bind the canonical Ansible executable: env=%#v", fixture.runner.calls[0].Env)
	}
	binding := result.Operation.Operation.Executor.EnvironmentBinding
	if binding == nil || binding.AnsibleExecutablePathDigest == "" {
		t.Fatalf("cluster deploy Operation did not digest-bind Ansible: %#v", binding)
	}
	missingAnsibleBinding := result.Operation.Operation
	missingAnsibleBinding.OperationDigest = ""
	missingAnsibleBinding.Executor.EnvironmentBinding.AnsibleExecutablePathDigest = ""
	if _, err := operation.NewIntent(missingAnsibleBinding); err == nil {
		t.Fatal("cluster deploy Operation without an Ansible executable digest passed integrity validation")
	}
	if _, err := operation.NewStore(fixture.workspace).Read(result.Operation.Operation.OperationID); err != nil {
		t.Fatalf("read durable cluster operation: %v", err)
	}
	if got := len(result.Operation.Journal.Entries); got != 11 {
		t.Fatalf("cluster deploy journal entries = %d, want claim + pre + two durable workflow steps + terminal", got)
	}
	var pre, post *operation.ObservationRecorded
	for _, entry := range result.Operation.Journal.Entries {
		observation, ok := entry.Payload.(operation.ObservationRecorded)
		if !ok {
			continue
		}
		switch observation.Phase {
		case "PRE_EXECUTION":
			value := observation
			pre = &value
		case "POST_EXECUTION":
			value := observation
			post = &value
		}
	}
	if pre == nil || pre.Target.Name != "cluster" || pre.Target.Health != "MISSING" || pre.Target.VagrantState != "not_created" || pre.Target.KubernetesState != "missing" {
		t.Fatalf("cluster deploy pre-execution observation fabricated or omitted the empty topology: %#v", pre)
	}
	if post == nil || post.Target.Name != "cluster" || post.Target.Health != "RUNNING_HEALTHY" || post.Target.VagrantState != "running" || post.Target.KubernetesState != "ready" {
		t.Fatalf("cluster deploy post-execution observation = %#v", post)
	}
	state, err := readManagedStateForTest(fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if state.Status != "ACTIVE" || len(state.Machines) != 3 {
		t.Fatalf("managed state after deploy = %#v", state)
	}
	for node, uuid := range state.Machines {
		if node == "" || uuid == "" {
			t.Fatalf("managed state contains empty identity: %#v", state.Machines)
		}
	}
}

func TestEnvironmentClusterDeployApplyAcceptsHealthyNewIdentitiesBeforeManagedStateBinding(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionClusterDeploy, nil)
	empty := environmentEmptyList(fixture.workspace)
	provisioned := environmentHealthyList(fixture.workspace, 3)
	for index := range provisioned.Machines {
		// A real deploy observes the new Vagrant/libvirt/Kubernetes identities
		// before finalizeEnvironmentState can bind their UUIDs. The VM-level
		// projection is therefore conservatively inconsistent even though the
		// complete expected topology is running and Ready.
		provisioned.Machines[index].Managed = false
		provisioned.Machines[index].Health = "INCONSISTENT"
	}
	fixture.service.observe = sequenceObserver(t, empty, empty, empty, provisioned, provisioned, provisioned)

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-deploy-new-identities", CLIVersion: "0.1.2-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "environment-02" {
		t.Fatalf("cluster deploy operation = %#v", result.Operation)
	}
}

func TestResolveClusterDeployAnsibleExecutablePinsPyenvWorkspaceVersion(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(root, "workspace")
	shim := filepath.Join(root, ".pyenv", "shims", "ansible-playbook")
	versioned := filepath.Join(root, ".pyenv", "versions", "kubespray-venv", "bin", "ansible-playbook")
	for _, directory := range []string{workspace, filepath.Dir(shim), filepath.Dir(versioned)} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, executable := range []string{shim, versioned} {
		if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workspace, ".python-version"), []byte("kubespray-venv\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := resolveClusterDeployAnsibleExecutable(workspace, shim)
	if err != nil || got != versioned {
		t.Fatalf("resolveClusterDeployAnsibleExecutable() = %q, %v; want %q", got, err, versioned)
	}
}

func TestResolveClusterDeployAnsibleExecutableRejectsUnsafePyenvSelection(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(root, "workspace")
	shim := filepath.Join(root, ".pyenv", "shims", "ansible-playbook")
	if err := os.MkdirAll(filepath.Dir(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".pyenv", "versions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside-version")
	if err := os.WriteFile(outside, []byte("kubespray-venv\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workspace, ".python-version")); err != nil {
		t.Fatal(err)
	}

	if _, err := resolveClusterDeployAnsibleExecutable(workspace, shim); err == nil {
		t.Fatal("unsafe symlink .python-version was accepted")
	}
}

func TestEnvironmentClusterDeployRefreshesKubesprayGeneratedKubeconfigDigest(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionClusterDeploy, nil)
	generated := []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: generated-by-kubespray\n")
	fixture.runner.onRun = func(command runner.Command) {
		if err := os.WriteFile(filepath.Join(fixture.workspace, "inventory", "sample", "artifacts", "admin.conf"), generated, 0o600); err != nil {
			t.Fatalf("write generated kubeconfig: %v", err)
		}
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-generated-kubeconfig", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" {
		t.Fatalf("cluster deploy operation = %#v", result.Operation)
	}
	state, err := readManagedStateForTest(fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := state.Files["inventory/sample/artifacts/admin.conf"], digest(generated); got != want {
		t.Fatalf("managed generated kubeconfig digest = %q, want %q", got, want)
	}
	if _, appErr := fixture.service.DiscoverContext(fixture.workspace, fixture.workspace); appErr != nil {
		t.Fatalf("DiscoverContext() after generated kubeconfig refresh = %#v", appErr)
	}
}

func TestClusterDeployPostconditionAcceptsNewIdentitiesBeforeManagedStateBinding(t *testing.T) {
	workspace, _ := managedLifecyclePlanWorkspace(t)
	validation := upmconfig.ParseFile(filepath.Join(workspace, "vagrant", "config.rb"))
	observed := environmentHealthyList(workspace, validation.Config.NodeCount)
	for index := range observed.Machines {
		// A deploy from DESTROYED state has no UUID bindings yet. The VM observer
		// correctly reports that as an identity finding; the deploy postcondition
		// must still prove the newly created expected topology before finalize
		// writes those UUIDs into Managed State.
		observed.Machines[index].Managed = false
		observed.Machines[index].Health = "INCONSISTENT"
	}
	if !allExpectedHealthy(observed, validation.Config) {
		t.Fatal("allExpectedHealthy() rejected a complete newly provisioned expected topology")
	}
	if got := len(provisionedMachines(observed, validation.Config)); got != validation.Config.NodeCount {
		t.Fatalf("provisionedMachines() count = %d, want %d", got, validation.Config.NodeCount)
	}
}

func TestEnvironmentClusterObservationPayloadReflectsObservedTopology(t *testing.T) {
	at := time.Date(2026, 7, 30, 5, 0, 0, 0, time.UTC)
	workspace := t.TempDir()
	emptyDeclared := vm.List{Machines: []vm.Machine{
		{Name: "k8s-1", Expected: true, Managed: true, Health: "UNKNOWN", VagrantState: "not_created", LibvirtState: "unknown", KubernetesState: "unknown", Network: vm.Network{SSHState: "unknown"}, Kubernetes: vm.Kubernetes{State: "unknown"}},
		{Name: "k8s-2", Expected: true, Managed: true, Health: "UNKNOWN", VagrantState: "not_created", LibvirtState: "unknown", KubernetesState: "unknown", Network: vm.Network{SSHState: "unknown"}, Kubernetes: vm.Kubernetes{State: "unknown"}},
	}}
	cases := []struct {
		name string
		list vm.List
		want operation.TargetObservation
	}{
		{
			name: "empty deployment has no fabricated healthy target",
			list: environmentEmptyList(workspace),
			want: operation.TargetObservation{Name: "cluster", Health: "MISSING", VagrantState: "not_created", LibvirtState: "not_created", SSHState: "not-applicable", KubernetesState: "missing"},
		},
		{
			name: "declared destroyed topology is missing",
			list: emptyDeclared,
			want: operation.TargetObservation{Name: "cluster", Health: "MISSING", VagrantState: "not_created", LibvirtState: "not_created", SSHState: "not-applicable", KubernetesState: "missing"},
		},
		{
			name: "healthy topology is healthy",
			list: environmentHealthyList(workspace, 3),
			want: operation.TargetObservation{Name: "cluster", Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready"},
		},
		{
			name: "partial topology is inconsistent",
			list: vm.List{Machines: []vm.Machine{
				{Name: "k8s-1", Expected: true, Managed: true, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", KubernetesState: "ready", Network: vm.Network{SSHState: "reachable"}, Kubernetes: vm.Kubernetes{Present: true, Ready: true, State: "ready"}},
				{Name: "k8s-2", Expected: true, Managed: true, Health: "UNKNOWN", VagrantState: "not_created", LibvirtState: "unknown", KubernetesState: "unknown", Network: vm.Network{SSHState: "unknown"}, Kubernetes: vm.Kubernetes{State: "unknown"}},
			}},
			want: operation.TargetObservation{Name: "cluster", Health: "INCONSISTENT", VagrantState: "mixed", LibvirtState: "mixed", SSHState: "unknown", KubernetesState: "unknown"},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			payload := environmentObservationPayload("PRE_EXECUTION", environmentRuntime{Observed: test.list, Digest: "sha256:" + strings.Repeat("a", 64)}, "cluster", true, at)
			got := payload.Target
			if got.Name != test.want.Name || got.Health != test.want.Health || got.VagrantState != test.want.VagrantState || got.LibvirtState != test.want.LibvirtState || got.SSHState != test.want.SSHState || got.KubernetesState != test.want.KubernetesState {
				t.Fatalf("cluster observation = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestEnvironmentClusterDestroyRequiresKnownAbsentTopology(t *testing.T) {
	config := upmconfig.Config{Prefix: "k8s", NodeCount: 3}
	destroyed := vm.List{Machines: []vm.Machine{
		{
			Name: "k8s-1", Expected: true, Managed: true, Health: "UNKNOWN",
			VagrantState: "not_created", LibvirtState: "unknown", KubernetesState: "unknown",
			Identity: vm.Identity{LibvirtUUID: "11111111-1111-4111-8111-111111111111"},
			Network:  vm.Network{SSHState: "unknown"}, Kubernetes: vm.Kubernetes{State: "unknown"},
			Sources: map[string]string{"libvirtInventory": "absent"},
		},
		{
			Name: "k8s-2", Expected: true, Managed: true, Health: "UNKNOWN",
			VagrantState: "not_created", LibvirtState: "unknown", KubernetesState: "unknown",
			Identity: vm.Identity{LibvirtUUID: "22222222-2222-4222-8222-222222222222"},
			Network:  vm.Network{SSHState: "unknown"}, Kubernetes: vm.Kubernetes{State: "unknown"},
			Sources: map[string]string{"libvirtInventory": "absent"},
		},
		{
			Name: "k8s-3", Expected: true, Managed: true, Health: "UNKNOWN",
			VagrantState: "not_created", LibvirtState: "unknown", KubernetesState: "unknown",
			Identity: vm.Identity{LibvirtUUID: "33333333-3333-4333-8333-333333333333"},
			Network:  vm.Network{SSHState: "unknown"}, Kubernetes: vm.Kubernetes{State: "unknown"},
			Sources: map[string]string{"libvirtInventory": "absent"},
		},
	}}

	if target := environmentClusterObservation(destroyed); target.Health != "MISSING" || target.VagrantState != "not_created" || target.LibvirtState != "not_created" {
		t.Fatalf("destroyed cluster observation = %#v, want proven absent topology", target)
	}
	service := New(&environmentApplyRunner{})
	complete, message := service.environmentStepPostcondition(
		upmplan.Plan{Action: upmplan.ActionClusterDestroy},
		operation.Operation{},
		operation.WorkflowStep{StepCode: operation.StepCodeClusterDestroy},
		environmentRuntime{Config: config, Observed: destroyed},
	)
	if !complete || message != "" {
		t.Fatalf("destroyed cluster postcondition = %t, %q; want complete", complete, message)
	}

	incomplete := destroyed
	incomplete.Machines = append([]vm.Machine(nil), destroyed.Machines...)
	incomplete.Machines[2].Sources = map[string]string{"libvirtInventory": "unavailable"}
	if target := environmentClusterObservation(incomplete); target.Health != "INCONSISTENT" {
		t.Fatalf("unproven destroyed cluster observation = %#v, want inconsistent", target)
	}
	complete, message = service.environmentStepPostcondition(
		upmplan.Plan{Action: upmplan.ActionClusterDestroy},
		operation.Operation{},
		operation.WorkflowStep{StepCode: operation.StepCodeClusterDestroy},
		environmentRuntime{Config: config, Observed: incomplete},
	)
	if complete || message == "" {
		t.Fatalf("unproven destroy postcondition = %t, %q; want incomplete", complete, message)
	}
}

// The public Application Service must give an administrator one safe recovery
// path when a failed cluster.deploy has created the fixed Vagrant/libvirt
// topology but could not yet atomically publish its Managed State UUIDs.  The
// only permitted mutation remains the immutable cluster.destroy workflow.
func TestApplyPlanClusterDestroyCleansFixedFailedDeployResidual(t *testing.T) {
	fixture := newFailedDeployResidualDestroyFixture(t)

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-destroy-failed-deploy-residual", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "environment-02" {
		t.Fatalf("recovery destroy operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 1 || !sameArgs(fixture.runner.calls[0].Args, []string{"destroy", "-f"}) {
		t.Fatalf("recovery destroy mutation calls = %#v", fixture.runner.calls)
	}
	state, err := readManagedStateForTest(fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if state.Status != "DESTROYED" || len(state.Machines) != 0 {
		t.Fatalf("managed state after residual cleanup = %#v", state)
	}
}

func TestApplyPlanClusterDestroyCleansFixedFailedDeployResidualWithReachableKubernetes(t *testing.T) {
	fixture := newFailedDeployResidualDestroyFixture(t, makeFailedDeployResidualKubernetesReachable)

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-destroy-failed-deploy-residual-ready", CLIVersion: "0.1.2-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "environment-02" {
		t.Fatalf("recovery destroy operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 1 || !sameArgs(fixture.runner.calls[0].Args, []string{"destroy", "-f"}) {
		t.Fatalf("recovery destroy mutation calls = %#v", fixture.runner.calls)
	}
}

func TestPreflightPlanAllowsFixedFailedDeployResidualCleanup(t *testing.T) {
	fixture := newFailedDeployResidualDestroyFixture(t)
	preflight, appErr := fixture.service.PreflightPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID, fixedClock(fixture.now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("PreflightPlan() error = %#v", appErr)
	}
	if preflight.PreflightStatus != "PASSED" || preflight.ApplyDecision != "READY" || !preflight.ExecutionAvailable {
		t.Fatalf("residual cleanup preflight = %#v", preflight)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("preflight invoked mutation calls: %#v", fixture.runner.calls)
	}
}

func TestPreflightPlanAllowsTimedOutKubernetesObservationForFixedFailedDeployResidualCleanup(t *testing.T) {
	fixture := newFailedDeployResidualDestroyFixture(t, func(list *vm.List) {
		list.Findings = []vm.Finding{{
			Code:     "KUBERNETES_API_TIMEOUT",
			Severity: "warning",
			Source:   "kubernetes",
			Message:  "fixed read-only Kubernetes Node observation exceeded its bounded timeout",
		}}
	})
	preflight, appErr := fixture.service.PreflightPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID, fixedClock(fixture.now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("PreflightPlan() error = %#v", appErr)
	}
	if preflight.PreflightStatus != "PASSED" || preflight.ApplyDecision != "READY" || !preflight.ExecutionAvailable {
		t.Fatalf("timed-out Kubernetes residual cleanup preflight = %#v", preflight)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("preflight invoked mutation calls: %#v", fixture.runner.calls)
	}
}

func TestApplyPlanClusterDestroyRefusesUnsafeFailedDeployResidual(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*vm.List)
	}{
		{
			name: "Vagrant and libvirt identity witnesses differ",
			mutate: func(list *vm.List) {
				list.Machines[1].Identity.InventoryLibvirtUUID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
			},
		},
		{
			name: "unexpected live resource finding",
			mutate: func(list *vm.List) {
				list.Findings = append(list.Findings, vm.Finding{Code: "UNEXPECTED_LIBVIRT_DOMAIN", Severity: "warning", Source: "libvirt", Resource: "manual_k8s-7", Message: "outside the fixed topology"})
			},
		},
		{
			name: "reachable Kubernetes UID differs",
			mutate: func(list *vm.List) {
				makeFailedDeployResidualKubernetesReachable(list)
				list.Machines[1].Kubernetes.UID = "different-node-uid"
			},
		},
		{
			name: "reachable Kubernetes identity evidence is incomplete",
			mutate: func(list *vm.List) {
				makeFailedDeployResidualKubernetesReachable(list)
				list.Machines[0].Findings = list.Machines[0].Findings[:len(list.Machines[0].Findings)-1]
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newFailedDeployResidualDestroyFixture(t, test.mutate)
			_, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
				ApplyRequest{RequestID: "req-refuse-unsafe-residual", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
			if appErr == nil || appErr.Code != "UPMCTL_ENVIRONMENT_OBSERVATION_UNSAFE" {
				t.Fatalf("ApplyPlan() error = %#v, want unsafe observation rejection", appErr)
			}
			if len(fixture.runner.calls) != 0 {
				t.Fatalf("unsafe residual invoked mutation calls: %#v", fixture.runner.calls)
			}
		})
	}
}

func TestEnvironmentNodeAddApplyRunsFixedVagrantAndKubesprayWorkflow(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "environment-05" {
		t.Fatalf("node add operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 4 {
		t.Fatalf("node add mutation call count = %d, want 4", len(fixture.runner.calls))
	}
	want := [][]string{
		{"up", "k8s-4", "--provider=libvirt", "--no-provision"},
		{"provision", "k8s-4", "--provision-with", "upmctl-rocky-network,upmctl-safe-storage-vg,upmctl-disable-swap,upmctl-disable-firewalld,upmctl-set-rtc-utc,upmctl-set-timezone"},
	}
	canonicalWorkspace, err := filepath.EvalSymlinks(fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want,
		[]string{"playbooks/facts.yml", "-i", filepath.Join(canonicalWorkspace, "inventory", "sample", "vagrant_ansible_inventory"), "-b"},
		[]string{"scale.yml", "-i", filepath.Join(canonicalWorkspace, "inventory", "sample", "vagrant_ansible_inventory"), "-b"},
	)
	for index, args := range want {
		if !sameArgs(fixture.runner.calls[index].Args, args) {
			t.Fatalf("node add call %d = %#v, want %#v", index+1, fixture.runner.calls[index].Args, args)
		}
	}
	baselineProven := false
	for _, entry := range result.Operation.Journal.Entries {
		if observed, ok := entry.Payload.(operation.ObservationRecorded); ok && observed.Target.GuestBaseline != nil && observed.Target.GuestBaseline.Complete {
			baselineProven = observed.Target.GuestBaseline.TimeZone == observed.Target.GuestBaseline.ExpectedTimeZone && observed.Target.GuestBaseline.LocalRTC == "no" && observed.Target.GuestBaseline.VolumeGroupReady
		}
	}
	if !baselineProven {
		t.Fatal("successful node.add journal omitted complete Guest Baseline evidence")
	}
	state, err := readManagedStateForTest(fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Machines) != 4 || state.Machines["k8s-4"] == "" {
		t.Fatalf("managed state after node add = %#v", state.Machines)
	}
	if got := strings.TrimSpace(readConfigForTest(t, fixture.workspace)); !strings.Contains(got, "$num_instances = 4") {
		t.Fatalf("node add config was not atomically advanced: %s", got)
	}
}

func TestEnvironmentNodeAddStopsBeforeKubesprayWhenGuestBaselineIsIncomplete(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	fixture.service.postconditionTimeout = 0
	fixture.service.environmentGuestBaseline = func(context.Context, string, string, string, getenvironment.GuestBaselineExpectation, getenvironment.Environment) (getenvironment.GuestBaselineState, error) {
		return getenvironment.GuestBaselineState{
			TimeZone:          "UTC",
			LocalRTC:          "yes",
			NTP:               true,
			NTPSynchronized:   true,
			ChronydActive:     true,
			ChronydEnabled:    true,
			SwapDisabled:      true,
			FirewalldInactive: true,
			Findings: []string{
				"GUEST_BASELINE_TIMEZONE_MISMATCH",
				"GUEST_BASELINE_LOCAL_RTC_INVALID",
				"GUEST_BASELINE_VOLUME_MISSING",
			},
		}, nil
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add-baseline-failed", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.LastCompletedStep != "environment-01" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_GUEST_BASELINE_FAILED" {
		t.Fatalf("node add baseline failure operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 2 {
		t.Fatalf("baseline failure continued into Kubespray: %#v", fixture.runner.calls)
	}
	for _, command := range fixture.runner.calls {
		if strings.Contains(strings.Join(command.Args, " "), "facts.yml") || strings.Contains(strings.Join(command.Args, " "), "scale.yml") {
			t.Fatalf("baseline failure invoked Kubespray: %#v", fixture.runner.calls)
		}
	}
	var baseline *operation.GuestBaselineObservation
	for _, entry := range result.Operation.Journal.Entries {
		if observed, ok := entry.Payload.(operation.ObservationRecorded); ok && observed.Target.GuestBaseline != nil {
			baseline = observed.Target.GuestBaseline
		}
	}
	if baseline == nil || baseline.Complete || baseline.TimeZone != "UTC" || baseline.LocalRTC != "yes" || len(baseline.Findings) != 3 {
		t.Fatalf("durable Guest Baseline evidence = %#v", baseline)
	}
}

func TestEnvironmentNodeAddGuestBaselineProbeUsesTotalDeadline(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	fixture.service.postconditionTimeout = 10 * time.Minute
	probeHadDeadline := false
	fixture.service.environmentGuestBaseline = func(ctx context.Context, _, _, _ string, expectation getenvironment.GuestBaselineExpectation, _ getenvironment.Environment) (getenvironment.GuestBaselineState, error) {
		_, probeHadDeadline = ctx.Deadline()
		return getenvironment.GuestBaselineState{
			Complete: true, TimeZone: expectation.TimeZone, LocalRTC: "no", NTP: true, NTPSynchronized: true,
			ChronydActive: true, ChronydEnabled: true, SwapDisabled: true, FirewalldInactive: true,
			VolumeGroupReady: true, ObservedVolumeGroups: []string{expectation.VolumeGroup},
		}, nil
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add-baseline-deadline", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil || result.Operation.Status != "SUCCEEDED" {
		t.Fatalf("ApplyPlan() = %#v, %#v", result, appErr)
	}
	if !probeHadDeadline {
		t.Fatal("Guest Baseline probe did not inherit the fixed total deadline")
	}
}

func TestEnvironmentNodeAddCancellationDoesNotPublishManagedState(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	applyContext, cancel := context.WithCancel(context.Background())
	fixture.runner.onRun = func(runner.Command) {
		if len(fixture.runner.calls) == 1 {
			cancel()
		}
	}

	result, appErr := fixture.service.ApplyPlan(applyContext, fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add-cancel-before-publication", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status == "SUCCEEDED" {
		t.Fatalf("canceled ApplyPlan() operation = %#v", result.Operation)
	}
	state, err := readManagedStateForTest(fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Machines) != 3 || state.Machines["k8s-4"] != "" {
		t.Fatalf("canceled ApplyPlan() published Managed State = %#v", state.Machines)
	}
}

func TestEnvironmentNodeAddClassifiesIndeterminateGuestBaselineAsPartial(t *testing.T) {
	tests := []struct {
		name        string
		result      runner.Result
		err         error
		wantOutcome string
	}{
		{name: "nonzero exit", result: runner.Result{Started: true, ExitCode: 17}, err: errors.New("exit status 17"), wantOutcome: "EXITED"},
		{name: "start error", result: runner.Result{Started: false, ExitCode: -1}, err: errors.New("exec format error"), wantOutcome: "START_ERROR"},
		{name: "timeout", result: runner.Result{Started: true, ExitCode: -1}, err: context.DeadlineExceeded, wantOutcome: "TIMED_OUT"},
		{name: "signaled", result: runner.Result{Started: true, ExitCode: -1}, err: context.Canceled, wantOutcome: "SIGNALED"},
		{name: "unknown", result: runner.Result{Started: false, ExitCode: -1}, wantOutcome: "UNKNOWN"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
			fixture.runner.failAt = 2
			fixture.runner.failRes = test.result
			fixture.runner.failErr = test.err

			result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
				ApplyRequest{RequestID: "req-environment-node-add-baseline-" + test.name, CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
			if appErr != nil {
				t.Fatalf("ApplyPlan() error = %#v", appErr)
			}
			if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.LastCompletedStep != "environment-01" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_GUEST_BASELINE_FAILED" {
				t.Fatalf("indeterminate Guest Baseline operation = %#v", result.Operation)
			}
			if len(fixture.runner.calls) != 2 {
				t.Fatalf("indeterminate Guest Baseline continued into Kubespray: %#v", fixture.runner.calls)
			}
			var receipt *operation.CommandCompleted
			for _, entry := range result.Operation.Journal.Entries {
				if value, ok := entry.Payload.(operation.CommandCompleted); ok && value.StepID == "environment-02" {
					copy := value
					receipt = &copy
				}
			}
			if receipt == nil || receipt.Outcome != test.wantOutcome {
				t.Fatalf("Guest Baseline receipt = %#v, want outcome %s", receipt, test.wantOutcome)
			}
		})
	}
}

func TestEnvironmentNodeAddGuestBaselineLeaseLossAfterReceiptIsPartial(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	var tamperErr error
	fixture.runner.onRun = func(runner.Command) {
		if len(fixture.runner.calls) != 2 || tamperErr != nil {
			return
		}
		path := filepath.Join(fixture.workspace, ".upmctl", "locks", fixture.plan.EnvironmentID, "fencing", "00000000000000000001.token")
		tamperErr = os.Chmod(path, 0o644)
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add-baseline-lease-loss", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if tamperErr != nil {
		t.Fatalf("tamper fencing token: %v", tamperErr)
	}
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.LastCompletedStep != "environment-01" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_LEASE_LOST" {
		t.Fatalf("Guest Baseline lease-loss operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 2 {
		t.Fatalf("Guest Baseline lease loss continued into Kubespray: %#v", fixture.runner.calls)
	}
}

func TestEnvironmentNodeAddGuestBaselineObservationFailureAfterReceiptIsPartial(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	baselineReceiptRecorded := false
	fixture.runner.onRun = func(runner.Command) {
		baselineReceiptRecorded = len(fixture.runner.calls) == 2
	}
	observe := fixture.service.observe
	fixture.service.observe = func(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config) (vm.List, error) {
		if baselineReceiptRecorded {
			baselineReceiptRecorded = false
			return vm.List{}, errors.New("injected Guest Baseline post-observation failure")
		}
		return observe(ctx, deployment, config)
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add-baseline-observation-failure", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.LastCompletedStep != "environment-01" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_POSTCONDITION_UNKNOWN" {
		t.Fatalf("Guest Baseline observation-failure operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 2 {
		t.Fatalf("Guest Baseline observation failure continued into Kubespray: %#v", fixture.runner.calls)
	}
}

func TestEnvironmentNodeAddGuestBaselineLoopLeaseLossIsPartial(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	addVMFinished := false
	fixture.runner.onRun = func(runner.Command) {
		addVMFinished = len(fixture.runner.calls) == 1
	}
	observe := fixture.service.observe
	var tamperErr error
	fixture.service.observe = func(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config) (vm.List, error) {
		value, err := observe(ctx, deployment, config)
		if addVMFinished && tamperErr == nil {
			path := filepath.Join(fixture.workspace, ".upmctl", "locks", fixture.plan.EnvironmentID, "fencing", "00000000000000000001.token")
			tamperErr = os.Chmod(path, 0o644)
			addVMFinished = false
		}
		return value, err
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add-baseline-loop-lease-loss", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if tamperErr != nil {
		t.Fatalf("tamper fencing token: %v", tamperErr)
	}
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.LastCompletedStep != "environment-01" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_LEASE_LOST" {
		t.Fatalf("Guest Baseline loop lease-loss operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 1 {
		t.Fatalf("Guest Baseline loop lease loss ran another command: %#v", fixture.runner.calls)
	}
}

func TestEnvironmentNodeAddGuestBaselineLoopObservationFailureIsPartial(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	observe := fixture.service.observe
	fixture.service.observe = func(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config) (vm.List, error) {
		operationRoot := filepath.Join(fixture.workspace, ".upmctl", "operations")
		if _, statErr := os.Stat(operationRoot); statErr == nil {
			if operationTreeHasCompletedStep(t, fixture.workspace, "environment-01") {
				return vm.List{}, errors.New("injected Guest Baseline loop observation failure")
			}
		}
		return observe(ctx, deployment, config)
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add-baseline-loop-observation-failure", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.LastCompletedStep != "environment-01" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_OBSERVATION_FAILED" {
		t.Fatalf("Guest Baseline loop observation-failure operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 1 {
		t.Fatalf("Guest Baseline loop observation failure ran another command: %#v", fixture.runner.calls)
	}
}

func TestEnvironmentNodeAddGuestBaselinePreCommandLeaseLossIsPartial(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	observe := fixture.service.observe
	var tamperErr error
	fixture.service.observe = func(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config) (vm.List, error) {
		value, err := observe(ctx, deployment, config)
		operationRoot := filepath.Join(fixture.workspace, ".upmctl", "operations")
		if _, statErr := os.Stat(operationRoot); tamperErr == nil && statErr == nil {
			if operationTreeHasCompletedStep(t, fixture.workspace, "environment-01") {
				path := filepath.Join(fixture.workspace, ".upmctl", "locks", fixture.plan.EnvironmentID, "fencing", "00000000000000000001.token")
				tamperErr = os.Chmod(path, 0o644)
			}
		}
		return value, err
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add-baseline-pre-command-lease-loss", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if tamperErr != nil {
		t.Fatalf("tamper fencing token: %v", tamperErr)
	}
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.LastCompletedStep != "environment-01" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_LEASE_LOST" {
		t.Fatalf("Guest Baseline pre-command lease-loss operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 1 {
		t.Fatalf("Guest Baseline pre-command lease loss ran Guest Baseline: %#v", fixture.runner.calls)
	}
	stepRunning := false
	for _, entry := range result.Operation.Journal.Entries {
		if running, ok := entry.Payload.(operation.StepRunning); ok && running.StepID == "environment-02" {
			stepRunning = true
		}
		if receipt, ok := entry.Payload.(operation.CommandCompleted); ok && receipt.StepID == "environment-02" {
			t.Fatalf("Guest Baseline command receipt exists although command was not run: %#v", receipt)
		}
	}
	if !stepRunning {
		t.Fatal("Guest Baseline pre-command lease loss did not preserve STEP_RUNNING evidence")
	}
}

func operationTreeHasCompletedStep(t *testing.T, workspace, stepID string) bool {
	t.Helper()
	root := filepath.Join(workspace, ".upmctl", "operations")
	found := false
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if found || !entry.Type().IsRegular() {
			return nil
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var document struct {
			Kind    string `json:"kind"`
			Payload struct {
				Type   string `json:"type"`
				StepID string `json:"stepId"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(contents, &document); err != nil {
			return err
		}
		found = document.Kind == operation.KindJournalEntry && document.Payload.Type == operation.PayloadStepCompleted && document.Payload.StepID == stepID
		return nil
	}); err != nil {
		t.Fatalf("read Operation journal: %v", err)
	}
	return found
}

func TestEnvironmentNodeAddStopsBeforeGuestMutationWhenStoragePreconditionIsUnsafe(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	fixture.service.environmentStoragePrecondition = func(_ context.Context, _, _, _ string, expectation getenvironment.GuestBaselineExpectation, _ getenvironment.Environment) (getenvironment.StoragePreconditionState, error) {
		return getenvironment.StoragePreconditionState{
			ExpectedCount: expectation.DataDiskCount, ExpectedSizeBytes: int64(expectation.DataDiskSizeGiB) * 1024 * 1024 * 1024,
			ExpectedVolumeGroup: expectation.VolumeGroup, MatchedStableIDCount: expectation.DataDiskCount,
			Devices:  []getenvironment.StorageDeviceObservation{{StableID: "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-0", Device: "/dev/sda", SizeBytes: 214748364800, Mounted: true}},
			Findings: []string{"STORAGE_PRECONDITION_DEVICE_MOUNTED"},
		}, nil
	}
	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-node-add-storage-unsafe", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "PARTIAL" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_STORAGE_PRECONDITION_FAILED" || result.Operation.LastCompletedStep != "environment-01" {
		t.Fatalf("unsafe storage operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 1 || !sameArgs(fixture.runner.calls[0].Args, []string{"up", "k8s-4", "--provider=libvirt", "--no-provision"}) {
		t.Fatalf("unsafe storage reached Guest Baseline or Kubespray mutation: %#v", fixture.runner.calls)
	}
	var durable *operation.StoragePreconditionObservation
	for _, entry := range result.Operation.Journal.Entries {
		if observed, ok := entry.Payload.(operation.ObservationRecorded); ok && observed.Phase == "STORAGE_PRECONDITION" {
			durable = observed.Target.StoragePrecondition
		}
	}
	if durable == nil || durable.Complete || len(durable.Findings) != 1 || durable.Findings[0] != "STORAGE_PRECONDITION_DEVICE_MOUNTED" {
		t.Fatalf("durable storage precondition = %#v", durable)
	}
}

func TestHistoricalFourStepNodeAddPlanIsReadableButCannotPassPreflight(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	legacy := fixture.plan
	legacy.Steps = append(append([]upmplan.Step(nil), legacy.Steps[:1]...), legacy.Steps[2:]...)
	legacy.RiskLevel = "R2"
	for index := range legacy.Steps {
		legacy.Steps[index].ID = fmt.Sprintf("node.add-%02d", index+1)
	}
	var err error
	legacy.PlanDigest, err = legacy.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	legacy.PlanID, err = legacy.ExpectedID()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(fixture.workspace, ".upmctl", "plans", legacy.PlanID+".json")
	if err := os.WriteFile(planPath, append(encoded, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	inspection, appErr := fixture.service.GetPlan(fixture.workspace, fixture.workspace, legacy.PlanID, fixture.now.Add(time.Minute))
	if appErr != nil || inspection.Plan.PlanID != legacy.PlanID {
		t.Fatalf("GetPlan(legacy) = %#v, %#v", inspection, appErr)
	}
	validation, appErr := fixture.service.ValidatePlan(fixture.workspace, fixture.workspace, legacy.PlanID, fixture.now.Add(time.Minute))
	if appErr != nil || !containsString(validation.Blockers, "UPMCTL_PLAN_CONTRACT_STALE") {
		t.Fatalf("ValidatePlan(legacy) = %#v, %#v", validation, appErr)
	}
	preflight, appErr := fixture.service.PreflightPlan(context.Background(), fixture.workspace, fixture.workspace, legacy.PlanID, fixedClock(fixture.now.Add(time.Minute)))
	if appErr != nil || preflight.PreflightStatus != "BLOCKED" || preflight.ApplyDecision != "BLOCKED" || !containsString(preflight.Blockers, "UPMCTL_PLAN_CONTRACT_STALE") {
		t.Fatalf("PreflightPlan(legacy) = %#v, %#v", preflight, appErr)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("historical Plan inspection invoked mutation: %#v", fixture.runner.calls)
	}
}

func TestGuestBaselineObservationPollsWithoutReplayingProvision(t *testing.T) {
	service := New(&environmentApplyRunner{})
	now := time.Date(2026, 8, 21, 9, 0, 0, 0, time.UTC)
	service.postconditionNow = func() time.Time { return now }
	service.postconditionWait = func(_ context.Context, duration time.Duration) error {
		now = now.Add(duration)
		return nil
	}
	service.postconditionTimeout = 10 * time.Second
	service.postconditionInterval = time.Second
	calls := 0
	service.environmentGuestBaseline = func(_ context.Context, _, _, _ string, expectation getenvironment.GuestBaselineExpectation, _ getenvironment.Environment) (getenvironment.GuestBaselineState, error) {
		calls++
		state := getenvironment.GuestBaselineState{
			TimeZone: expectation.TimeZone, LocalRTC: "no", NTP: true, ChronydActive: true, ChronydEnabled: true,
			SwapDisabled: true, FirewalldInactive: true, VolumeGroupReady: true,
		}
		if calls > 1 {
			state.NTPSynchronized = true
			state.Complete = true
		}
		if !state.Complete {
			state.Findings = []string{"GUEST_BASELINE_NTP_UNSYNCHRONIZED"}
		}
		return state, nil
	}
	runtime := environmentRuntime{
		Deployment:  upmcontext.Deployment{Workspace: t.TempDir()},
		Declarative: environmentconfig.EnvironmentConfig{Spec: environmentconfig.Spec{Virtualization: environmentconfig.Virtualization{TimeZone: "Asia/Shanghai"}}},
	}
	baseline, err := service.waitForEnvironmentGuestBaseline(context.Background(), runtime, "k8s-4", nil)
	if err != nil || baseline == nil || !baseline.Complete || calls != 2 {
		t.Fatalf("waitForEnvironmentGuestBaseline() = %#v, %v, calls=%d", baseline, err, calls)
	}
}

func TestBindAddedInventoryMigratesManagedRuntimePathsForNonRootOperator(t *testing.T) {
	workspace := t.TempDir()
	runtimeRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(runtimeRoot, "home", "upmops")
	vagrantHome := filepath.Join(home, ".vagrant.d")
	if err := os.MkdirAll(vagrantHome, 0o700); err != nil {
		t.Fatal(err)
	}
	contents := `# Generated by Vagrant
k8s-1 ansible_host=192.0.2.11 ansible_port=22 ansible_user='vagrant' ansible_ssh_private_key_file='/root/.vagrant.d/insecure_private_keys/vagrant.key.ed25519' ip=192.168.200.101 download_cache_dir=/root/.cache/kubespray ansible_ssh_private_key_file=/root/.vagrant.d/insecure_private_key
k8s-2 ansible_host=192.0.2.12 ansible_port=22 ansible_user='vagrant' ansible_ssh_private_key_file='/root/.vagrant.d/insecure_private_keys/vagrant.key.ed25519' ip=192.168.200.102 download_cache_dir=/root/.cache/kubespray ansible_ssh_private_key_file=/root/.vagrant.d/insecure_private_key
k8s-3 ansible_host=192.0.2.13 ansible_port=22 ansible_user='vagrant' ansible_ssh_private_key_file='/root/.vagrant.d/insecure_private_keys/vagrant.key.ed25519' ip=192.168.200.103 download_cache_dir=/root/.cache/kubespray ansible_ssh_private_key_file=/root/.vagrant.d/insecure_private_key

[etcd]
k8s-[1:1]
[kube_control_plane]
k8s-[1:1]
[kube_node]
k8s-[1:3]
[k8s_cluster:children]
kube_control_plane
kube_node
`
	path := filepath.Join(workspace, filepath.FromSlash(inventory.PreferredRelativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := inventory.Load(workspace, []string{"k8s-1", "k8s-2", "k8s-3"})
	if err != nil {
		t.Fatal(err)
	}

	service := New(&environmentApplyRunner{})
	mutationEnvironment := vmstart.Environment{"HOME=" + home, "VAGRANT_HOME=" + vagrantHome}
	candidate := upmplan.Plan{
		Action: upmplan.ActionNodeAdd,
		Target: upmplan.Target{Kind: "Node", Name: "k8s-4"},
		Basis:  upmplan.Basis{InventoryDigest: before.SemanticDigest},
	}
	previous := upmconfig.Config{Prefix: "k8s", NodeCount: 3, Network: upmconfig.Network{Mode: "nat", SubnetSplit4: 100}}
	machine := vm.Machine{Name: "k8s-4", Index: 4, Network: vm.Network{SSHHost: "192.0.2.44", SSHPort: 2222}}
	if err := service.bindAddedInventory(upmcontext.Deployment{Workspace: workspace}, candidate, previous, machine, mutationEnvironment); err != nil {
		t.Fatal(err)
	}

	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(updated)
	if strings.Contains(text, "/root/.vagrant.d") || strings.Contains(text, "download_cache_dir=/root/.cache/kubespray") {
		t.Fatalf("node.add retained root-owned runtime paths:\n%s", text)
	}
	if got := strings.Count(text, filepath.Join(vagrantHome, "insecure_private_keys", "vagrant.key.ed25519")); got != 4 {
		t.Fatalf("ed25519 key path count = %d, want 4:\n%s", got, text)
	}
	if got := strings.Count(text, "ansible_ssh_private_key_file="+filepath.Join(vagrantHome, "insecure_private_key")); got != 4 {
		t.Fatalf("legacy key path count = %d, want 4:\n%s", got, text)
	}
	if got := strings.Count(text, "download_cache_dir="+filepath.Join(home, ".cache", "kubespray")); got != 4 {
		t.Fatalf("cache path count = %d, want 4:\n%s", got, text)
	}
	if !strings.Contains(text, "k8s-4 ansible_host=192.0.2.44 ansible_port=2222") || !strings.Contains(text, "ip=192.168.200.104") {
		t.Fatalf("added host endpoint or internal IP is missing:\n%s", text)
	}
}

func TestEnvironmentOperationWorkflowPreservesPlanVerifyStep(t *testing.T) {
	for _, action := range []string{upmplan.ActionClusterDeploy, upmplan.ActionNodeAdd} {
		t.Run(action, func(t *testing.T) {
			fixture := newEnvironmentApplyFixture(t, action, nil)
			workflow, err := environmentOperationWorkflow(fixture.plan)
			if err != nil {
				t.Fatalf("environmentOperationWorkflow() error = %v", err)
			}
			if got, want := len(workflow), len(fixture.plan.Steps); got != want {
				t.Fatalf("workflow length = %d, want one durable Operation step for every Plan step (%d)", got, want)
			}
			last := workflow[len(workflow)-1]
			if last.StepCode != "ENVIRONMENT_VERIFY" || last.CommandKind != "UPMCTL_ENVIRONMENT_VERIFY" {
				t.Fatalf("last workflow step = %#v, want durable environment verification step", last)
			}
		})
	}
}

func TestEnvironmentVerificationRequiresClusterHealthEvidence(t *testing.T) {
	workspace := t.TempDir()
	config := upmconfig.Config{Prefix: "k8s", NodeCount: 3}
	runtime := environmentRuntime{Deployment: upmcontext.Deployment{Workspace: workspace}, Config: config, Observed: environmentHealthyList(workspace, config.NodeCount)}
	intent := operation.Operation{Action: operation.ActionClusterDeploy}
	step := operation.WorkflowStep{StepCode: operation.StepCodeEnvironmentVerify, Resource: "cluster"}
	service := New(&environmentApplyRunner{})
	service.environmentVerify = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.List) postconditionEvidence {
		falseValue := false
		return postconditionEvidence{CNIHealthy: &falseValue, CriticalDaemonSetsHealthy: &falseValue, Complete: false, Codes: []string{"CLUSTER_HEALTH_TEST_FAILED"}}
	}
	service.environmentGuestBaseline = func(_ context.Context, _, _, _ string, expectation getenvironment.GuestBaselineExpectation, _ getenvironment.Environment) (getenvironment.GuestBaselineState, error) {
		groups := []string{}
		if expectation.RequireVolumeGroup {
			groups = append(groups, expectation.VolumeGroup)
		}
		return getenvironment.GuestBaselineState{
			Complete: true, TimeZone: expectation.TimeZone, LocalRTC: "no", NTP: true, NTPSynchronized: true,
			ChronydActive: true, ChronydEnabled: true, SwapDisabled: true, FirewalldInactive: true,
			VolumeGroupReady: true, ObservedVolumeGroups: groups,
		}, nil
	}
	evidence := service.environmentVerificationEvidence(context.Background(), upmplan.Plan{Action: upmplan.ActionClusterDeploy}, intent, step, runtime)
	if evidence.Complete || evidence.CNIHealthy == nil || *evidence.CNIHealthy || evidence.CriticalDaemonSetsHealthy == nil || *evidence.CriticalDaemonSetsHealthy {
		t.Fatalf("environment verification evidence = %#v, want failed CNI/DaemonSet proof", evidence)
	}
	service.environmentVerify = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.List) postconditionEvidence {
		healthy := true
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: true}
	}
	evidence = service.environmentVerificationEvidence(context.Background(), upmplan.Plan{Action: upmplan.ActionClusterDeploy}, intent, step, runtime)
	if !evidence.Complete || evidence.CNIHealthy == nil || !*evidence.CNIHealthy || evidence.CriticalDaemonSetsHealthy == nil || !*evidence.CriticalDaemonSetsHealthy {
		t.Fatalf("environment verification evidence = %#v, want complete CNI/DaemonSet proof", evidence)
	}
}

func TestEnvironmentNodeRemoveRequiresKubernetesNodeAbsenceBeforeDestroy(t *testing.T) {
	workspace := t.TempDir()
	observed := environmentHealthyList(workspace, 4)
	step := operation.WorkflowStep{StepCode: operation.StepCodeNodeRemoveKubespray, Resource: "k8s-4"}
	intent := operation.Operation{Action: operation.ActionNodeRemove}
	destroyStep := operation.WorkflowStep{StepCode: operation.StepCodeNodeRemoveVM, Resource: "k8s-4"}
	plan := upmplan.Plan{Action: upmplan.ActionNodeRemove}

	if err := New(&environmentApplyRunner{}).environmentStepPrecondition(plan, intent, destroyStep, environmentRuntime{Observed: observed}, 2); err == nil || !strings.Contains(err.Message, "Kubernetes Node") {
		t.Fatalf("node.remove destroy precondition with live Node = %#v; want Kubernetes absence gate", err)
	}

	complete, message := New(&environmentApplyRunner{}).environmentStepPostcondition(
		plan, intent, step, environmentRuntime{Observed: observed},
	)
	if complete || !strings.Contains(message, "Kubernetes Node") {
		t.Fatalf("node.remove postcondition with Node still present = %t, %q; want fail closed", complete, message)
	}

	target := &observed.Machines[3]
	target.Identity.KubernetesNode = ""
	target.Identity.KubernetesNodeUID = ""
	target.Kubernetes = vm.Kubernetes{State: "missing"}
	target.KubernetesState = "missing"
	complete, message = New(&environmentApplyRunner{}).environmentStepPostcondition(
		plan, intent, step, environmentRuntime{Observed: observed},
	)
	if !complete || message != "" {
		t.Fatalf("node.remove postcondition after Node absence = %t, %q; want complete", complete, message)
	}
	if err := New(&environmentApplyRunner{}).environmentStepPrecondition(plan, intent, destroyStep, environmentRuntime{Observed: observed}, 2); err != nil {
		t.Fatalf("node.remove destroy precondition after Node absence = %#v; want allowed", err)
	}

	complete, message = New(&environmentApplyRunner{}).environmentStepPostcondition(
		plan, intent, destroyStep,
		environmentRuntime{Observed: observed},
	)
	if complete || !strings.Contains(message, "VM") {
		t.Fatalf("destroy postcondition with live VM = %t, %q; want fail closed", complete, message)
	}
}

func TestNodeAddRecoveryVMDestroyBoundaryAllowsOptionalRemoveNodeStep(t *testing.T) {
	service := New(&environmentApplyRunner{})
	observed := environmentHealthyList(t.TempDir(), 4)
	step := operation.WorkflowStep{StepCode: operation.StepCodeNodeAddRecoveryVM, Resource: "k8s-4"}
	candidate := upmplan.Plan{Action: upmplan.ActionNodeAddRecovery}
	for _, test := range []struct {
		name      string
		workflow  []operation.WorkflowStep
		completed int
	}{
		{name: "remove node precedes destroy", workflow: []operation.WorkflowStep{{}, {}, {}}, completed: 1},
		{name: "destroy is first mutation", workflow: []operation.WorkflowStep{{}, {}}, completed: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			intent := operation.Operation{Action: operation.ActionNodeAddRecovery, Workflow: test.workflow}
			if err := service.environmentStepPrecondition(candidate, intent, step, environmentRuntime{Observed: observed}, test.completed); err != nil {
				t.Fatalf("recovery VM precondition = %#v, want allowed boundary", err)
			}
		})
	}
}

func TestNodeAddRecoveryReusesFullDisruptionAdmission(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	runner := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	service := New(runner)
	service.kubectlExecutable = kubectlExecutable
	observed := environmentHealthyList(workspace, 3)
	target := &observed.Machines[2]
	target.Identity.KubernetesNodeUID = "node-uid-3"
	target.Kubernetes.UID = "node-uid-3"
	runtime := environmentRuntime{Deployment: upmcontext.Deployment{Workspace: workspace, Kubeconfig: kubeconfig}, Observed: observed}
	if appErr := service.verifyNodeAddRecoveryDisruption(context.Background(), runtime, "k8s-3"); appErr != nil {
		t.Fatalf("safe recovery disruption = %#v", appErr)
	}

	notReady := lifecycleNodeList()
	readyIndex := strings.LastIndex(notReady, `"status":"True"`)
	if readyIndex < 0 {
		t.Fatal("fixture has no target Ready condition")
	}
	notReady = notReady[:readyIndex] + `"status":"False"` + notReady[readyIndex+len(`"status":"True"`):]
	replaceLifecycleNodePayload(runner, notReady)
	if appErr := service.verifyNodeAddRecoveryDisruption(context.Background(), runtime, "k8s-3"); appErr == nil || appErr.Code != "UPMCTL_RECOVERY_DISRUPTION_UNSAFE" {
		t.Fatalf("unsafe recovery disruption = %#v", appErr)
	}
}

func TestResumeNodeRecoveryPublicationRollsForwardMixedStateWithoutExternalMutation(t *testing.T) {
	workspace, _ := managedLifecyclePlanWorkspace(t)
	canonicalizeEnvironmentFixtureState(t, workspace)
	deployment, err := upmcontext.Discover(workspace, workspace)
	if err != nil {
		t.Fatal(err)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete || validation.Config.NodeCount != 3 {
		t.Fatalf("fixture config = %#v", validation)
	}

	// Recreate the recover-remove publication boundary: config and typed config
	// already describe three nodes, while inventory and Managed State still
	// retain the destroyed tail declaration.
	stateStore := managedenv.NewStore(workspace)
	state, err := stateStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	staleState := cloneManagedState(state)
	staleState.Machines["k8s-4"] = "44444444-4444-4444-8444-444444444444"
	if _, err := stateStore.Replace(state, staleState); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory"), environmentInventory(4), 0o600); err != nil {
		t.Fatal(err)
	}
	expectedNodes := append(lifecycleExpectedNodeNames(validation.Config), "k8s-4")
	inventoryBefore, err := inventory.Load(workspace, expectedNodes)
	if err != nil {
		t.Fatal(err)
	}
	observed := environmentHealthyList(workspace, 3)
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		t.Fatal(err)
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	rootOperationID := "operation-" + strings.Repeat("9", 64)
	candidate, err := upmplan.NewNodeRemoveRecovery(upmplan.EnvironmentMutationInput{
		EnvironmentID: deployment.EnvironmentID, ConfigDigest: validation.Digest, ManagedStateDigest: managedDigest,
		ObservedStateDigest: observedDigest, InventoryDigest: inventoryBefore.SemanticDigest, Observed: observed,
		NodeCount: validation.Config.NodeCount, Prefix: validation.Config.Prefix, Node: "k8s-4", Now: now, TTL: upmplan.DefaultTTL,
	}, rootOperationID)
	if err != nil {
		t.Fatal(err)
	}
	bindTestPlanEnvironmentConfig(t, workspace, &candidate)
	approved := grantTestApproval(t, workspace, candidate, "req-recover-remove-resume-approval")

	run := &environmentApplyRunner{}
	service := New(run)
	service.vagrantExecutable = lifecycleVagrantExecutable(t)
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.observe = func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error) { return observed, nil }
	lease, err := envlock.Acquire(context.Background(), workspace, deployment.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	claimAt := now.Add(3 * time.Minute)
	claim, err := admission.NewPlanClaim(candidate, approved, admission.ActorObservation{
		Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host", Source: "application-service", AuthMethod: "internal-admission",
	}, admission.AdmissionBasis{
		PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved,
		EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch,
		CheckedAt: claimAt.Format(time.RFC3339Nano),
	}, &admission.LockFencing{LockID: lease.LockID, Token: lease.Token}, claimAt)
	if err != nil {
		t.Fatal(err)
	}
	runtime := environmentRuntime{Deployment: deployment, Config: validation.Config, Observed: observed, Digest: observedDigest, Inventory: inventoryBefore}
	intent, err := service.buildEnvironmentOperationIntent(deployment, candidate, approved, claim, runtime,
		ApplyRequest{RequestID: "req-recover-remove-resume", CLIVersion: "0.1.0-test"}, lease, claimAt)
	if err != nil {
		t.Fatal(err)
	}
	opStore := operation.NewStore(workspace)
	if _, err := opStore.Save(intent); err != nil {
		t.Fatal(err)
	}
	if _, _, err := opStore.Append(intent.OperationID, 1, claimAt.Add(time.Second), operation.ClaimRecorded{
		Type: operation.PayloadClaimRecorded, ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt,
	}); err != nil {
		t.Fatal(err)
	}
	preAt := claimAt.Add(2 * time.Second)
	if _, _, err := opStore.Append(intent.OperationID, 1, preAt, environmentObservationPayload("PRE_EXECUTION", runtime, "k8s-4", true, preAt)); err != nil {
		t.Fatal(err)
	}
	step := intent.Workflow[0]
	startedAt := claimAt.Add(3 * time.Second)
	if _, _, err := opStore.Append(intent.OperationID, 1, startedAt, operation.StepRunning{
		Type: operation.PayloadStepRunning, StepID: step.StepID, StepCode: step.StepCode, StartedAt: startedAt.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	exitCode := 0
	if _, _, err := opStore.Append(intent.OperationID, 1, claimAt.Add(4*time.Second), operation.CommandCompleted{
		Type: operation.PayloadCommandCompleted, StepID: step.StepID, Outcome: "EXITED", ExitCode: &exitCode,
		StdoutDigest: digest(nil), StderrDigest: digest(nil), FinishedAt: claimAt.Add(4 * time.Second).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	existing, err := opStore.Inspect(intent.OperationID, claimAt.Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	existing, err = operation.AttachClaim(existing, claim)
	if err != nil || existing.Status != "RUNNING" {
		t.Fatalf("running recovery Operation = %#v, %v", existing, err)
	}

	preparedInventory, err := inventory.PrepareRemoveNode(inventory.RemoveNodeInput{
		Workspace: workspace, ExpectedNodes: expectedNodes, Target: "k8s-4", ExpectedSemanticDigest: inventoryBefore.SemanticDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := prepareEnvironmentNodeCount(deployment, candidate, validation.Config.NodeCount)
	if err != nil {
		t.Fatal(err)
	}
	typed, err := prepareEnvironmentConfigNodeCount(deployment, candidate, validation.Config.NodeCount)
	if err != nil {
		t.Fatal(err)
	}
	nextState := cloneManagedState(staleState)
	delete(nextState.Machines, "k8s-4")
	nextState.Files["vagrant/config.rb"] = legacy.UpdatedDigest
	nextState.Status = "ACTIVE"
	preparedState, err := stateStore.PrepareReplace(staleState, nextState)
	if err != nil {
		t.Fatal(err)
	}
	transactionID := "recovery-publication-" + strings.TrimPrefix(rootOperationID, "operation-")
	publication := noderecovery.Publication{
		TransactionID: transactionID, OperationID: rootOperationID, EnvironmentID: candidate.EnvironmentID,
		Target: "k8s-4", LockID: lease.LockID, FencingToken: lease.Token,
		Artifacts: []noderecovery.ArtifactTransition{
			{Kind: "inventory", Path: preparedInventory.Path, Mode: preparedInventory.Mode, Before: preparedInventory.BeforeBytes, After: preparedInventory.AfterBytes},
			{Kind: "legacy-config", Path: legacy.Path, Mode: legacy.Mode, Before: legacy.Before, After: legacy.After},
			{Kind: "typed-config", Path: typed.File.Path, Mode: typed.File.Mode, Before: typed.File.Before, After: typed.File.After},
			{Kind: "managed-state", Path: preparedState.Path, Mode: preparedState.Mode, Before: preparedState.Before, After: preparedState.After},
		},
	}
	publicationStore := noderecovery.NewPublicationStore(workspace)
	if _, err := publicationStore.Prepare(publication); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after inventory rename but before state.json commit.
	if err := os.WriteFile(preparedInventory.Path, preparedInventory.AfterBytes, preparedInventory.Mode); err != nil {
		t.Fatal(err)
	}
	if beforeResume, err := stateStore.Read(); err != nil || beforeResume.Machines["k8s-4"] == "" {
		t.Fatalf("mixed publication did not preserve Managed State before image: %#v, %v", beforeResume, err)
	}
	if afterInventory, err := inventory.Load(workspace, lifecycleExpectedNodeNames(validation.Config)); err != nil || inventoryContainsNode(afterInventory, "k8s-4") {
		t.Fatalf("mixed publication did not preserve inventory after image: %#v, %v", afterInventory, err)
	}

	clockCalls := 0
	clock := func() time.Time {
		value := claimAt.Add(10*time.Second + time.Duration(clockCalls)*time.Millisecond)
		clockCalls++
		return value
	}
	result, handled, appErr := service.resumeNodeRecoveryPublication(context.Background(), candidate, existing, lease,
		ApplyRequest{RequestID: "req-recover-remove-resume", CLIVersion: "0.1.0-test"}, claimAt, clock)
	if appErr != nil || !handled {
		t.Fatalf("resumeNodeRecoveryPublication() handled=%t error=%#v", handled, appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "environment-02" {
		t.Fatalf("resumed Operation = %#v", result.Operation)
	}
	if len(run.calls) != 0 {
		t.Fatalf("resume invoked Vagrant/Ansible/kubectl mutation: %#v", run.calls)
	}
	finalState, err := stateStore.Read()
	if err != nil || finalState.Machines["k8s-4"] != "" || len(finalState.Machines) != 3 {
		t.Fatalf("final Managed State = %#v, %v", finalState, err)
	}
	finalInventory, err := inventory.Load(workspace, lifecycleExpectedNodeNames(validation.Config))
	if err != nil || inventoryContainsNode(finalInventory, "k8s-4") {
		t.Fatalf("final inventory = %#v, %v", finalInventory, err)
	}
	publicationOutcome, found, err := publicationStore.Resume(transactionID, rootOperationID, candidate.EnvironmentID, "k8s-4", lease.Token)
	if err != nil || !found || !publicationOutcome.Committed || publicationOutcome.ManifestDigest == "" {
		t.Fatalf("committed publication = %#v, found=%t, err=%v", publicationOutcome, found, err)
	}
	var externalReceiptDigest, completedReceiptDigest, journalPublicationDigest string
	for _, entry := range result.Operation.Journal.Entries {
		switch payload := entry.Payload.(type) {
		case operation.CommandCompleted:
			if payload.StepID == "environment-01" {
				externalReceiptDigest = entry.EntryDigest
			}
		case operation.ObservationRecorded:
			if payload.Phase == "POST_EXECUTION" && payload.TopologyPublicationDigest != nil {
				journalPublicationDigest = *payload.TopologyPublicationDigest
			}
		case operation.StepCompleted:
			if payload.StepID == "environment-01" {
				completedReceiptDigest = payload.ReceiptDigest
			}
		}
	}
	if externalReceiptDigest == "" || completedReceiptDigest != externalReceiptDigest {
		t.Fatalf("external command receipt was not preserved: command=%q completed=%q", externalReceiptDigest, completedReceiptDigest)
	}
	if journalPublicationDigest != publicationOutcome.ManifestDigest || journalPublicationDigest == externalReceiptDigest {
		t.Fatalf("publication evidence = %q, outcome=%q, external receipt=%q", journalPublicationDigest, publicationOutcome.ManifestDigest, externalReceiptDigest)
	}
}

func TestEnvironmentApplyClassifiesCommandOutcomesBeforePostcondition(t *testing.T) {
	tests := []struct {
		name       string
		result     runner.Result
		err        error
		wantStatus string
		wantReason string
	}{
		{name: "failed", result: runner.Result{Started: true, ExitCode: 17}, err: errors.New("exit status 17"), wantStatus: "FAILED", wantReason: "ENVIRONMENT_COMMAND_FAILED"},
		{name: "start error", result: runner.Result{Started: false, ExitCode: -1}, err: errors.New("exec format error"), wantStatus: "FAILED", wantReason: "ENVIRONMENT_COMMAND_START_FAILED"},
		{name: "timeout", result: runner.Result{Started: true, ExitCode: -1}, err: context.DeadlineExceeded, wantStatus: "INTERRUPTED", wantReason: "ENVIRONMENT_COMMAND_OUTCOME_UNKNOWN"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newEnvironmentApplyFixture(t, upmplan.ActionClusterDeploy, nil)
			fixture.runner.failAt = 1
			fixture.runner.failRes = test.result
			fixture.runner.failErr = test.err
			result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
				ApplyRequest{RequestID: "req-environment-" + test.name, CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
			if appErr != nil {
				t.Fatalf("ApplyPlan() error = %#v", appErr)
			}
			if result.Operation.Status != test.wantStatus || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != test.wantReason {
				t.Fatalf("terminal = %#v, want status=%s reason=%s", result.Operation.Terminal, test.wantStatus, test.wantReason)
			}
			if len(result.Operation.Journal.Entries) != 6 {
				t.Fatalf("failed environment journal entries = %d, want claim + pre + running + receipt + post + terminal", len(result.Operation.Journal.Entries))
			}
		})
	}
}

func TestEnvironmentApplyFailureReceiptProvidesSafeDiagnosticSummary(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionClusterDeploy, nil)
	fixture.runner.failAt = 1
	fixture.runner.failRes = runner.Result{
		Started:  true,
		ExitCode: 17,
		Stderr:   "Error: unable to connect to libvirt daemon\nKUBECONFIG=/root/secret-admin.conf\npassword=never-persist-this\n",
	}
	fixture.runner.failErr = errors.New("exit status 17")

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-safe-diagnostic", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	var receipt *operation.CommandCompleted
	for _, entry := range result.Operation.Journal.Entries {
		if value, ok := entry.Payload.(operation.CommandCompleted); ok {
			copy := value
			receipt = &copy
			break
		}
	}
	if receipt == nil || receipt.FailureSummary == nil {
		t.Fatalf("failure receipt summary = %#v", receipt)
	}
	if receipt.FailureSummary.Code != "COMMAND_EXIT_NONZERO" || !strings.Contains(receipt.FailureSummary.Message, "unable to connect to libvirt daemon") {
		t.Fatalf("failure summary = %#v", receipt.FailureSummary)
	}
	if strings.Contains(receipt.FailureSummary.Message, "secret-admin") || strings.Contains(receipt.FailureSummary.Message, "never-persist-this") {
		t.Fatalf("failure summary leaked sensitive output: %#v", receipt.FailureSummary)
	}
	contents := readOperationTree(t, fixture.workspace)
	if strings.Contains(contents, "secret-admin") || strings.Contains(contents, "never-persist-this") {
		t.Fatalf("operation journal leaked raw sensitive output: %s", contents)
	}
	reloaded, getErr := fixture.service.GetOperation(fixture.workspace, fixture.workspace, result.Operation.Operation.OperationID, fixture.now.Add(4*time.Minute))
	if getErr != nil {
		t.Fatalf("GetOperation() error = %#v", getErr)
	}
	var reloadedReceipt *operation.CommandCompleted
	for _, entry := range reloaded.Journal.Entries {
		if value, ok := entry.Payload.(operation.CommandCompleted); ok {
			copy := value
			reloadedReceipt = &copy
			break
		}
	}
	if reloadedReceipt == nil || reloadedReceipt.FailureSummary == nil || reloadedReceipt.FailureSummary.Code != operation.FailureSummaryCodeCommandExitNonzero {
		t.Fatalf("operation get receipt summary = %#v", reloadedReceipt)
	}
}

func TestEnvironmentApplyClassifiesPartialAfterCompletedStep(t *testing.T) {
	fixture := newEnvironmentApplyFixture(t, upmplan.ActionNodeAdd, nil)
	fixture.runner.failAt = 3
	fixture.runner.failRes = runner.Result{Started: true, ExitCode: 9}
	fixture.runner.failErr = errors.New("facts failed")
	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-environment-partial", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ENVIRONMENT_COMMAND_FAILED" {
		t.Fatalf("partial terminal = %#v", result.Operation.Terminal)
	}
	if len(fixture.runner.calls) != 3 {
		t.Fatalf("partial workflow continued after failed facts: %#v", fixture.runner.calls)
	}
}

func TestUpdateEnvironmentNodeCountRejectsConfigDriftAndPublishesOnlyExpectedLine(t *testing.T) {
	workspace, _ := managedLifecyclePlanWorkspace(t)
	validation := upmconfig.ParseFile(filepath.Join(workspace, "vagrant", "config.rb"))
	if !validation.Valid || !validation.Complete {
		t.Fatalf("fixture config invalid: %#v", validation)
	}
	plan := upmplan.Plan{Basis: upmplan.Basis{ConfigDigest: "sha256:" + strings.Repeat("a", 64)}}
	if _, err := New(&countingRunner{}).updateEnvironmentNodeCount(upmcontext.Deployment{ConfigFile: filepath.Join(workspace, "vagrant", "config.rb")}, plan, 4); err == nil {
		t.Fatal("config update with a mismatched digest unexpectedly succeeded")
	}
}

func TestNodeRemoveTopologyPublicationConvergesAllFourFiles(t *testing.T) {
	workspace, _ := managedLifecyclePlanWorkspace(t)
	canonicalizeEnvironmentFixtureState(t, workspace)
	configPath := filepath.Join(workspace, "vagrant", "config.rb")
	configBefore, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	configAfter := []byte(strings.Replace(string(configBefore), "$num_instances = 3", "$num_instances = 4", 1))
	if bytes.Equal(configBefore, configAfter) {
		t.Fatal("fixture config did not expand to four nodes")
	}
	if err := os.WriteFile(configPath, configAfter, 0o600); err != nil {
		t.Fatal(err)
	}
	typedDigest := setTestEnvironmentConfigNodeCount(t, workspace, 4)
	config := upmconfig.ParseFile(configPath)
	if !config.Safe || !config.Valid || !config.Complete || config.Config.NodeCount != 4 {
		t.Fatalf("expanded fixture config = %#v", config)
	}

	stateStore := managedenv.NewStore(workspace)
	expectedState, err := stateStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	nextState := cloneManagedState(expectedState)
	nextState.Machines["k8s-4"] = "44444444-4444-4444-8444-444444444444"
	nextState.Files["vagrant/config.rb"] = config.Digest
	if _, err := stateStore.Replace(expectedState, nextState); err != nil {
		t.Fatalf("expand fixture Managed State: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory"), environmentInventory(4), 0o600); err != nil {
		t.Fatal(err)
	}
	inventoryResult, err := inventory.Load(workspace, lifecycleExpectedNodeNames(config.Config))
	if err != nil {
		t.Fatalf("load expanded inventory: %v", err)
	}
	managedDigest, err := managedStateDigest(filepath.Join(workspace, ".upmctl", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	deployment, err := upmcontext.Discover(workspace, workspace)
	if err != nil {
		t.Fatal(err)
	}
	runtime := environmentRuntime{Deployment: deployment, Config: config.Config, Inventory: inventoryResult}
	candidate := upmplan.Plan{
		EnvironmentID: deployment.EnvironmentID, Action: upmplan.ActionNodeRemove,
		Target: upmplan.Target{Kind: "Node", Name: "k8s-4"},
		Basis:  upmplan.Basis{ConfigDigest: config.Digest, EnvironmentConfigDigest: typedDigest, ManagedStateDigest: managedDigest, InventoryDigest: inventoryResult.SemanticDigest},
	}
	lease, err := envlock.Acquire(context.Background(), workspace, candidate.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	intent := operation.Operation{OperationID: "operation-" + strings.Repeat("8", 64), Fencing: operation.Fencing{LockID: lease.LockID, Token: lease.Token}}
	publicationDigest, err := reconcileNodeTopologyPublication(runtime, candidate, intent, lease)
	if err != nil {
		t.Fatalf("reconcileNodeTopologyPublication() error = %v", err)
	}
	if publicationDigest == "" {
		t.Fatal("reconcileNodeTopologyPublication() returned an empty manifest digest")
	}
	transactionID := "recovery-publication-" + strings.TrimPrefix(intent.OperationID, "operation-")
	outcome, found, err := noderecovery.NewPublicationStore(workspace).Resume(transactionID, intent.OperationID, candidate.EnvironmentID, candidate.Target.Name, lease.Token)
	if err != nil || !found || !outcome.Committed || outcome.ManifestDigest != publicationDigest {
		t.Fatalf("committed publication outcome = %#v, found=%t, err=%v, returned digest=%q", outcome, found, err, publicationDigest)
	}

	updatedConfig := upmconfig.ParseFile(configPath)
	if !updatedConfig.Safe || !updatedConfig.Valid || !updatedConfig.Complete || updatedConfig.Config.NodeCount != 3 {
		t.Fatalf("reduced fixture config = %#v", updatedConfig)
	}
	updatedInventory, err := inventory.Load(workspace, lifecycleExpectedNodeNames(updatedConfig.Config))
	if err != nil {
		t.Fatalf("load reduced inventory: %v", err)
	}
	if len(updatedInventory.Nodes) != 3 {
		t.Fatalf("reduced inventory node count = %d, want 3", len(updatedInventory.Nodes))
	}
	for _, node := range updatedInventory.Nodes {
		if node.Name == "k8s-4" {
			t.Fatal("removed target remains in generated inventory")
		}
	}
	updatedState, err := stateStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, found := updatedState.Machines["k8s-4"]; found || len(updatedState.Machines) != 3 || updatedState.Files["vagrant/config.rb"] != updatedConfig.Digest {
		t.Fatalf("reduced Managed State = %#v", updatedState)
	}
}

func TestNodeRemoveTopologyPublicationFailsClosedBeforePrepareOnManagedStateDrift(t *testing.T) {
	workspace, _ := managedLifecyclePlanWorkspace(t)
	canonicalizeEnvironmentFixtureState(t, workspace)
	configPath := filepath.Join(workspace, "vagrant", "config.rb")
	configBefore, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	configAfter := []byte(strings.Replace(string(configBefore), "$num_instances = 3", "$num_instances = 4", 1))
	if err := os.WriteFile(configPath, configAfter, 0o600); err != nil {
		t.Fatal(err)
	}
	typedDigest := setTestEnvironmentConfigNodeCount(t, workspace, 4)
	config := upmconfig.ParseFile(configPath)
	stateStore := managedenv.NewStore(workspace)
	expectedState, err := stateStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	nextState := cloneManagedState(expectedState)
	nextState.Machines["k8s-4"] = "44444444-4444-4444-8444-444444444444"
	nextState.Files["vagrant/config.rb"] = config.Digest
	if _, err := stateStore.Replace(expectedState, nextState); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory"), environmentInventory(4), 0o600); err != nil {
		t.Fatal(err)
	}
	inventoryResult, err := inventory.Load(workspace, lifecycleExpectedNodeNames(config.Config))
	if err != nil {
		t.Fatal(err)
	}
	deployment, err := upmcontext.Discover(workspace, workspace)
	if err != nil {
		t.Fatal(err)
	}
	runtime := environmentRuntime{Deployment: deployment, Config: config.Config, Inventory: inventoryResult}
	candidate := upmplan.Plan{EnvironmentID: deployment.EnvironmentID, Action: upmplan.ActionNodeRemove, Target: upmplan.Target{Kind: "Node", Name: "k8s-4"}, Basis: upmplan.Basis{ConfigDigest: config.Digest, EnvironmentConfigDigest: typedDigest, ManagedStateDigest: "sha256:" + strings.Repeat("a", 64), InventoryDigest: inventoryResult.SemanticDigest}}
	intent := operation.Operation{OperationID: "operation-" + strings.Repeat("8", 64)}
	lease := &envlock.Lease{Workspace: workspace, EnvironmentID: candidate.EnvironmentID, Token: 1}
	if _, err := reconcileNodeTopologyPublication(runtime, candidate, intent, lease); err == nil {
		t.Fatal("Managed State drift unexpectedly allowed topology publication")
	}
	if _, err := os.Stat(filepath.Join(workspace, ".upmctl", "publications", "active.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("drift created an active publication: %v", err)
	}
	gotConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotConfig, configAfter) {
		t.Fatal("config.rb changed despite Managed State drift")
	}
	gotInventory, err := inventory.Load(workspace, lifecycleExpectedNodeNames(config.Config))
	if err != nil {
		t.Fatal(err)
	}
	if gotInventory.SemanticDigest != inventoryResult.SemanticDigest {
		t.Fatal("inventory changed despite Managed State drift")
	}
}

func TestEnvironmentKubectlBoundaryFiltersVagrantOnlyEnvironment(t *testing.T) {
	got, err := lifecycleKubectlEnvironment(vmstart.Environment{
		"HOME=/var/lib/upmctl",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"LIBVIRT_DEFAULT_URI=qemu:///system",
		"LOGNAME=root",
		"PATH=/usr/bin:/bin",
		"TMPDIR=/var/tmp/upmctl",
		"USER=root",
		"VAGRANT_HOME=/var/lib/vagrant",
	})
	if err != nil {
		t.Fatalf("lifecycleKubectlEnvironment() error = %v", err)
	}
	want := []string{
		"HOME=/var/lib/upmctl",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"LOGNAME=root",
		"TMPDIR=/var/tmp/upmctl",
		"USER=root",
	}
	if !reflect.DeepEqual(got, kubectlmaintenance.Environment(want)) {
		t.Fatalf("lifecycleKubectlEnvironment() = %#v, want %#v", got, want)
	}
}

type environmentApplyFixture struct {
	workspace string
	now       time.Time
	plan      upmplan.Plan
	service   *Service
	runner    *environmentApplyRunner
}

type failedDeployResidualDestroyFixture struct {
	workspace string
	now       time.Time
	plan      upmplan.Plan
	service   *Service
	runner    *environmentApplyRunner
}

func newFailedDeployResidualDestroyFixture(t *testing.T, mutators ...func(*vm.List)) failedDeployResidualDestroyFixture {
	t.Helper()
	workspace, _ := managedLifecyclePlanWorkspace(t)
	canonicalizeEnvironmentFixtureState(t, workspace)
	stateStore := managedenv.NewStore(workspace)
	state, err := stateStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	residualState := cloneManagedState(state)
	residualState.Status = "DESTROYED"
	residualState.Machines = map[string]string{}
	if _, err := stateStore.Replace(state, residualState); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	validation := upmconfig.ParseFile(filepath.Join(workspace, "vagrant", "config.rb"))
	if !validation.Safe || !validation.Valid || !validation.Complete {
		t.Fatalf("fixture config invalid: %#v", validation)
	}
	inventoryResult, err := inventory.Load(workspace, lifecycleExpectedNodeNames(validation.Config))
	if err != nil {
		t.Fatalf("load fixture inventory: %v", err)
	}
	residual := failedDeployResidualList(workspace, validation.Config.NodeCount)
	for _, mutate := range mutators {
		if mutate != nil {
			mutate(&residual)
		}
	}
	observedDigest, err := upmplan.ObservedDigest(residual)
	if err != nil {
		t.Fatal(err)
	}
	managedDigest, err := managedStateDigest(filepath.Join(workspace, ".upmctl", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := upmplan.NewClusterDestroy(upmplan.EnvironmentMutationInput{
		EnvironmentID: "env-plan-test", ConfigDigest: validation.Digest, ManagedStateDigest: managedDigest,
		ObservedStateDigest: observedDigest, InventoryDigest: inventoryResult.SemanticDigest, Observed: residual,
		NodeCount: validation.Config.NodeCount, Prefix: validation.Config.Prefix, Action: upmplan.ActionClusterDestroy,
		Now: now, TTL: upmplan.DefaultTTL,
	})
	if err != nil {
		t.Fatal(err)
	}
	bindTestPlanEnvironmentConfig(t, workspace, &plan)
	if _, err := upmplan.NewStore(workspace).Save(plan); err != nil {
		t.Fatal(err)
	}
	grantTestApproval(t, workspace, plan, "req-destroy-failed-deploy-residual-approval")

	r := &environmentApplyRunner{}
	service := New(r)
	service.vagrantExecutable = lifecycleVagrantExecutable(t)
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.observe = sequenceObserver(t, residual, residual, residual, destroyedEnvironmentList(workspace, validation.Config.NodeCount), destroyedEnvironmentList(workspace, validation.Config.NodeCount), destroyedEnvironmentList(workspace, validation.Config.NodeCount))
	return failedDeployResidualDestroyFixture{workspace: workspace, now: now, plan: plan, service: service, runner: r}
}

func newEnvironmentApplyFixture(t *testing.T, action string, onRun func(runner.Command)) environmentApplyFixture {
	t.Helper()
	workspace, _ := managedLifecyclePlanWorkspace(t)
	canonicalizeEnvironmentFixtureState(t, workspace)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	validation := upmconfig.ParseFile(filepath.Join(workspace, "vagrant", "config.rb"))
	if !validation.Valid || !validation.Complete {
		t.Fatalf("fixture config invalid: %#v", validation)
	}
	inventoryResult, err := inventory.Load(workspace, lifecycleExpectedNodeNames(validation.Config))
	if err != nil {
		t.Fatalf("load fixture inventory: %v", err)
	}
	pre := environmentHealthyList(workspace, 3)
	observed := pre
	if action == upmplan.ActionClusterDeploy {
		observed = environmentEmptyList(workspace)
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		t.Fatal(err)
	}
	managedDigest, err := managedStateDigest(filepath.Join(workspace, ".upmctl", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	input := upmplan.EnvironmentMutationInput{EnvironmentID: "env-plan-test", ConfigDigest: validation.Digest, ManagedStateDigest: managedDigest, ObservedStateDigest: observedDigest, InventoryDigest: inventoryResult.SemanticDigest, Observed: observed, NodeCount: validation.Config.NodeCount, Prefix: validation.Config.Prefix, Action: action, Now: now, TTL: upmplan.DefaultTTL}
	var plan upmplan.Plan
	switch action {
	case upmplan.ActionClusterDeploy:
		plan, err = upmplan.NewClusterDeploy(input)
	case upmplan.ActionNodeAdd:
		plan, err = upmplan.NewNodeAdd(input)
	default:
		t.Fatalf("unsupported test action %q", action)
	}
	if err != nil {
		t.Fatal(err)
	}
	bindTestPlanEnvironmentConfig(t, workspace, &plan)
	if _, err := upmplan.NewStore(workspace).Save(plan); err != nil {
		t.Fatalf("save test Plan: %v", err)
	}
	grantTestApproval(t, workspace, plan, "req-"+strings.ReplaceAll(action, ".", "-"))
	vagrant := lifecycleVagrantExecutable(t)
	ansible := filepath.Join(t.TempDir(), "ansible-playbook")
	if err := os.WriteFile(ansible, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ansible, err = filepath.EvalSymlinks(ansible)
	if err != nil {
		t.Fatal(err)
	}
	r := &environmentApplyRunner{onRun: onRun}
	service := New(r)
	service.vagrantExecutable = vagrant
	service.ansibleExecutable = ansible
	runtimeRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(runtimeRoot, "home", "operator")
	vagrantHome := filepath.Join(home, ".vagrant.d")
	if err := os.MkdirAll(vagrantHome, 0o700); err != nil {
		t.Fatal(err)
	}
	service.mutationEnv = func() (vmstart.Environment, error) {
		return vmstart.Environment{"HOME=" + home, "VAGRANT_HOME=" + vagrantHome}, nil
	}
	service.environmentVerify = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.List) postconditionEvidence {
		healthy := true
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: true}
	}
	service.environmentGuestBaseline = func(_ context.Context, _, _, _ string, expectation getenvironment.GuestBaselineExpectation, _ getenvironment.Environment) (getenvironment.GuestBaselineState, error) {
		groups := []string{}
		if expectation.RequireVolumeGroup {
			groups = append(groups, expectation.VolumeGroup)
		}
		return getenvironment.GuestBaselineState{
			Complete: true, TimeZone: expectation.TimeZone, LocalRTC: "no", NTP: true, NTPSynchronized: true,
			ChronydActive: true, ChronydEnabled: true, SwapDisabled: true, FirewalldInactive: true,
			VolumeGroupReady: true, ObservedVolumeGroups: groups,
		}, nil
	}
	service.environmentStoragePrecondition = healthyStoragePrecondition
	post := environmentHealthyList(workspace, 3)
	var values []vm.List
	if action == upmplan.ActionClusterDeploy {
		values = []vm.List{observed, observed, observed, post, post, post}
	} else {
		added := environmentHealthyList(workspace, 4)
		values = []vm.List{observed, observed, observed, added, added, added, added, added, added, added, added, added, added}
	}
	service.observe = sequenceObserver(t, values...)
	return environmentApplyFixture{workspace: workspace, now: now, plan: plan, service: service, runner: r}
}

func healthyStoragePrecondition(_ context.Context, _, _, _ string, expectation getenvironment.GuestBaselineExpectation, _ getenvironment.Environment) (getenvironment.StoragePreconditionState, error) {
	size := int64(expectation.DataDiskSizeGiB) * 1024 * 1024 * 1024
	devices := make([]getenvironment.StorageDeviceObservation, 0, expectation.DataDiskCount)
	for index := 0; index < expectation.DataDiskCount; index++ {
		devices = append(devices, getenvironment.StorageDeviceObservation{StableID: fmt.Sprintf("/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-%d", index), Device: fmt.Sprintf("/dev/sd%c", 'a'+index), SizeBytes: size})
	}
	return getenvironment.StoragePreconditionState{Complete: true, ExpectedCount: expectation.DataDiskCount, ExpectedSizeBytes: size, ExpectedVolumeGroup: expectation.VolumeGroup, MatchedStableIDCount: expectation.DataDiskCount, Devices: devices}, nil
}

func environmentEmptyList(workspace string) vm.List {
	return vm.List{Workspace: workspace, Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "absent", KubernetesAPI: "unavailable"}}
}

func environmentHealthyList(workspace string, count int) vm.List {
	result := vm.List{Workspace: workspace, Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"}, Machines: make([]vm.Machine, 0, count)}
	for index := 1; index <= count; index++ {
		name := fmt.Sprintf("k8s-%d", index)
		uuid := fmt.Sprintf("%08d-1111-4111-8111-%012d", index, index)
		if index <= 3 {
			uuid = []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"}[index-1]
		}
		role := "worker"
		if index == 1 {
			role = "control-plane-etcd-worker"
		} else if index == 2 {
			role = "upm-service-worker"
		}
		ip := fmt.Sprintf("192.168.100.%d", 100+index)
		result.Machines = append(result.Machines, vm.Machine{Name: name, Index: index, Expected: true, Managed: true, Role: role, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", KubernetesState: "ready", Identity: vm.Identity{VagrantMachine: name, LibvirtUUID: uuid, DomainName: "fixture_" + name, KubernetesNode: name, KubernetesNodeUID: "uid-" + name}, Network: vm.Network{InternalIP: ip, SSHHost: ip, SSHPort: 22, SSHState: "reachable"}, Kubernetes: vm.Kubernetes{Present: true, Ready: true, State: "ready", UID: "uid-" + name, InternalIP: ip, BootID: "boot-" + name}})
	}
	return result
}

func failedDeployResidualList(workspace string, count int) vm.List {
	result := environmentHealthyList(workspace, count)
	result.Sources = vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "unavailable", KubernetesAPI: "unavailable"}
	result.Findings = []vm.Finding{{Code: "KUBERNETES_API_UNAVAILABLE", Severity: "warning", Source: "kubernetes", Message: "Kubernetes API state is unavailable"}}
	for index := range result.Machines {
		machine := &result.Machines[index]
		machine.Health, machine.Consistency = "INCONSISTENT", "inconsistent"
		machine.KubernetesState = "unknown"
		machine.Kubernetes = vm.Kubernetes{State: "unknown"}
		machine.Identity.VagrantLibvirtUUID = machine.Identity.LibvirtUUID
		machine.Identity.InventoryLibvirtUUID = machine.Identity.LibvirtUUID
		machine.Sources = map[string]string{
			"config": "declared", "vagrant": "observed", "libvirt": "observed", "libvirtInventory": "observed",
			"libvirtInfo": "observed", "blockDevices": "observed", "kubernetes": "unavailable", "ssh": "observed",
		}
		machine.Findings = []vm.Finding{
			{Code: "MANAGED_UUID_MISSING", Severity: "warning", Source: "managed-state", Resource: machine.Name, Message: "managed state UUID is missing for an observed expected machine"},
			{Code: "VM_IDENTITY_INCONSISTENT", Severity: "warning", Source: "identity", Resource: machine.Name, Message: "managed state, Vagrant metadata and libvirt inventory identities are incomplete or inconsistent"},
		}
	}
	return result
}

func makeFailedDeployResidualKubernetesReachable(list *vm.List) {
	list.Sources.Kubernetes = "observed"
	list.Sources.KubernetesAPI = "reachable"
	list.Findings = nil
	for index := range list.Machines {
		machine := &list.Machines[index]
		machine.KubernetesState = "ready"
		machine.Kubernetes = vm.Kubernetes{
			Present: true, Ready: true, State: "ready", UID: machine.Identity.KubernetesNodeUID,
			InternalIP: machine.Network.InternalIP, BootID: "boot-" + machine.Name,
		}
	}
}

func destroyedEnvironmentList(workspace string, count int) vm.List {
	result := vm.List{Workspace: workspace, Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "unavailable", KubernetesAPI: "unavailable"}, Machines: make([]vm.Machine, 0, count)}
	for index := 1; index <= count; index++ {
		name := fmt.Sprintf("k8s-%d", index)
		result.Machines = append(result.Machines, vm.Machine{
			Name: name, Index: index, Expected: true, Managed: true, Role: "worker", Health: "MISSING", Consistency: "unknown",
			VagrantState: "not_created", LibvirtState: "unknown", KubernetesState: "unknown",
			Network: vm.Network{SSHState: "not-applicable"}, Kubernetes: vm.Kubernetes{State: "unknown"},
			Sources: map[string]string{"config": "declared", "vagrant": "observed", "libvirt": "absent", "libvirtInventory": "absent", "kubernetes": "unavailable", "ssh": "not-applicable"},
		})
	}
	return result
}

func environmentInventory(count int) []byte {
	var builder strings.Builder
	for index := 1; index <= count; index++ {
		fmt.Fprintf(&builder, "k8s-%d ansible_host=192.168.100.%d ansible_user=vagrant\n", index, 100+index)
	}
	builder.WriteString("\n[etcd]\nk8s-1\n[kube_control_plane]\nk8s-1\n[kube_node]\n")
	for index := 1; index <= count; index++ {
		fmt.Fprintf(&builder, "k8s-%d\n", index)
	}
	builder.WriteString("[k8s_cluster:children]\nkube_control_plane\nkube_node\n")
	return []byte(builder.String())
}

func sameArgs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}

func readConfigForTest(t *testing.T, workspace string) string {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(workspace, "vagrant", "config.rb"))
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}

func readManagedStateForTest(workspace string) (managedenv.State, error) {
	return managedenv.NewStore(workspace).Read()
}

func canonicalizeEnvironmentFixtureState(t *testing.T, workspace string) {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(workspace, ".upmctl", "state.json")
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	contents = []byte(strings.Replace(string(contents), `"workspace":"`+workspace+`"`, `"workspace":"`+filepath.Clean(canonical)+`"`, 1))
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
}
