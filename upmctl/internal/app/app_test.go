package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	"github.com/upmio/kubespray-upm/upmctl/internal/clusterhealth"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/environmentconfig"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/readiness"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	upmtopology "github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vagrantlock"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

type countingRunner struct {
	calls int
}

type clusterNodeCompositionRunner struct {
	commands          []runner.Command
	primaryStaticPods bool
	etcdReady         bool
}

func (r *clusterNodeCompositionRunner) Run(_ context.Context, command runner.Command) (runner.Result, error) {
	r.commands = append(r.commands, command)
	if strings.Contains(strings.Join(command.Args, " "), "--raw=/readyz?verbose") {
		line := "[-]etcd failed: reason withheld"
		if r.etcdReady {
			line = "[+]etcd ok"
		}
		return runner.Result{Started: true, ExitCode: 0, Stdout: "[+]ping ok\n" + line + "\nreadyz check passed\n"}, nil
	}
	selector := ""
	for _, arg := range command.Args {
		if strings.HasPrefix(arg, "spec.nodeName=") {
			selector = arg
			break
		}
	}
	node := strings.TrimPrefix(selector, "spec.nodeName=")
	if node != "k8s-1" && node != "k8s-2" {
		return runner.Result{}, fmt.Errorf("unexpected node selector %q", selector)
	}
	pods := fmt.Sprintf(`{"apiVersion":"v1","kind":"PodList","items":[
{"metadata":{"name":"cilium-%[1]s","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"%[1]s"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-%[1]s","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"%[1]s"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}
]}`, node)
	if node == "k8s-1" && r.primaryStaticPods {
		pods = fmt.Sprintf(`{"apiVersion":"v1","kind":"PodList","items":[
{"metadata":{"name":"cilium-%[1]s","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"%[1]s"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-%[1]s","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"%[1]s"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-apiserver-%[1]s","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-apiserver"}},"spec":{"nodeName":"%[1]s"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-controller-manager-%[1]s","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-controller"}},"spec":{"nodeName":"%[1]s"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-scheduler-%[1]s","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-scheduler"}},"spec":{"nodeName":"%[1]s"},"status":{"phase":"Running"}}
]}`, node)
	}
	return runner.Result{Started: true, ExitCode: 0, Stdout: pods}, nil
}

