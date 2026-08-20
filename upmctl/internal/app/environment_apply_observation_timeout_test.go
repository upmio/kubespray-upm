package app

import (
	"context"
	"errors"
	"testing"
	"time"

	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

type kubernetesDeadlineRunner struct {
	kubectlCalls int
	unbounded    int
	deadlines    []time.Duration
}

func (r *kubernetesDeadlineRunner) Run(ctx context.Context, command runner.Command) (runner.Result, error) {
	switch command.Executable {
	case "/test/kubectl":
		r.kubectlCalls++
		deadline, ok := ctx.Deadline()
		if !ok {
			r.unbounded++
		} else {
			r.deadlines = append(r.deadlines, time.Until(deadline))
		}
		return runner.Result{Started: true, ExitCode: 1}, errors.New("test: Kubernetes API unavailable")
	case "/test/vagrant":
		return runner.Result{Started: true, ExitCode: 0, Stdout: "0,k8s-1,state,not_created\n0,k8s-2,state,not_created\n0,k8s-3,state,not_created\n"}, nil
	case "/test/virsh":
		return runner.Result{Started: true, ExitCode: 0}, nil
	default:
		return runner.Result{Started: true, ExitCode: 0}, nil
	}
}

func TestClusterDestroyBoundsEveryKubernetesObservation(t *testing.T) {
	fixture := newFailedDeployResidualDestroyFixture(t)
	deadlineRunner := &kubernetesDeadlineRunner{}
	productionObserver := vm.NewServiceWithExecutables(deadlineRunner, "/test/vagrant", "/test/virsh", "/test/kubectl")
	fixtureObserver := fixture.service.observe
	fixture.service.observe = func(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config) (vm.List, error) {
		if _, err := productionObserver.List(ctx, deployment, config); err != nil {
			return vm.List{}, err
		}
		return fixtureObserver(ctx, deployment, config)
	}

	result, appErr := fixture.service.ApplyPlan(
		context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "destroy-kubernetes-observation-timeout", CLIVersion: "0.1.2-test"},
		fixedClock(fixture.now.Add(3*time.Minute)),
	)
	if appErr != nil {
		t.Fatalf("ApplyPlan() unexpected functional error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" {
		t.Fatalf("ApplyPlan() status = %q, want SUCCEEDED", result.Operation.Status)
	}
	if deadlineRunner.kubectlCalls != 6 {
		t.Fatalf("kubectl observation calls = %d, want 6 fresh safety observations", deadlineRunner.kubectlCalls)
	}
	if deadlineRunner.unbounded != 0 || len(deadlineRunner.deadlines) != deadlineRunner.kubectlCalls {
		t.Fatalf("unbounded kubectl observations = %d, bounded deadlines = %d, calls = %d", deadlineRunner.unbounded, len(deadlineRunner.deadlines), deadlineRunner.kubectlCalls)
	}
	for i, deadline := range deadlineRunner.deadlines {
		if deadline <= 0 || deadline > 31*time.Second {
			t.Fatalf("kubectl observation %d deadline = %s, want (0, 31s]", i+1, deadline)
		}
	}
}
