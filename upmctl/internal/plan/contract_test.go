package plan

import (
	"fmt"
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

func TestReadableActionContractAcceptsOnlyCurrentOrExactHistoricalNodeAdd(t *testing.T) {
	current, err := NewNodeAdd(environmentMutationInput(time.Date(2026, 8, 20, 1, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateReadableActionContract(current); err != nil {
		t.Fatalf("current Plan was not readable: %v", err)
	}

	historical := historicalNodeAddPlan(t)
	if !IsHistoricalNodeAddContract(historical) {
		t.Fatal("exact historical four-step node.add Plan was not recognized")
	}
	if err := ValidateReadableActionContract(historical); err != nil {
		t.Fatalf("historical Plan was not readable: %v", err)
	}
	if err := ValidateActionContract(historical); err == nil {
		t.Fatal("historical Plan passed the current executable contract")
	}

	tests := []struct {
		name   string
		mutate func(*Plan)
	}{
		{name: "unknown workflow", mutate: func(value *Plan) { value.Steps[1].Code = "LEGACY_UNKNOWN_BOUNDARY" }},
		{name: "nonhistorical step identity", mutate: func(value *Plan) { value.Steps[1].ID = "node.add-03" }},
		{name: "nonhistorical postcondition", mutate: func(value *Plan) { value.Steps[1].Postconditions = []string{"some other condition"} }},
		{name: "nonhistorical rejection contract", mutate: func(value *Plan) { value.RejectionConditions = []string{"CONFIG_DRIFT"} }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := historical
			candidate.Steps = append([]Step(nil), historical.Steps...)
			candidate.RejectionConditions = append([]string(nil), historical.RejectionConditions...)
			test.mutate(&candidate)
			candidate.PlanDigest, err = candidate.ExpectedDigest()
			if err != nil {
				t.Fatal(err)
			}
			candidate.PlanID, err = candidate.ExpectedID()
			if err != nil {
				t.Fatal(err)
			}
			if err := Validate(candidate); err != nil {
				t.Fatalf("candidate should remain digest-valid: %v", err)
			}
			if err := ValidateReadableActionContract(candidate); err == nil {
				t.Fatal("readable contract accepted a nonhistorical workflow")
			}
		})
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

func historicalNodeAddPlan(t *testing.T) Plan {
	t.Helper()
	candidate, err := NewNodeAdd(environmentMutationInput(time.Date(2026, 8, 20, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	candidate.Steps = []Step{candidate.Steps[0], candidate.Steps[2], candidate.Steps[3], candidate.Steps[4]}
	candidate.RiskLevel = "R2"
	for index := range candidate.Steps {
		candidate.Steps[index].ID = fmt.Sprintf("node.add-%02d", index+1)
	}
	candidate.PlanDigest, err = candidate.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	candidate.PlanID, err = candidate.ExpectedID()
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(candidate); err != nil {
		t.Fatalf("historical test Plan is invalid: %v", err)
	}
	return candidate
}