func TestNewComposesPrimaryStaticMirrorRequirementsOnlyForK8s1(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kubectl := filepath.Join(dir, "kubectl")
	kubeconfig := filepath.Join(dir, "admin.conf")
	if err := os.WriteFile(kubectl, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	commandRunner := &clusterNodeCompositionRunner{}
	service := New(commandRunner)
	deployment := upmcontext.Deployment{Kubeconfig: kubeconfig}
	config := upmconfig.Config{NetworkPlugin: "cilium"}

	primary := service.clusterNodeHealth(context.Background(), deployment, config, "k8s-1")
	if primary.Complete || !containsString(primary.Codes, clusterhealth.StaticPodMissing) {
		t.Fatalf("k8s-1 health = %#v, want required control-plane static mirror Pod failure", primary)
	}
	worker := service.clusterNodeHealth(context.Background(), deployment, config, "k8s-2")
	if !worker.Complete || containsString(worker.Codes, clusterhealth.StaticPodMissing) {
		t.Fatalf("k8s-2 health = %#v, want no control-plane static Pod requirement", worker)
	}
}

func TestNewAcceptsHostEtcdWithPrimaryControlPlaneStaticMirrors(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kubectl := filepath.Join(dir, "kubectl")
	kubeconfig := filepath.Join(dir, "admin.conf")
	if err := os.WriteFile(kubectl, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	commandRunner := &clusterNodeCompositionRunner{primaryStaticPods: true, etcdReady: true}
	service := New(commandRunner)
	deployment := upmcontext.Deployment{Kubeconfig: kubeconfig}
	config := upmconfig.Config{NetworkPlugin: "cilium"}

	primary := service.clusterNodeHealth(context.Background(), deployment, config, "k8s-1")
	if !primary.Complete || containsString(primary.Codes, clusterhealth.StaticPodMissing) {
		t.Fatalf("k8s-1 health = %#v, want host etcd without mirror Pod to pass", primary)
	}
	worker := service.clusterNodeHealth(context.Background(), deployment, config, "k8s-2")
	if !worker.Complete || containsString(worker.Codes, clusterhealth.StaticPodMissing) {
		t.Fatalf("k8s-2 health = %#v, want no control-plane static Pod requirement", worker)
	}
	if len(commandRunner.commands) != 3 {
		t.Fatalf("node health commands = %#v, want two targeted Pod queries and one etcd readyz query", commandRunner.commands)
	}
	readyzQueries := 0
	targetedQueries := 0
	for _, command := range commandRunner.commands {
		joined := strings.Join(command.Args, " ")
		if strings.Contains(joined, "--raw=/readyz?verbose") {
			readyzQueries++
			continue
		}
		if strings.Contains(joined, "--field-selector spec.nodeName=k8s-") && !strings.Contains(joined, "get pods -A -o json") {
			targetedQueries++
			continue
		}
		t.Fatalf("unexpected node health query: %#v", command.Args)
	}
	if readyzQueries != 1 || targetedQueries != 2 {
		t.Fatalf("node health command composition = %#v", commandRunner.commands)
	}
}

func TestNewRejectsUnhealthyEtcdAfterPrimaryStaticMirrorsReady(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kubectl := filepath.Join(dir, "kubectl")
	kubeconfig := filepath.Join(dir, "admin.conf")
	if err := os.WriteFile(kubectl, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	commandRunner := &clusterNodeCompositionRunner{primaryStaticPods: true}
	service := New(commandRunner)
	deployment := upmcontext.Deployment{Kubeconfig: kubeconfig}
	config := upmconfig.Config{NetworkPlugin: "cilium"}

	primary := service.clusterNodeHealth(context.Background(), deployment, config, "k8s-1")
	if primary.Complete || !containsString(primary.Codes, clusterhealth.EtcdUnavailable) {
		t.Fatalf("k8s-1 health = %#v, want unhealthy etcd readyz to block", primary)
	}
}

func TestStatusMapsVagrantWorkspaceContentionToStableError(t *testing.T) {
	workspace, kubeconfig := managedPlanWorkspace(t)
	service := New(newPlanFixtureRunner(kubeconfig))
	service.observe = func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error) {
		return vm.List{}, vagrantlock.ErrBusy
	}

	_, appErr := service.Status(context.Background(), workspace, workspace)
	if appErr == nil {
		t.Fatal("Status() error = nil, want Vagrant workspace contention error")
	}
	if appErr.Code != "UPMCTL_VAGRANT_BUSY" || appErr.ExitCode != 3 {
		t.Fatalf("Status() error = %#v, want UPMCTL_VAGRANT_BUSY exit 3", appErr)
	}
	if appErr.Details["workspace"] != workspace {
		t.Fatalf("Status() error details = %#v, want workspace %q", appErr.Details, workspace)
	}
}

func TestEmptyDeployBaselineAllowsAbsentConfigPlaceholders(t *testing.T) {
	observed := vm.List{
		Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "unavailable", KubernetesAPI: "unavailable"},
		Findings: []vm.Finding{
			{Code: "VAGRANT_METADATA_ID_MISSING"},
			{Code: "KUBERNETES_API_UNAVAILABLE"},
		},
	}
	for index := 1; index <= 5; index++ {
		observed.Machines = append(observed.Machines, vm.Machine{
			Name:         fmt.Sprintf("k8s-%d", index),
			Index:        index,
			Expected:     true,
			Managed:      true,
			Identity:     vm.Identity{VagrantMachine: fmt.Sprintf("k8s-%d", index)},
			VagrantState: "not_created",
			LibvirtState: "unknown",
			Health:       "UNKNOWN",
		})
	}
	if !emptyDeployBaselineSafe(observed) {
		t.Fatalf("empty deploy baseline was rejected: %#v", observed)
	}
	observed.Machines[0].Identity.LibvirtUUID = "11111111-1111-4111-8111-111111111111"
	if emptyDeployBaselineSafe(observed) {
		t.Fatal("managed libvirt identity was accepted as an empty deploy baseline")
	}
}

func TestEnvironmentPowerStateAllowsDegradedRunningCleanup(t *testing.T) {
	binding := upmtopology.Binding{Nodes: []upmtopology.Node{
		{Name: "k8s-1", Role: upmtopology.RolePrimary},
		{Name: "k8s-2", Role: upmtopology.RoleService},
		{Name: "k8s-3", Role: upmtopology.RoleWorker},
	}}
	observed := vm.List{Machines: []vm.Machine{
		{Name: "k8s-1", Identity: vm.Identity{LibvirtUUID: "11111111-1111-4111-8111-111111111111"}, VagrantState: "running", LibvirtState: "running", Health: "RUNNING_HEALTHY"},
		{Name: "k8s-2", Identity: vm.Identity{LibvirtUUID: "22222222-2222-4222-8222-222222222222"}, VagrantState: "running", LibvirtState: "running", Health: "RUNNING_HEALTHY"},
		{Name: "k8s-3", Identity: vm.Identity{LibvirtUUID: "33333333-3333-4333-8333-333333333333"}, VagrantState: "running", LibvirtState: "running", Health: "RUNNING_DEGRADED"},
	}}
	if got := environmentPowerState(observed, binding); got != "RUNNING" {
		t.Fatalf("degraded running cleanup state = %q, want RUNNING", got)
	}
	observed.Machines[2].VagrantState = "poweroff"
	observed.Machines[2].LibvirtState = "shut off"
	if got := environmentPowerState(observed, binding); got != "MIXED" {
		t.Fatalf("mixed cleanup state = %q, want MIXED", got)
	}
}

func TestEnvironmentPowerStateSafeForDestroyAllowsMixedBoundPower(t *testing.T) {
	binding := upmtopology.Binding{Nodes: []upmtopology.Node{
		{Name: "k8s-1", Role: upmtopology.RolePrimary},
		{Name: "k8s-2", Role: upmtopology.RoleService},
		{Name: "k8s-3", Role: upmtopology.RoleWorker},
	}}
	observed := vm.List{Machines: []vm.Machine{
		{Name: "k8s-1", Expected: true, Managed: true, VagrantState: "running", LibvirtState: "running", Identity: vm.Identity{VagrantMachine: "k8s-1", LibvirtUUID: "11111111-1111-4111-8111-111111111111"}},
		{Name: "k8s-2", Expected: true, Managed: true, VagrantState: "poweroff", LibvirtState: "shut off", Identity: vm.Identity{VagrantMachine: "k8s-2", LibvirtUUID: "22222222-2222-4222-8222-222222222222"}},
		{Name: "k8s-3", Expected: true, Managed: true, VagrantState: "poweroff", LibvirtState: "shut off", Identity: vm.Identity{VagrantMachine: "k8s-3", LibvirtUUID: "33333333-3333-4333-8333-333333333333"}},
	}}
	if !environmentPowerStateSafeForDestroy(observed, binding) {
		t.Fatal("mixed bound Vagrant/libvirt power state was rejected for cleanup")
	}
	observed.Machines[1].Identity.LibvirtUUID = ""
	if environmentPowerStateSafeForDestroy(observed, binding) {
		t.Fatal("destroy cleanup accepted a missing bound libvirt identity")
	}
}

func (r *countingRunner) Run(context.Context, runner.Command) (runner.Result, error) {
	r.calls++
	return runner.Result{}, nil
}

func TestNewDoesNotInheritHostMutationEnvironment(t *testing.T) {
	service := New(&countingRunner{})

	environment, err := service.mutationEnv()
	if err == nil {
		t.Fatalf("New() mutation environment = %#v, want deterministic unavailable error", environment)
	}
	if environment != nil {
		t.Fatalf("New() mutation environment = %#v, want nil", environment)
	}
}

type planFixtureRunner struct {
	results    map[string]runner.Result
	commands   []runner.Command
	unexpected []runner.Command
}

func TestCapabilitiesExposeImplementedM1Surfaces(t *testing.T) {
	capabilities := New(&countingRunner{}).Capabilities()
	if capabilities.Phase != "phase-m1-environment-lifecycle" {
		t.Fatalf("phase = %q, want phase-m1-environment-lifecycle", capabilities.Phase)
	}
	wantAvailable := []string{
		"environment.adopt", "context.discover", "config.init", "config.validate", "status",
		"vm.observe.basic", "vm.observe.full", "vm.inspect", "vm.ssh", "node.observe",
		"plan.vm.start", "plan.vm.stop", "plan.vm.restart", "plan.cluster.lifecycle",
		"plan.cluster.deploy-destroy", "plan.node.add-remove", "plan.get", "plan.validate",
		"preflight.plan", "plan.apply", "approval.manage", "operation.get", "operation.manage",
		"executor.vm.start", "vm.mutate", "cluster.deploy", "node.scale", "verify", "report.generate",
	}
	wantUnavailable := []string{"addon.manage", "mcp.server"}
	actual := make(map[string]bool, len(capabilities.Capabilities))
	for _, capability := range capabilities.Capabilities {
		if _, duplicate := actual[capability.Name]; duplicate {
			t.Fatalf("duplicate capability %q", capability.Name)
		}
		actual[capability.Name] = capability.Available
	}
	for _, name := range wantAvailable {
		if available, ok := actual[name]; !ok || !available {
			t.Fatalf("capability %q = (%t, %t), want available", name, available, ok)
		}
	}
	for _, name := range wantUnavailable {
		if available, ok := actual[name]; !ok || available {
			t.Fatalf("capability %q = (%t, %t), want unavailable", name, available, ok)
		}
	}
}

func (r *planFixtureRunner) Run(_ context.Context, command runner.Command) (runner.Result, error) {
	r.commands = append(r.commands, command)
	key := command.Executable + " " + fmt.Sprint(command.Args)
	result, ok := r.results[key]
	if !ok {
		r.unexpected = append(r.unexpected, command)
		return runner.Result{}, fmt.Errorf("unexpected or non-read-only command: %s", key)
	}
	if result.ExitCode == 0 && !result.Started {
		result.Started = true
	}
	return result, nil
}

func TestListVMsRejectsUnsafeConfigBeforeExecutingWorkspace(t *testing.T) {
	workspace := managedWorkspace(t, true)
	commandRunner := &countingRunner{}
	_, appErr := New(commandRunner).ListVMs(context.Background(), workspace, workspace)
	if appErr == nil || appErr.Code != "UPMCTL_CONFIG_INVALID" {
		t.Fatalf("error = %#v, want UPMCTL_CONFIG_INVALID", appErr)
	}
	if commandRunner.calls != 0 {
		t.Fatalf("runner calls = %d, unsafe config must not execute external commands", commandRunner.calls)
	}
}

func TestPlanVMStartCreatesAuditableReadOnlyPlan(t *testing.T) {
	workspace, kubeconfig := managedPlanWorkspace(t)
	commandRunner := newPlanFixtureRunner(kubeconfig)
	now := time.Date(2026, 7, 17, 3, 4, 5, 0, time.UTC)

	created, appErr := New(commandRunner).PlanVMStart(context.Background(), workspace, workspace, "k8s-3", now)
	if appErr != nil {
		t.Fatalf("PlanVMStart() error = %#v", appErr)
	}
	if created.Disposition != "ACTION_REQUIRED" || created.RiskLevel != "R1" {
		t.Fatalf("plan disposition/risk = %s/%s, want ACTION_REQUIRED/R1", created.Disposition, created.RiskLevel)
	}
	createdAt, err := time.Parse(time.RFC3339Nano, created.CreatedAt)
	if err != nil {
		t.Fatalf("createdAt = %q: %v", created.CreatedAt, err)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, created.ExpiresAt)
	if err != nil {
		t.Fatalf("expiresAt = %q: %v", created.ExpiresAt, err)
	}
	if expiresAt.Sub(createdAt) != 30*time.Minute {
		t.Fatalf("plan TTL = %s, want 30m", expiresAt.Sub(createdAt))
	}

	plansDirectory := filepath.Join(workspace, ".upmctl", "plans")
	entries, err := os.ReadDir(plansDirectory)
	if err != nil {
		t.Fatalf("read plan store: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != created.PlanID+".json" {
		t.Fatalf("plan files = %#v, want only %s.json", entries, created.PlanID)
	}
	planPath := filepath.Join(plansDirectory, entries[0].Name())
	info, err := os.Lstat(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("plan file mode = %v/%04o, want regular/0600", info.Mode().Type(), info.Mode().Perm())
	}
	contents, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatal(err)
	}
	assertNoExecutionFields(t, contents)
	if len(commandRunner.unexpected) != 0 {
		t.Fatalf("runner received unexpected commands: %#v", commandRunner.unexpected)
	}
	assertReadOnlyCommands(t, commandRunner.commands)
}

func TestPlanVMLifecycleCreatesImmutablePlanOnlyArtifacts(t *testing.T) {
	for _, action := range []string{upmplan.ActionVMStop, upmplan.ActionVMRestart} {
		t.Run(action, func(t *testing.T) {
			workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
			kubectlExecutable := lifecycleKubectlExecutable(t)
			fixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
			service := New(fixture)
			service.kubectlExecutable = kubectlExecutable
			if service.disruptionChecker == nil {
				t.Fatal("New() did not create the M1 disruption checker")
			}
			now := time.Date(2026, 7, 20, 4, 5, 6, 0, time.UTC)

			var (
				created upmplan.Plan
				appErr  *Error
			)
			switch action {
			case upmplan.ActionVMStop:
				created, appErr = service.PlanVMStop(context.Background(), workspace, workspace, "k8s-3", now)
			case upmplan.ActionVMRestart:
				created, appErr = service.PlanVMRestart(context.Background(), workspace, workspace, "k8s-3", now)
			}
			if appErr != nil {
				t.Fatalf("%s Plan error = %#v", action, appErr)
			}
			if created.Action != action || created.Disposition != upmplan.DispositionActionRequired || created.RiskLevel != "R2" || created.ApprovalScope != action+":k8s-3" {
				t.Fatalf("lifecycle Plan = %#v", created)
			}
			if created.Maintenance == nil || !created.Maintenance.Disruption.Safe || created.Maintenance.TargetBootID != "boot-k8s-3" || created.Basis.InventoryDigest == "" || created.Basis.DisruptionDigest == "" {
				t.Fatalf("lifecycle evidence = %#v", created)
			}
			if action == upmplan.ActionVMRestart && !containsStepCode(created.Steps, "KUBECTL_UNCORDON") {
				t.Fatalf("restart Plan did not preserve schedulable-node uncordon semantics: %#v", created.Steps)
			}

			planPath := filepath.Join(workspace, ".upmctl", "plans", created.PlanID+".json")
			contents, err := os.ReadFile(planPath)
			if err != nil {
				t.Fatalf("read persisted lifecycle Plan: %v", err)
			}
			assertNoExecutionFields(t, contents)
			stored, err := upmplan.NewStore(workspace).Read(created.PlanID)
			if err != nil {
				t.Fatalf("read stored lifecycle Plan: %v", err)
			}
			if !reflect.DeepEqual(stored, created) {
				t.Fatalf("stored lifecycle Plan differs\nwant: %#v\n got: %#v", created, stored)
			}
			if len(fixture.unexpected) != 0 {
				t.Fatalf("lifecycle Plan issued unexpected commands: %#v", fixture.unexpected)
			}
			assertReadOnlyCommands(t, fixture.commands)
			assertNoLifecycleMutationCommand(t, fixture.commands)
			if got := lifecycleKubectlGetCount(fixture.commands, kubectlExecutable); got != 7 {
				t.Fatalf("lifecycle disruption kubectl get calls = %d, want exactly 7", got)
			}
			assertLifecycleControlStateAbsent(t, workspace)
		})
	}
}

func TestPlanVMLifecycleRejectsUnsafeInventoryBeforeEnvironmentObservation(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, workspace string)
		code  string
	}{
		{
			name:  "missing inventory",
			setup: func(t *testing.T, workspace string) {},
			code:  "UPMCTL_INVENTORY_NOT_FOUND",
		},
		{
			name: "symlinked inventory",
			setup: func(t *testing.T, workspace string) {
				t.Helper()
				inventoryPath := filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory")
				// Establish the preferred file first. The missing-inventory fixture
				// deliberately has no generated inventory at all.
				if err := os.WriteFile(inventoryPath, []byte(validLifecycleInventory()), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(inventoryPath); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(t.TempDir(), "inventory")
				if err := os.WriteFile(target, []byte(validLifecycleInventory()), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, inventoryPath); err != nil {
					t.Fatal(err)
				}
			},
			code: "UPMCTL_INVENTORY_UNSAFE",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace, _ := managedPlanWorkspace(t)
			test.setup(t, workspace)
			commandRunner := &countingRunner{}
			_, appErr := New(commandRunner).PlanVMStop(context.Background(), workspace, workspace, "k8s-3", time.Date(2026, 7, 20, 5, 0, 0, 0, time.UTC))
			if appErr == nil || appErr.Code != test.code || appErr.ExitCode != 3 {
				t.Fatalf("PlanVMStop() error = %#v, want %s exit 3", appErr, test.code)
			}
			if commandRunner.calls != 0 {
				t.Fatalf("unsafe inventory invoked %d environment commands", commandRunner.calls)
			}
			if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", "plans")); !os.IsNotExist(err) {
				t.Fatalf("unsafe inventory created a Plan store: %v", err)
			}
		})
	}
}

