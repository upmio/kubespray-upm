package app

import (
	"context"
	"strings"
	"testing"
	"time"

	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
)

func TestVerifyLifecycleAdmissionRequiresBootIDForStop(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	now := time.Date(2026, 7, 21, 3, 4, 5, 0, time.UTC)

	plannerFixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	planner := New(plannerFixture)
	planner.kubectlExecutable = kubectlExecutable
	candidate, appErr := planner.PlanVMStop(context.Background(), workspace, workspace, "k8s-3", now)
	if appErr != nil {
		t.Fatalf("PlanVMStop() error = %#v", appErr)
	}

	fixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	replaceLifecycleNodePayload(fixture, strings.Replace(lifecycleNodeList(), `"bootID":"boot-k8s-3"`, `"bootID":""`, 1))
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

	if _, appErr := service.verifyLifecycleAdmission(context.Background(), deployment, validation.Config, candidate, observed); appErr == nil || appErr.Code != "UPMCTL_LIFECYCLE_BOOT_ID_UNAVAILABLE" {
		t.Fatalf("verifyLifecycleAdmission() error = %#v, want UPMCTL_LIFECYCLE_BOOT_ID_UNAVAILABLE", appErr)
	}
	if got := lifecycleKubectlGetCount(fixture.commands, kubectlExecutable); got != 0 {
		t.Fatalf("missing boot ID reached %d disruption queries, want 0", got)
	}
	assertReadOnlyCommands(t, fixture.commands)
	assertNoLifecycleMutationCommand(t, fixture.commands)
}

func TestPhase3aOrdinaryWorkerNameUsesExactAllowList(t *testing.T) {
	for name, want := range map[string]bool{
		"k8s-3":  true,
		"k8s-4":  true,
		"k8s-8":  true,
		"k8s-1":  false,
		"k8s-2":  false,
		"k8s-30": false,
		"k8s-4x": false,
		"worker": false,
	} {
		if got := phase3aOrdinaryWorkerName(name); got != want {
			t.Errorf("phase3aOrdinaryWorkerName(%q) = %t, want %t", name, got, want)
		}
	}
}
