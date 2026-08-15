package app

import (
	"context"
	"strings"
	"testing"

	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
)

func TestRecoverAddFreshDisruptionMustMatchImmutablePlanDigest(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	commandRunner := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	service := New(commandRunner)
	service.kubectlExecutable = kubectlExecutable
	observed := environmentHealthyList(workspace, 3)
	target := &observed.Machines[2]
	target.Identity.KubernetesNodeUID = "node-uid-3"
	target.Kubernetes.UID = "node-uid-3"
	runtime := environmentRuntime{Deployment: upmcontext.Deployment{Workspace: workspace, Kubeconfig: kubeconfig}, Observed: observed}

	planned, appErr := service.observeNodeAddRecoveryDisruption(context.Background(), runtime, "k8s-3")
	if appErr != nil {
		t.Fatalf("Plan disruption observation = %#v", appErr)
	}
	if appErr := service.verifyNodeAddRecoveryDisruptionDigest(context.Background(), runtime, "k8s-3", planned.Digest); appErr != nil {
		t.Fatalf("matching fresh disruption = %#v", appErr)
	}
	wrongDigest := "sha256:" + strings.Repeat("f", 64)
	if appErr := service.verifyNodeAddRecoveryDisruptionDigest(context.Background(), runtime, "k8s-3", wrongDigest); appErr == nil || appErr.Code != "UPMCTL_RECOVERY_DISRUPTION_DRIFT" {
		t.Fatalf("drifted fresh disruption = %#v", appErr)
	}
}
