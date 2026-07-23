package plan

import (
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

func TestValidateActionContractAcceptsGeneratedPlan(t *testing.T) {
	created, err := NewVMStart(VMStartInput{
		EnvironmentID: "env", ConfigDigest: testDigest, ManagedStateDigest: testDigest, ObservedStateDigest: testDigest,
		Observed: observedWithStoppedWorker(), Node: "k8s-3", Now: time.Date(2026, 7, 17, 5, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateActionContract(created); err != nil {
		t.Fatalf("ValidateActionContract() error = %v", err)
	}
}

func TestValidateActionContractRejectsRecomputedUnknownStep(t *testing.T) {
	created, err := NewVMStart(VMStartInput{
		EnvironmentID: "env", ConfigDigest: testDigest, ManagedStateDigest: testDigest, ObservedStateDigest: testDigest,
		Observed: observedWithStoppedWorker(), Node: "k8s-3", Now: time.Date(2026, 7, 17, 5, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	created.Steps[1].Code = "ARBITRARY_ACTION"
	created.PlanDigest, err = created.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	// A caller that also recomputes the instance ID can make the artifact
	// internally self-consistent, but cannot expand the binary's action allowlist.
	created.PlanID, err = created.ExpectedID()
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(created); err != nil {
		t.Fatalf("artifact should remain structurally self-consistent: %v", err)
	}
	if err := ValidateActionContract(created); err == nil {
		t.Fatal("ValidateActionContract() accepted an unknown step code")
	}
}

func TestValidateActionContractAcceptsGeneratedM1StopAndRestartPlans(t *testing.T) {
	for _, action := range []string{ActionVMStop, ActionVMRestart} {
		t.Run(action, func(t *testing.T) {
			input := lifecycleInput(t, false)
			var (
				created Plan
				err     error
			)
			if action == ActionVMStop {
				created, err = NewVMStop(input)
			} else {
				created, err = NewVMRestart(input)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateActionContract(created); err != nil {
				t.Fatalf("ValidateActionContract() = %v", err)
			}
			created.Steps[0].Code = "ARBITRARY_ACTION"
			created.PlanDigest, err = created.ExpectedDigest()
			if err != nil {
				t.Fatal(err)
			}
			created.PlanID, err = created.ExpectedID()
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateActionContract(created); err == nil {
				t.Fatal("ValidateActionContract() accepted recomputed action expansion")
			}
		})
	}
}

func TestValidateActionContractRejectsClusterSequenceReordering(t *testing.T) {
	created, err := NewClusterLifecycle(ClusterLifecycleInput{
		EnvironmentID: "env", ConfigDigest: testDigest, ManagedStateDigest: testDigest, ObservedStateDigest: testDigest,
		Action: ActionClusterRestart, PowerState: "RUNNING", Now: time.Date(2026, 7, 22, 4, 0, 0, 0, time.UTC),
		Topology: topology.Binding{InventoryDigest: testDigest, Nodes: []topology.Node{
			{Name: "k8s-1", Role: topology.RolePrimary}, {Name: "k8s-2", Role: topology.RoleService}, {Name: "k8s-3", Role: topology.RoleWorker},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateActionContract(created); err != nil {
		t.Fatalf("generated cluster Plan rejected: %v", err)
	}
	created.Steps[1], created.Steps[2] = created.Steps[2], created.Steps[1]
	created.PlanDigest, err = created.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	created.PlanID, err = created.ExpectedID()
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(created); err != nil {
		t.Fatalf("reordered Plan should remain structural: %v", err)
	}
	if err := ValidateActionContract(created); err == nil {
		t.Fatal("ValidateActionContract() accepted reordered cluster Plan")
	}
}