func TestPlanVMLifecycleUnsupportedTopologyBlocksBeforeDisruptionQueries(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	inventoryPath := filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory")
	unsupported := strings.Replace(validLifecycleInventory(), "[etcd]\nk8s-1", "[etcd]\nk8s-[1:2]", 1)
	if err := os.WriteFile(inventoryPath, []byte(unsupported), 0o600); err != nil {
		t.Fatal(err)
	}
	kubectlExecutable := lifecycleKubectlExecutable(t)
	fixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	service := New(fixture)
	service.kubectlExecutable = kubectlExecutable

	created, appErr := service.PlanVMStop(context.Background(), workspace, workspace, "k8s-3", time.Date(2026, 7, 20, 5, 10, 0, 0, time.UTC))
	if appErr != nil {
		t.Fatalf("PlanVMStop() error = %#v", appErr)
	}
	if created.Disposition != upmplan.DispositionBlocked || !containsString(created.Blockers, "INVENTORY_TOPOLOGY_UNSUPPORTED") || created.Maintenance != nil {
		t.Fatalf("unsupported topology Plan = %#v", created)
	}
	if got := lifecycleKubectlGetCount(fixture.commands, kubectlExecutable); got != 0 {
		t.Fatalf("unsupported topology ran %d disruption queries, want 0", got)
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", "plans")); !os.IsNotExist(err) {
		t.Fatalf("BLOCKED topology Plan was persisted: %v", err)
	}
	assertReadOnlyCommands(t, fixture.commands)
}

