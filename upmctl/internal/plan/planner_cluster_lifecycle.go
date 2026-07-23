package plan

import (
	"fmt"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/clusterlifecycle"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

// ClusterLifecycleInput is the immutable, already-safe input boundary for the
// Phase 3c planner. Application code must still establish Managed Environment
// trust and fresh VM observations before it can construct this value.
type ClusterLifecycleInput struct {
	EnvironmentID, ConfigDigest, ManagedStateDigest, ObservedStateDigest string
	Topology                                                             topology.Binding
	Action                                                               string
	PowerState                                                           string
	Now                                                                  time.Time
}

// NewClusterLifecycle constructs the R3 Plan shape from a validated fixed M1
// topology. It deliberately does not observe or mutate an environment.
func NewClusterLifecycle(input ClusterLifecycleInput) (Plan, error) {
	if input.Action != ActionClusterStart && input.Action != ActionClusterStop && input.Action != ActionClusterRestart {
		return Plan{}, fmt.Errorf("unsupported cluster lifecycle action %q", input.Action)
	}
	if input.Now.IsZero() || input.PowerState == "" || !digestPattern.MatchString(input.ConfigDigest) || !digestPattern.MatchString(input.ManagedStateDigest) || !digestPattern.MatchString(input.ObservedStateDigest) {
		return Plan{}, fmt.Errorf("cluster lifecycle basis is invalid")
	}
	if err := topology.Validate(input.Topology); err != nil {
		return Plan{}, fmt.Errorf("cluster topology: %w", err)
	}
	workflow, err := clusterlifecycle.Workflow(input.Action, input.Topology)
	if err != nil {
		return Plan{}, err
	}
	resources, steps := make([]string, 0, len(workflow)-1), make([]Step, 0, len(workflow))
	for _, item := range workflow {
		postconditions := []string{"bound VM identity reaches the required lifecycle state before the next step"}
		if item.Code == clusterlifecycle.StepRevalidate {
			postconditions = []string{"fixed inventory topology and all bound identities remain unchanged"}
		} else {
			resources = append(resources, item.Resource)
		}
		steps = append(steps, Step{ID: item.ID, Code: item.Code, Resource: item.Resource, Postconditions: postconditions, AcceptanceRefs: []string{"AC-M1-CLUSTER-001", "AC-M1-CLUSTER-002", "AC-M1-CLUSTER-003"}})
	}
	created := input.Now.UTC()
	plan := Plan{APIVersion: APIVersion, Kind: Kind, EnvironmentID: input.EnvironmentID, Action: input.Action, Disposition: DispositionActionRequired, CreatedAt: created.Format(time.RFC3339Nano), ExpiresAt: created.Add(DefaultTTL).Format(time.RFC3339Nano), RiskLevel: "R3", Basis: Basis{ConfigDigest: input.ConfigDigest, ManagedStateDigest: input.ManagedStateDigest, ObservedStateDigest: input.ObservedStateDigest, InventoryDigest: input.Topology.InventoryDigest}, Target: Target{Kind: "Cluster", Name: "cluster"}, AffectedResources: resources, Preconditions: []string{"MANAGED_ENVIRONMENT_VALID", "M1_FIXED_CLUSTER_TOPOLOGY", "ALL_CLUSTER_IDENTITIES_BOUND", "NO_CONCURRENT_OPERATION"}, Blockers: []string{}, RejectionConditions: []string{"CLUSTER_TOPOLOGY_UNSUPPORTED", "CLUSTER_STATE_NOT_UNIFORM", "CLUSTER_IDENTITY_DRIFT", "CONCURRENT_OPERATION"}, IrreversibleActions: []string{"full cluster availability interruption"}, DataImpact: []string{"all workloads become unavailable during cluster stop/restart"}, ExpectedDisruption: []string{"full cluster interruption"}, ApprovalScope: input.Action + ":cluster", AcceptanceRefs: []string{"AC-M1-CLUSTER-001", "AC-M1-CLUSTER-002", "AC-M1-CLUSTER-003"}, Steps: steps}
	if input.Action == ActionClusterStop && input.PowerState == "STOPPED" {
		plan.Disposition, plan.RiskLevel, plan.ApprovalScope, plan.Steps, plan.AffectedResources, plan.Basis.InventoryDigest = DispositionNoop, "R0", "none", []Step{}, []string{}, ""
	} else if (input.Action == ActionClusterStop && input.PowerState != "RUNNING") || (input.Action == ActionClusterStart && input.PowerState != "STOPPED") || (input.Action == ActionClusterRestart && input.PowerState != "RUNNING") {
		plan.Disposition, plan.RiskLevel, plan.ApprovalScope, plan.Steps, plan.AffectedResources, plan.Basis.InventoryDigest = DispositionBlocked, "R0", "none", []Step{}, []string{}, ""
		plan.Blockers = []string{"CLUSTER_STATE_NOT_UNIFORM"}
	}
	digest, err := plan.ExpectedDigest()
	if err != nil {
		return Plan{}, err
	}
	plan.PlanDigest = digest
	plan.PlanID, err = plan.ExpectedID()
	if err != nil {
		return Plan{}, err
	}
	if err := Validate(plan); err != nil {
		return Plan{}, err
	}
	return plan, nil
}