func TestPlanVMLifecycleEligibleWorkerSupportsHumanApproval(t *testing.T) {
	for _, action := range []string{upmplan.ActionVMStop, upmplan.ActionVMRestart} {
		t.Run(action, func(t *testing.T) {
			workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
			kubectlExecutable := lifecycleKubectlExecutable(t)
			plannerFixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
			planner := New(plannerFixture)
			planner.kubectlExecutable = kubectlExecutable
			now := time.Date(2026, 7, 20, 6, 0, 0, 0, time.UTC)
			var (
				created upmplan.Plan
				appErr  *Error
			)
			if action == upmplan.ActionVMStop {
				created, appErr = planner.PlanVMStop(context.Background(), workspace, workspace, "k8s-3", now)
			} else {
				created, appErr = planner.PlanVMRestart(context.Background(), workspace, workspace, "k8s-3", now)
			}
			if appErr != nil {
				t.Fatalf("create lifecycle Plan: %#v", appErr)
			}

			preflightFixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
			preflightService := New(preflightFixture)
			preflightService.kubectlExecutable = kubectlExecutable
			preflight, appErr := preflightService.PreflightPlan(context.Background(), workspace, workspace, created.PlanID, fixedClock(now.Add(time.Minute)))
			if appErr != nil {
				t.Fatalf("PreflightPlan() error = %#v", appErr)
			}
			if preflight.PreflightStatus != readiness.PreflightPassed || preflight.ApplyDecision != readiness.ApplyDecisionBlocked || preflight.ExecutionAvailable || preflight.ApprovalStatus != readiness.ApprovalMissing || containsString(preflight.Blockers, readiness.CodePlanOnlyCapability) {
				t.Fatalf("pre-approval lifecycle preflight = %#v", preflight)
			}
			assertReadOnlyCommands(t, preflightFixture.commands)
			assertNoLifecycleMutationCommand(t, preflightFixture.commands)

			before := snapshotTree(t, workspace)
			prepareRunner := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
			prepareService := New(prepareRunner)
			prepareService.kubectlExecutable = kubectlExecutable
			prepared, appErr := prepareService.PrepareApproval(context.Background(), workspace, workspace, created.PlanID, fixedClock(now.Add(2*time.Minute)))
			if appErr != nil || prepared.Preflight.PreflightStatus != readiness.PreflightPassed || prepared.Preflight.ApprovalStatus != readiness.ApprovalMissing {
				t.Fatalf("PrepareApproval() = %#v, %#v", prepared, appErr)
			}
			if afterPrepare := snapshotTree(t, workspace); !reflect.DeepEqual(afterPrepare, before) {
				t.Fatalf("PrepareApproval changed workspace\nbefore: %#v\nafter:  %#v", before, afterPrepare)
			}
			assertReadOnlyCommands(t, prepareRunner.commands)

			grantRunner := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
			grantService := New(grantRunner)
			grantService.kubectlExecutable = kubectlExecutable
			granted, appErr := grantService.GrantApproval(context.Background(), workspace, workspace, created.PlanID, approvalEvidence(t, "scheduled worker maintenance"), fixedClock(now.Add(3*time.Minute)))
			if appErr != nil || granted.PlanID != created.PlanID {
				t.Fatalf("GrantApproval() = %#v, %#v", granted, appErr)
			}
			assertReadOnlyCommands(t, grantRunner.commands)

			readyRunner := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
			readyService := New(readyRunner)
			readyService.kubectlExecutable = kubectlExecutable
			ready, appErr := readyService.PreflightPlan(context.Background(), workspace, workspace, created.PlanID, fixedClock(now.Add(4*time.Minute)))
			if appErr != nil || ready.PreflightStatus != readiness.PreflightPassed || ready.ApprovalStatus != readiness.ApprovalApproved || ready.ApplyDecision != readiness.ApplyDecisionReady || !ready.ExecutionAvailable {
				t.Fatalf("approved lifecycle PreflightPlan() = %#v, %#v", ready, appErr)
			}
			assertReadOnlyCommands(t, readyRunner.commands)
			assertNoLifecycleMutationCommand(t, readyRunner.commands)
			if _, err := approval.NewStore(workspace).ReadByPlan(created.PlanID); err != nil {
				t.Fatalf("read granted lifecycle Approval: %v", err)
			}
		})
	}
}

func TestVerifyLifecycleAdmissionRebuildsExactFreshEvidence(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	now := time.Date(2026, 7, 21, 1, 2, 3, 0, time.UTC)

	plannerFixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	planner := New(plannerFixture)
	planner.kubectlExecutable = kubectlExecutable
	created, appErr := planner.PlanVMRestart(context.Background(), workspace, workspace, "k8s-3", now)
	if appErr != nil || created.Maintenance == nil {
		t.Fatalf("PlanVMRestart() = %#v, %#v", created, appErr)
	}

	fixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	service := New(fixture)
	service.kubectlExecutable = kubectlExecutable
	deployment, appErr := service.DiscoverContext(workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		t.Fatalf("config validation = %#v", validation)
	}
	observed, err := service.vm.List(context.Background(), deployment, validation.Config)
	if err != nil {
		t.Fatal(err)
	}
	admission, appErr := service.verifyLifecycleAdmission(context.Background(), deployment, validation.Config, created, observed)
	if appErr != nil {
		t.Fatalf("verifyLifecycleAdmission() error = %#v", appErr)
	}
	if admission.Topology.InventoryDigest != created.Basis.InventoryDigest || admission.Disruption.Digest != created.Basis.DisruptionDigest || !admission.WasScheduled || admission.Kubeconfig == "" || admission.Target.Name != "k8s-3" {
		t.Fatalf("lifecycle admission = %#v", admission)
	}
	assertReadOnlyCommands(t, fixture.commands)
	assertNoLifecycleMutationCommand(t, fixture.commands)
}

func TestVerifyLifecycleAdmissionRejectsAlreadyCordonedTarget(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	now := time.Date(2026, 7, 21, 1, 2, 3, 0, time.UTC)
	cordonedNodes := strings.Replace(lifecycleNodeList(), `{"metadata":{"name":"k8s-3","uid":"node-uid-3"}`, `{"metadata":{"name":"k8s-3","uid":"node-uid-3"},"spec":{"unschedulable":true}`, 1)

	plannerFixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	replaceLifecycleNodePayload(plannerFixture, cordonedNodes)
	planner := New(plannerFixture)
	planner.kubectlExecutable = kubectlExecutable
	created, appErr := planner.PlanVMStop(context.Background(), workspace, workspace, "k8s-3", now)
	if appErr != nil || created.Maintenance == nil || !created.Maintenance.Disruption.Snapshot.TargetNode.Unschedulable {
		t.Fatalf("PlanVMStop() = %#v, %#v", created, appErr)
	}

	fixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	replaceLifecycleNodePayload(fixture, cordonedNodes)
	service := New(fixture)
	service.kubectlExecutable = kubectlExecutable
	deployment, appErr := service.DiscoverContext(workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	observed, err := service.vm.List(context.Background(), deployment, validation.Config)
	if err != nil {
		t.Fatal(err)
	}
	if _, appErr := service.verifyLifecycleAdmission(context.Background(), deployment, validation.Config, created, observed); appErr == nil || appErr.Code != "UPMCTL_LIFECYCLE_SCHEDULING_STATE_UNSUPPORTED" {
		t.Fatalf("verifyLifecycleAdmission() error = %#v", appErr)
	}
	assertReadOnlyCommands(t, fixture.commands)
	assertNoLifecycleMutationCommand(t, fixture.commands)
}

func TestPreflightLifecycleRendersAdmissionFailureAsBlockedChecks(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	now := time.Date(2026, 7, 21, 1, 12, 3, 0, time.UTC)
	cordonedNodes := strings.Replace(lifecycleNodeList(), `{"metadata":{"name":"k8s-3","uid":"node-uid-3"}`, `{"metadata":{"name":"k8s-3","uid":"node-uid-3"},"spec":{"unschedulable":true}`, 1)

	plannerFixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	replaceLifecycleNodePayload(plannerFixture, cordonedNodes)
	planner := New(plannerFixture)
	planner.kubectlExecutable = kubectlExecutable
	created, appErr := planner.PlanVMStop(context.Background(), workspace, workspace, "k8s-3", now)
	if appErr != nil || created.Maintenance == nil {
		t.Fatalf("PlanVMStop() = %#v, %#v", created, appErr)
	}

	fixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	replaceLifecycleNodePayload(fixture, cordonedNodes)
	service := New(fixture)
	service.kubectlExecutable = kubectlExecutable
	preflight, appErr := service.PreflightPlan(context.Background(), workspace, workspace, created.PlanID, fixedClock(now.Add(time.Minute)))
	if appErr != nil {
		t.Fatalf("PreflightPlan() = %#v", appErr)
	}
	if preflight.PreflightStatus != readiness.PreflightBlocked || preflight.ApplyDecision != readiness.ApplyDecisionBlocked || preflight.Maintenance == nil || preflight.Maintenance.FailureCode != "UPMCTL_LIFECYCLE_SCHEDULING_STATE_UNSUPPORTED" || !containsString(preflight.Blockers, "UPMCTL_LIFECYCLE_SCHEDULING_STATE_UNSUPPORTED") {
		t.Fatalf("structured lifecycle preflight = %#v", preflight)
	}
	found := false
	for _, check := range preflight.Checks {
		if check.ID == readiness.CheckLifecycleTarget {
			found = check.Status == readiness.CheckFail && check.Code == readiness.CodeLifecycleScheduling
		}
	}
	if !found {
		t.Fatalf("lifecycle target check did not identify scheduling state: %#v", preflight.Checks)
	}
	assertReadOnlyCommands(t, fixture.commands)
	assertNoLifecycleMutationCommand(t, fixture.commands)
}

func TestBuildLifecycleOperationIntentBindsClosedWorkerWorkflow(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	now := time.Date(2026, 7, 21, 2, 3, 4, 0, time.UTC)
	plannerFixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	service := New(plannerFixture)
	service.kubectlExecutable = kubectlExecutable
	created, appErr := service.PlanVMRestart(context.Background(), workspace, workspace, "k8s-3", now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	deployment, appErr := service.DiscoverContext(workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	observed, err := service.vm.List(context.Background(), deployment, validation.Config)
	if err != nil {
		t.Fatal(err)
	}
	admitted, appErr := service.verifyLifecycleAdmission(context.Background(), deployment, validation.Config, created, observed)
	if appErr != nil {
		t.Fatal(appErr)
	}
	approved, err := approval.New(created, approval.Actor{Subject: "uid:1000", UID: "1000", Username: "operator", Hostname: "test-host"}, approval.Presence{Terminal: "/dev/tty", ChallengeDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, "restart approved for test", "req-lifecycle-approval", "test", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	claimAt := now.Add(2 * time.Minute)
	claim, err := admission.NewPlanClaim(created, approved, admission.ActorObservation{Subject: "uid:1000", UID: "1000", Username: "operator", Hostname: "test-host", Source: "application-service", AuthMethod: "internal-admission"}, admission.AdmissionBasis{PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved, EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch, CheckedAt: claimAt.Format(time.RFC3339Nano)}, &admission.LockFencing{LockID: "lock-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Token: 1}, claimAt)
	if err != nil {
		t.Fatal(err)
	}
	vagrant := lifecycleVagrantExecutable(t)
	service.vagrantExecutable = vagrant
	intent, err := service.buildLifecycleOperationIntent(deployment, created, approved, claim, observed, admitted.Target, admitted, ApplyRequest{RequestID: "req-lifecycle-apply", CLIVersion: "test"}, "lock-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1, claimAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := operation.ValidateIntegrity(intent); err != nil {
		t.Fatalf("ValidateIntegrity() = %v", err)
	}
	if intent.Action != upmplan.ActionVMRestart || intent.Target.InitialBootID != "boot-k8s-3" || intent.Executor.Kind != operation.ExecutorWorkflow || len(intent.Workflow) != 5 {
		t.Fatalf("lifecycle intent = %#v", intent)
	}
	wantCodes := []string{operation.StepCodeNodeCordon, operation.StepCodeNodeDrain, operation.StepCodeVMStopGraceful, operation.StepCodeVMStartNoProvision, operation.StepCodeNodeUncordon}
	for index, want := range wantCodes {
		if intent.Workflow[index].StepCode != want {
			t.Fatalf("workflow[%d] = %#v, want %q", index, intent.Workflow[index], want)
		}
	}
}

func TestBuildClusterOperationIntentBindsWholeEnvironmentAndFixedWorkflow(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	now := time.Date(2026, 7, 22, 5, 6, 7, 0, time.UTC)
	service := New(newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable))
	created, appErr := service.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterRestart, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	deployment, appErr := service.DiscoverContext(workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	observed, err := service.vm.List(context.Background(), deployment, validation.Config)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := approval.New(created, approval.Actor{Subject: "uid:1000", UID: "1000", Username: "operator", Hostname: "test-host"}, approval.Presence{Terminal: "/dev/tty", ChallengeDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, "cluster restart approved for test", "req-cluster-approval", "test", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	claimAt := now.Add(2 * time.Minute)
	claim, err := admission.NewPlanClaim(created, approved, admission.ActorObservation{Subject: "uid:1000", UID: "1000", Username: "operator", Hostname: "test-host", Source: "application-service", AuthMethod: "internal-admission"}, admission.AdmissionBasis{PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved, EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch, CheckedAt: claimAt.Format(time.RFC3339Nano)}, &admission.LockFencing{LockID: "lock-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Token: 1}, claimAt)
	if err != nil {
		t.Fatal(err)
	}
	service.vagrantExecutable = lifecycleVagrantExecutable(t)
	intent, err := service.buildClusterOperationIntent(deployment, created, approved, claim, observed, ApplyRequest{RequestID: "req-cluster-apply", CLIVersion: "test"}, "lock-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1, claimAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := operation.ValidateIntegrity(intent); err != nil {
		t.Fatalf("ValidateIntegrity(cluster) = %v", err)
	}
	if intent.Action != upmplan.ActionClusterRestart || intent.Target.Kind != "Cluster" || len(intent.Baseline.VMs) != 3 || len(intent.Workflow) != 6 || intent.Executor.ClusterBinding == nil {
		t.Fatalf("cluster intent = %#v", intent)
	}
	if intent.Workflow[0].Resource != "k8s-3" || intent.Workflow[2].Resource != "k8s-1" || intent.Workflow[3].Resource != "k8s-1" || intent.Workflow[5].Resource != "k8s-3" {
		t.Fatalf("cluster workflow order = %#v", intent.Workflow)
	}
}

func TestCanonicalRegularFilePreservesIdentityAndRejectsFinalSymlink(t *testing.T) {
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(directory, "admin.conf")
	if err := os.WriteFile(regular, []byte("apiVersion: v1\nkind: Config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	canonical, err := canonicalRegularFile(regular)
	if err != nil {
		t.Fatalf("canonicalRegularFile(regular) = %v", err)
	}
	info, err := os.Stat(regular)
	if err != nil {
		t.Fatal(err)
	}
	canonicalInfo, err := os.Stat(canonical)
	if err != nil || !os.SameFile(info, canonicalInfo) || !filepath.IsAbs(canonical) || filepath.Clean(canonical) != canonical {
		t.Fatalf("canonical regular file = %q, info=%v, err=%v", canonical, canonicalInfo, err)
	}

	link := filepath.Join(directory, "admin-link.conf")
	if err := os.Symlink(regular, link); err != nil {
		t.Fatal(err)
	}
	if _, err := canonicalRegularFile(link); err == nil {
		t.Fatal("canonicalRegularFile accepted a final symlink")
	}
	if _, err := canonicalRegularFile(filepath.Join(directory, "missing.conf")); err == nil {
		t.Fatal("canonicalRegularFile accepted a missing file")
	}
}

func TestPhase2b1PlanAuditAndPreflightRemainReadOnly(t *testing.T) {
	workspace, kubeconfig := managedPlanWorkspace(t)
	now := time.Date(2026, 7, 17, 5, 6, 7, 0, time.UTC)
	created, appErr := New(newPlanFixtureRunner(kubeconfig)).PlanVMStart(context.Background(), workspace, workspace, "k8s-3", now)
	if appErr != nil {
		t.Fatalf("PlanVMStart() error = %#v", appErr)
	}
	if created.Disposition != upmplan.DispositionActionRequired {
		t.Fatalf("Disposition = %q, want ACTION_REQUIRED", created.Disposition)
	}

	beforeAudit := snapshotTree(t, workspace)
	auditRunner := &countingRunner{}
	auditService := New(auditRunner)
	inspection, appErr := auditService.GetPlan(workspace, workspace, created.PlanID, now.Add(5*time.Minute))
	if appErr != nil {
		t.Fatalf("GetPlan() error = %#v", appErr)
	}
	if inspection.Plan.PlanID != created.PlanID || inspection.Expired || inspection.ExecutionAvailable {
		t.Fatalf("inspection = %#v", inspection)
	}
	validation, appErr := auditService.ValidatePlan(workspace, workspace, created.PlanID, now.Add(5*time.Minute))
	if appErr != nil {
		t.Fatalf("ValidatePlan() error = %#v", appErr)
	}
	if validation.ArtifactStatus != readiness.StateValid || validation.FreshnessStatus != readiness.FreshnessCurrent ||
		validation.EnvironmentBinding != readiness.BindingMatch || validation.ConfigBinding != readiness.BindingMatch ||
		validation.ManagedStateBinding != readiness.BindingMatch || validation.ObservedStateBinding != readiness.BindingNotChecked ||
		validation.ExecutionAvailable || len(validation.Blockers) != 0 {
		t.Fatalf("validation = %#v", validation)
	}
	if auditRunner.calls != 0 {
		t.Fatalf("plan get/validate runner calls = %d, want 0", auditRunner.calls)
	}
	if afterAudit := snapshotTree(t, workspace); !reflect.DeepEqual(afterAudit, beforeAudit) {
		t.Fatalf("plan get/validate changed workspace\nbefore: %#v\nafter:  %#v", beforeAudit, afterAudit)
	}

	preflightRunner := newPlanFixtureRunner(kubeconfig)
	preflight, appErr := New(preflightRunner).PreflightPlan(context.Background(), workspace, workspace, created.PlanID, func() time.Time {
		return now.Add(10 * time.Minute)
	})
	if appErr != nil {
		t.Fatalf("PreflightPlan() error = %#v", appErr)
	}
	if preflight.PreflightStatus != readiness.PreflightPassed || preflight.ApplyDecision != readiness.ApplyDecisionBlocked ||
		preflight.ExecutionAvailable || preflight.ApprovalStatus != readiness.ApprovalMissing {
		t.Fatalf("preflight decision = %#v", preflight)
	}
	if preflight.Basis.Config.Status != readiness.BasisMatch || preflight.Basis.ManagedState.Status != readiness.BasisMatch || preflight.Basis.ObservedState.Status != readiness.BasisMatch {
		t.Fatalf("preflight basis = %#v, want all MATCH", preflight.Basis)
	}
	if len(preflightRunner.commands) == 0 || len(preflightRunner.unexpected) != 0 {
		t.Fatalf("preflight commands/unexpected = %#v/%#v", preflightRunner.commands, preflightRunner.unexpected)
	}
	assertReadOnlyCommands(t, preflightRunner.commands)
	if afterPreflight := snapshotTree(t, workspace); !reflect.DeepEqual(afterPreflight, beforeAudit) {
		t.Fatalf("preflight changed workspace\nbefore: %#v\nafter:  %#v", beforeAudit, afterPreflight)
	}
	assertPhase2b1StateAbsent(t, workspace)
}

func TestReadStoredPlanMapsMissingPlansDirectoryToNotFound(t *testing.T) {
	workspace := managedWorkspace(t, false)
	planID := "plan-" + strings.Repeat("a", 64)

	_, appErr := readStoredPlan(workspace, planID)
	if appErr == nil || appErr.Code != "UPMCTL_PLAN_NOT_FOUND" || appErr.ExitCode != 3 {
		t.Fatalf("readStoredPlan() error = %#v, want UPMCTL_PLAN_NOT_FOUND with exit code 3", appErr)
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", "plans")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("readStoredPlan() created or changed the absent plans directory: %v", err)
	}
}

func TestPhase2b1PreflightReportsIndividualBasisDrift(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(*upmplan.Plan)
		basisState func(readiness.PreflightResult) string
		blocker    string
	}{
		{
			name: "config",
			mutate: func(candidate *upmplan.Plan) {
				candidate.Basis.ConfigDigest = alternateDigest(candidate.Basis.ConfigDigest)
			},
			basisState: func(result readiness.PreflightResult) string { return result.Basis.Config.Status },
			blocker:    readiness.CodeConfigDrift,
		},
		{
			name: "managed-state",
			mutate: func(candidate *upmplan.Plan) {
				candidate.Basis.ManagedStateDigest = alternateDigest(candidate.Basis.ManagedStateDigest)
			},
			basisState: func(result readiness.PreflightResult) string { return result.Basis.ManagedState.Status },
			blocker:    readiness.CodeManagedStateDrift,
		},
		{
			name: "observed-state",
			mutate: func(candidate *upmplan.Plan) {
				candidate.Basis.ObservedStateDigest = alternateDigest(candidate.Basis.ObservedStateDigest)
			},
			basisState: func(result readiness.PreflightResult) string { return result.Basis.ObservedState.Status },
			blocker:    readiness.CodeObservedStateDrift,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace, kubeconfig := managedPlanWorkspace(t)
			now := time.Date(2026, 7, 17, 6, 7, 8, 0, time.UTC)
			created, appErr := New(newPlanFixtureRunner(kubeconfig)).PlanVMStart(context.Background(), workspace, workspace, "k8s-3", now)
			if appErr != nil {
				t.Fatalf("PlanVMStart() error = %#v", appErr)
			}
			drifted := reidentifyPlan(t, created, test.mutate)
			if _, err := upmplan.NewStore(workspace).Save(drifted); err != nil {
				t.Fatalf("save drift fixture: %v", err)
			}
			before := snapshotTree(t, workspace)
			commandRunner := newPlanFixtureRunner(kubeconfig)
			result, appErr := New(commandRunner).PreflightPlan(context.Background(), workspace, workspace, drifted.PlanID, func() time.Time {
				return now.Add(5 * time.Minute)
			})
			if appErr != nil {
				t.Fatalf("PreflightPlan() error = %#v", appErr)
			}
			if result.PreflightStatus != readiness.PreflightBlocked || test.basisState(result) != readiness.BasisDrift || !containsString(result.Blockers, test.blocker) {
				t.Fatalf("preflight = %#v, want one %s basis drift", result, test.name)
			}
			matchCount := 0
			for _, status := range []string{result.Basis.Config.Status, result.Basis.ManagedState.Status, result.Basis.ObservedState.Status} {
				if status == readiness.BasisMatch {
					matchCount++
				}
			}
			if matchCount != 2 {
				t.Fatalf("basis = %#v, want exactly one DRIFT and two MATCH", result.Basis)
			}
			assertReadOnlyCommands(t, commandRunner.commands)
			if after := snapshotTree(t, workspace); !reflect.DeepEqual(after, before) {
				t.Fatalf("preflight drift check changed workspace\nbefore: %#v\nafter:  %#v", before, after)
			}
			assertPhase2b1StateAbsent(t, workspace)
		})
	}
}

func managedWorkspace(t *testing.T, unsafe bool) string {
	t.Helper()
	_, current, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repository := filepath.Clean(filepath.Join(filepath.Dir(current), "..", "..", ".."))
	configContents, err := os.ReadFile(filepath.Join(repository, "vagrant_setup_scripts", "vagrant-config", "nat_network-config.rb"))
	if err != nil {
		t.Fatal(err)
	}
	if unsafe {
		configContents = append(configContents, []byte("\nsystem(\"touch /tmp/unsafe\")\n")...)
	}
	workspace := realAppTempDir(t)
	vagrantfile := []byte("# trusted fixture\n")
	if err := os.WriteFile(filepath.Join(workspace, "Vagrantfile"), vagrantfile, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "vagrant"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "vagrant", "config.rb"), configContents, 0o600); err != nil {
		t.Fatal(err)
	}
	state := map[string]any{
		"apiVersion":    "upmctl.upm.io/v1alpha1",
		"kind":          "ManagedEnvironment",
		"environmentId": "env-test",
		"workspace":     workspace,
		"files": map[string]string{
			"Vagrantfile":       digest(vagrantfile),
			"vagrant/config.rb": digest(configContents),
		},
		"machines": map[string]string{
			"k8s-1": "11111111-1111-4111-8111-111111111111",
			"k8s-2": "22222222-2222-4222-8222-222222222222",
			"k8s-3": "33333333-3333-4333-8333-333333333333",
		},
		"adoption": managedTestAdoption(),
	}
	stateContents, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".upmctl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !unsafe {
		publishLegacyEnvironmentConfigFixture(t, workspace, "env-test", configContents)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".upmctl", "state.json"), stateContents, 0o600); err != nil {
		t.Fatal(err)
	}
	return workspace
}

func digest(contents []byte) string {
	value := sha256.Sum256(contents)
	return "sha256:" + hex.EncodeToString(value[:])
}

func managedPlanWorkspace(t *testing.T) (string, string) {
	t.Helper()
	_, current, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repository := filepath.Clean(filepath.Join(filepath.Dir(current), "..", "..", ".."))
	configContents, err := os.ReadFile(filepath.Join(repository, "vagrant_setup_scripts", "vagrant-config", "nat_network-config.rb"))
	if err != nil {
		t.Fatal(err)
	}
	configContents = []byte(strings.Replace(string(configContents), "$num_instances = 5", "$num_instances = 3", 1))
	workspace := realAppTempDir(t)
	vagrantfile := []byte("# trusted plan fixture\n")
	kubeconfigContents := []byte("apiVersion: v1\nkind: Config\n")
	kubeconfig := filepath.Join(workspace, "inventory", "sample", "artifacts", "admin.conf")
	for path, contents := range map[string][]byte{
		filepath.Join(workspace, "Vagrantfile"):          vagrantfile,
		filepath.Join(workspace, "vagrant", "config.rb"): configContents,
		kubeconfig: kubeconfigContents,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	machines := map[string]string{
		"k8s-1": "11111111-1111-4111-8111-111111111111",
		"k8s-2": "22222222-2222-4222-8222-222222222222",
		"k8s-3": "33333333-3333-4333-8333-333333333333",
	}
	for name, uuid := range machines {
		path := filepath.Join(workspace, ".vagrant", "machines", name, "libvirt", "id")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(uuid+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state := map[string]any{
		"apiVersion": "upmctl.upm.io/v1alpha1", "kind": "ManagedEnvironment",
		"environmentId": "env-plan-test", "workspace": workspace,
		"files": map[string]string{
			"Vagrantfile": digest(vagrantfile), "vagrant/config.rb": digest(configContents),
			"inventory/sample/artifacts/admin.conf": digest(kubeconfigContents),
		},
		"machines": machines,
		"adoption": managedTestAdoption(),
	}
	stateContents, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".upmctl"), 0o700); err != nil {
		t.Fatal(err)
	}
	publishLegacyEnvironmentConfigFixture(t, workspace, "env-plan-test", configContents)
	if err := os.WriteFile(filepath.Join(workspace, ".upmctl", "state.json"), stateContents, 0o600); err != nil {
		t.Fatal(err)
	}
	return workspace, kubeconfig
}

func publishLegacyEnvironmentConfigFixture(t *testing.T, workspace, environmentID string, configContents []byte) {
	t.Helper()
	path := filepath.Join(workspace, "vagrant", "config.rb")
	legacy := upmconfig.ParseFile(path)
	if !legacy.Safe || !legacy.Valid || !legacy.Complete {
		t.Fatalf("fixture legacy config invalid: %#v", legacy)
	}
	value, err := environmentConfigFromLegacy(environmentID, legacy.Config)
	if err != nil {
		t.Fatalf("convert legacy fixture config: %v", err)
	}
	if _, err := environmentconfig.PublishCanonical(environmentConfigPath(workspace), value); err != nil {
		t.Fatalf("publish typed fixture config: %v", err)
	}
}

func bindTestPlanEnvironmentConfig(t *testing.T, workspace string, plan *upmplan.Plan) {
	t.Helper()
	deployment, err := upmcontext.Discover(workspace, workspace)
	if err != nil {
		t.Fatalf("discover fixture deployment for typed Plan binding: %v", err)
	}
	if appErr := bindPlanEnvironmentConfig(deployment, plan); appErr != nil {
		t.Fatalf("bind typed fixture Plan: %#v", appErr)
	}
}

func setTestEnvironmentConfigNodeCount(t *testing.T, workspace string, count int) string {
	t.Helper()
	path := environmentConfigPath(workspace)
	value, err := environmentconfig.LoadSource(path)
	if err != nil {
		t.Fatalf("read fixture typed topology: %v", err)
	}
	oldDigest, err := value.Digest()
	if err != nil {
		t.Fatalf("digest fixture typed topology: %v", err)
	}
	updated := value
	updated.Spec.Topology.NodeCount = count
	normalized, err := environmentconfig.Normalize(updated)
	if err != nil {
		t.Fatalf("normalize fixture typed topology: %v", err)
	}
	digest, err := environmentconfig.ReplaceCanonical(path, oldDigest, normalized)
	if err != nil {
		t.Fatalf("replace fixture typed topology: %v", err)
	}
	return digest
}

func managedLifecyclePlanWorkspace(t *testing.T) (string, string) {
	t.Helper()
	workspace, kubeconfig := managedPlanWorkspace(t)
	inventoryPath := filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory")
	if err := os.WriteFile(inventoryPath, []byte(validLifecycleInventory()), 0o600); err != nil {
		t.Fatal(err)
	}
	return workspace, kubeconfig
}

func validLifecycleInventory() string {
	return `# Generated lifecycle fixture
k8s-1 ansible_host=192.168.100.101 ansible_user=vagrant
k8s-2 ansible_host=192.168.100.102 ansible_user=vagrant
k8s-3 ansible_host=192.168.100.103 ansible_user=vagrant

[etcd]
k8s-1
[kube_control_plane]
k8s-1
[kube_node]
k8s-1
k8s-2
k8s-3
[k8s_cluster:children]
kube_control_plane
kube_node
`
}

func managedTestAdoption() map[string]any {
	return map[string]any{
		"adoptedAt":     "2026-07-17T12:00:00Z",
		"actor":         map[string]any{"subject": "os-user:1000", "uid": "1000", "username": "operator", "hostname": "test-host", "source": "human-cli", "authMethod": "interactive-tty"},
		"humanPresence": map[string]any{"method": "typed-challenge", "terminal": "/dev/tty", "challengeDigest": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "confirmedAt": "2026-07-17T12:00:00Z"},
		"reason":        "test fixture adoption", "requestId": "req-app-test", "cliVersion": "0.1.0-test",
	}
}

func newPlanFixtureRunner(kubeconfig string) *planFixtureRunner {
	results := map[string]runner.Result{
		"vagrant [status --machine-readable]":                         {Stdout: "1,k8s-1,state,running\n2,k8s-2,state,running\n3,k8s-3,state,poweroff\n"},
		"virsh [--connect qemu:///system list --all --name]":          {Stdout: "fixture_k8s-1\nfixture_k8s-2\nfixture_k8s-3\n"},
		"kubectl [--kubeconfig " + kubeconfig + " get nodes -o json]": {Stdout: `{"items":[{"metadata":{"name":"k8s-1","uid":"node-uid-1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"k8s-2","uid":"node-uid-2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`},
	}
	uuids := map[int]string{1: "11111111-1111-4111-8111-111111111111", 2: "22222222-2222-4222-8222-222222222222", 3: "33333333-3333-4333-8333-333333333333"}
	for index := 1; index <= 3; index++ {
		name := fmt.Sprintf("k8s-%d", index)
		uuid := uuids[index]
		results["virsh [--connect qemu:///system domuuid fixture_"+name+"]"] = runner.Result{Stdout: uuid + "\n"}
		state := "running"
		if index == 3 {
			state = "shut off"
		}
		results["virsh [--connect qemu:///system domstate "+uuid+"]"] = runner.Result{Stdout: state + "\n"}
		results["virsh [--connect qemu:///system dominfo "+uuid+"]"] = runner.Result{Stdout: "Name: fixture_" + name + "\nCPU(s): 4\nMax memory: 4194304 KiB\n"}
		results["virsh [--connect qemu:///system domblklist "+uuid+" --details]"] = runner.Result{Stdout: "Type Device Target Source\n------------------------------------------------\nfile disk vda /var/lib/libvirt/images/" + name + ".img\n"}
		results["vagrant [ssh-config "+name+"]"] = runner.Result{Stdout: fmt.Sprintf("HostName 192.168.100.%d\nPort 22\n", 100+index)}
		if index != 3 {
			results["vagrant [ssh "+name+" -c true]"] = runner.Result{Started: true, ExitCode: 0}
		} else {
			results["vagrant [ssh "+name+" -c true]"] = runner.Result{Started: true, ExitCode: 255}
		}
	}
	return &planFixtureRunner{results: results}
}

func newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable string) *planFixtureRunner {
	fixture := newPlanFixtureRunner(kubeconfig)
	canonicalKubeconfig, err := filepath.EvalSymlinks(kubeconfig)
	if err != nil {
		panic(err)
	}
	canonicalKubeconfig = filepath.Clean(canonicalKubeconfig)
	fixture.results["vagrant [status --machine-readable]"] = runner.Result{Stdout: "1,k8s-1,state,running\n2,k8s-2,state,running\n3,k8s-3,state,running\n"}
	fixture.results["kubectl [--kubeconfig "+kubeconfig+" get nodes -o json]"] = runner.Result{Stdout: lifecycleNodeList()}
	fixture.results["virsh [--connect qemu:///system domstate 33333333-3333-4333-8333-333333333333]"] = runner.Result{Stdout: "running\n"}
	fixture.results["vagrant [ssh k8s-3 -c true]"] = runner.Result{Started: true, ExitCode: 0}

	queries := []struct {
		resource string
		allNS    bool
		payload  string
	}{
		{resource: "nodes", payload: lifecycleNodeList()},
		{resource: "pods", allNS: true, payload: emptyKubernetesList("v1", "PodList")},
		{resource: "poddisruptionbudgets.policy", allNS: true, payload: emptyKubernetesList("policy/v1", "PodDisruptionBudgetList")},
		{resource: "persistentvolumes", payload: emptyKubernetesList("v1", "PersistentVolumeList")},
		{resource: "persistentvolumeclaims", allNS: true, payload: emptyKubernetesList("v1", "PersistentVolumeClaimList")},
		{resource: "storageclasses.storage.k8s.io", payload: emptyKubernetesList("storage.k8s.io/v1", "StorageClassList")},
		{resource: "volumeattachments.storage.k8s.io", payload: emptyKubernetesList("storage.k8s.io/v1", "VolumeAttachmentList")},
	}
	for _, query := range queries {
		args := []string{"--kubeconfig", canonicalKubeconfig, "get", query.resource}
		if query.allNS {
			args = append(args, "--all-namespaces")
		}
		args = append(args, "-o", "json")
		fixture.results[kubectlExecutable+" "+fmt.Sprint(args)] = runner.Result{Started: true, ExitCode: 0, Stdout: query.payload}
		// Read-only VM observation invokes the literal kubectl command while
		// lifecycle admission binds a canonical executable. The environment
		// lock also canonicalizes the workspace before Apply re-observes it, so
		// the fixture models both command surfaces.
		fixture.results["kubectl "+fmt.Sprint(args)] = runner.Result{Started: true, ExitCode: 0, Stdout: query.payload}
	}
	return fixture
}

func replaceLifecycleNodePayload(fixture *planFixtureRunner, payload string) {
	for key, result := range fixture.results {
		if strings.Contains(key, "get nodes -o json") {
			result.Stdout = payload
			fixture.results[key] = result
		}
	}
}

func lifecycleKubectlExecutable(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubectl")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(canonical)
}

func lifecycleVagrantExecutable(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vagrant")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(canonical)
}

func lifecycleNodeList() string {
	return `{"apiVersion":"v1","kind":"NodeList","items":[
{"metadata":{"name":"k8s-1","uid":"node-uid-1","labels":{"node-role.kubernetes.io/control-plane":""}},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.100.101"}],"nodeInfo":{"bootID":"boot-k8s-1"}}},
{"metadata":{"name":"k8s-2","uid":"node-uid-2"},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.100.102"}],"nodeInfo":{"bootID":"boot-k8s-2"}}},
{"metadata":{"name":"k8s-3","uid":"node-uid-3"},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.100.103"}],"nodeInfo":{"bootID":"boot-k8s-3"}}}
]}`
}

func emptyKubernetesList(apiVersion, kind string) string {
	return fmt.Sprintf(`{"apiVersion":%q,"kind":%q,"items":[]}`, apiVersion, kind)
}

func assertNoExecutionFields(t *testing.T, contents []byte) {
	t.Helper()
	for _, field := range []string{"command", "shell", "executable", "argv", "sudo"} {
		if strings.Contains(string(contents), `"`+field+`"`) {
			t.Fatalf("plan JSON contains forbidden execution field %q: %s", field, contents)
		}
	}
}

func assertReadOnlyCommands(t *testing.T, commands []runner.Command) {
	t.Helper()
	for _, command := range commands {
		allowed := false
		switch command.Executable {
		case "vagrant":
			allowed = len(command.Args) >= 1 && (command.Args[0] == "status" || command.Args[0] == "ssh-config" ||
				(len(command.Args) == 4 && command.Args[0] == "ssh" && command.Args[2] == "-c" && command.Args[3] == "true"))
		case "virsh":
			allowed = len(command.Args) >= 3 && command.Args[0] == "--connect" && command.Args[1] == "qemu:///system" &&
				(command.Args[2] == "list" || command.Args[2] == "domuuid" || command.Args[2] == "domstate" || command.Args[2] == "dominfo" || command.Args[2] == "domblklist")
		case "kubectl":
			allowed = len(command.Args) >= 3 && command.Args[2] == "get"
		}
		if filepath.Base(command.Executable) == "kubectl" {
			allowed = len(command.Args) >= 3 && command.Args[2] == "get"
		}
		if !allowed {
			t.Fatalf("Plan generation executed a non-read-only command: %#v", command)
		}
	}
}

func lifecycleKubectlGetCount(commands []runner.Command, kubectlExecutable string) int {
	count := 0
	for _, command := range commands {
		if command.Executable == kubectlExecutable && len(command.Args) >= 3 && command.Args[2] == "get" {
			count++
		}
	}
	return count
}

func assertNoLifecycleMutationCommand(t *testing.T, commands []runner.Command) {
	t.Helper()
	for _, command := range commands {
		if len(command.Args) == 0 {
			continue
		}
		if command.Executable == "vagrant" && (command.Args[0] == "halt" || command.Args[0] == "up") {
			t.Fatalf("lifecycle planning invoked Vagrant mutation: %#v", command)
		}
		if filepath.Base(command.Executable) == "kubectl" && (command.Args[0] == "cordon" || command.Args[0] == "drain" || command.Args[0] == "uncordon") {
			t.Fatalf("lifecycle planning invoked Kubernetes mutation: %#v", command)
		}
	}
}

func assertLifecycleControlStateAbsent(t *testing.T, workspace string) {
	t.Helper()
	for _, name := range []string{"approvals", "admissions", "operations", "locks"} {
		path := filepath.Join(workspace, ".upmctl", name)
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("lifecycle planning unexpectedly created %s: %v", path, err)
		}
	}
}

func containsStepCode(steps []upmplan.Step, expected string) bool {
	for _, step := range steps {
		if step.Code == expected {
			return true
		}
	}
	return false
}

func reidentifyPlan(t *testing.T, candidate upmplan.Plan, mutate func(*upmplan.Plan)) upmplan.Plan {
	t.Helper()
	mutate(&candidate)
	digest, err := candidate.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	candidate.PlanDigest = digest
	planID, err := candidate.ExpectedID()
	if err != nil {
		t.Fatal(err)
	}
	candidate.PlanID = planID
	if err := upmplan.Validate(candidate); err != nil {
		t.Fatalf("drift fixture is invalid: %v", err)
	}
	return candidate
}

func alternateDigest(current string) string {
	candidate := "sha256:" + strings.Repeat("a", 64)
	if candidate == current {
		return "sha256:" + strings.Repeat("b", 64)
	}
	return candidate
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func snapshotTree(t *testing.T, root string) []string {
	t.Helper()
	var snapshot []string
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		record := fmt.Sprintf("%s|%s|%04o|%d", filepath.ToSlash(relative), info.Mode().Type(), info.Mode().Perm(), info.Size())
		if info.Mode().IsRegular() {
			contents, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			record += "|" + digest(contents)
		}
		snapshot = append(snapshot, record)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(snapshot)
	return snapshot
}

func assertPhase2b1StateAbsent(t *testing.T, workspace string) {
	t.Helper()
	for _, name := range []string{"operations", "approvals", "locks"} {
		path := filepath.Join(workspace, ".upmctl", name)
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("Phase 2b1 unexpectedly created %s: %v", path, err)
		}
	}
}
