package readiness

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

const (
	testConfigDigest   = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testManagedDigest  = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testObservedDigest = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func TestBuildInspectionHonorsExpiryBoundary(t *testing.T) {
	candidate := validPlan(t)
	expiresAt := mustTime(t, candidate.ExpiresAt)

	before, err := BuildInspection(candidate, expiresAt.Add(-time.Nanosecond))
	if err != nil {
		t.Fatal(err)
	}
	if before.Expired || before.ExecutionAvailable {
		t.Fatalf("inspection before expiry = %#v", before)
	}
	if before.APIVersion != APIVersion || before.Kind != KindPlanInspection || !reflect.DeepEqual(before.Plan, candidate) {
		t.Fatalf("inspection identity or embedded plan is wrong: %#v", before)
	}

	atBoundary, err := BuildInspection(candidate, expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	if !atBoundary.Expired || atBoundary.CheckedAt != candidate.ExpiresAt {
		t.Fatalf("inspection at expiry = %#v", atBoundary)
	}
}

func TestBuildInspectionRejectsInvalidArtifactAndZeroTime(t *testing.T) {
	candidate := validPlan(t)
	if _, err := BuildInspection(candidate, time.Time{}); err == nil {
		t.Fatal("BuildInspection accepted zero checkedAt")
	}
	candidate.PlanDigest = testConfigDigest
	if _, err := BuildInspection(candidate, time.Now()); err == nil || !strings.Contains(err.Error(), "planDigest") {
		t.Fatalf("BuildInspection invalid plan error = %v", err)
	}
}

func TestHistoricalFourStepNodeAddRemainsInspectableButItsActionContractIsStale(t *testing.T) {
	candidate := historicalNodeAddPlan(t)
	if _, err := BuildInspection(candidate, mustTime(t, "2026-07-17T00:10:00Z")); err != nil {
		t.Fatalf("historical intact Plan was not inspectable: %v", err)
	}
	validation := BuildValidation(ValidationInput{Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate)})
	if validation.ArtifactStatus != StateValid || validation.FreshnessStatus != FreshnessCurrent || validation.ExecutionAvailable || !reflect.DeepEqual(validation.Blockers, []string{CodePlanContractStale}) {
		t.Fatalf("historical Plan validation = %#v", validation)
	}
	preflight := BuildPreflight(PreflightInput{Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate), ExecutorAvailable: true, ApprovalStatus: ApprovalMissing})
	if preflight.PreflightStatus != PreflightBlocked || !slices.Contains(preflight.Blockers, CodePlanContractStale) || preflight.ApplyDecision != ApplyDecisionBlocked || preflight.ExecutionAvailable {
		t.Fatalf("historical Plan preflight = %#v", preflight)
	}
}

func TestBuildInspectionRejectsOtherDigestValidUnknownWorkflows(t *testing.T) {
	candidate := validPlan(t)
	candidate.Steps[0].Code = "LEGACY_VM_START_BOUNDARY"
	var err error
	candidate.PlanDigest, err = candidate.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	candidate.PlanID, err = candidate.ExpectedID()
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Validate(candidate); err != nil {
		t.Fatalf("unknown workflow should remain digest-valid: %v", err)
	}
	if _, err := BuildInspection(candidate, mustTime(t, "2026-07-17T00:10:00Z")); err == nil {
		t.Fatal("BuildInspection accepted an unknown workflow")
	}
}

func TestBuildValidationMatchesFrozenContract(t *testing.T) {
	candidate := validPlan(t)
	got := BuildValidation(ValidationInput{
		Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate),
	})

	if got.APIVersion != APIVersion || got.Kind != KindPlanValidation || got.ArtifactStatus != StateValid {
		t.Fatalf("validation identity = %#v", got)
	}
	if got.FreshnessStatus != FreshnessCurrent || got.EnvironmentBinding != BindingMatch || got.ConfigBinding != BindingMatch || got.ManagedStateBinding != BindingMatch {
		t.Fatalf("validation statuses = %#v", got)
	}
	if got.ObservedStateBinding != BindingNotChecked || got.ExecutionAvailable {
		t.Fatalf("validation exceeded read-only boundary: %#v", got)
	}
	want := []string{}
	if !reflect.DeepEqual(got.Blockers, want) {
		t.Fatalf("Blockers = %v, want %v", got.Blockers, want)
	}
}

func TestBuildValidationReportsExpiredMismatchInvalidAndUnavailableInStableOrder(t *testing.T) {
	candidate := validPlan(t)
	current := CurrentState{
		EnvironmentID:      "other",
		ConfigDigest:       "not-a-digest",
		ConfigStatus:       StateInvalid,
		ManagedStateStatus: StateUnavailable,
	}
	got := BuildValidation(ValidationInput{Plan: candidate, Now: mustTime(t, candidate.ExpiresAt), Current: current})
	if got.FreshnessStatus != FreshnessExpired || got.EnvironmentBinding != BindingMismatch || got.ConfigBinding != BindingInvalid || got.ManagedStateBinding != BindingUnknown {
		t.Fatalf("validation statuses = %#v", got)
	}
	want := []string{
		CodePlanExpired, CodeEnvironmentMismatch, CodeConfigInvalid, CodeManagedStateUnavailable,
	}
	if !reflect.DeepEqual(got.Blockers, want) {
		t.Fatalf("Blockers = %v, want %v", got.Blockers, want)
	}
	for attempt := 0; attempt < 10; attempt++ {
		again := BuildValidation(ValidationInput{Plan: candidate, Now: mustTime(t, candidate.ExpiresAt), Current: current})
		if !reflect.DeepEqual(again.Blockers, want) {
			t.Fatalf("attempt %d Blockers = %v", attempt, again.Blockers)
		}
	}
}

func TestBuildValidationTreatsFuturePlanAndUnknownEnvironmentAsInvalid(t *testing.T) {
	candidate := validPlan(t)
	current := matchingCurrent(candidate)
	current.EnvironmentID = ""
	got := BuildValidation(ValidationInput{Plan: candidate, Now: mustTime(t, "2026-07-16T23:59:59Z"), Current: current})
	if got.FreshnessStatus != FreshnessInvalid || got.EnvironmentBinding != BindingUnknown {
		t.Fatalf("validation = %#v", got)
	}
}

func TestBuildPreflightPassesReadOnlyChecksButBlocksWithoutExecutionCapabilities(t *testing.T) {
	candidate := validPlan(t)
	got := BuildPreflight(PreflightInput{
		Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate),
	})

	if got.PreflightStatus != PreflightPassed || got.ApplyDecision != ApplyDecisionBlocked || got.ExecutionAvailable || got.ApprovalStatus != ApprovalMissing {
		t.Fatalf("preflight capability boundary = %#v", got)
	}
	if got.Basis.Config.Status != BasisMatch || got.Basis.ManagedState.Status != BasisMatch || got.Basis.ObservedState.Status != BasisMatch {
		t.Fatalf("Basis = %#v", got.Basis)
	}
	wantIDs := []string{
		CheckPlanIntegrity, CheckPlanTimeValid, CheckEnvironmentMatch, CheckConfigMatch,
		CheckManagedStateMatch, CheckObservationSafe, CheckObservedStateMatch,
		CheckExecutorCapability, CheckConcurrencyControl, CheckApprovalSubsystem,
	}
	if len(got.Checks) != 10 {
		t.Fatalf("len(Checks) = %d", len(got.Checks))
	}
	for index, id := range wantIDs {
		if got.Checks[index].ID != id {
			t.Fatalf("Checks[%d].ID = %q, want %q", index, got.Checks[index].ID, id)
		}
		wantStatus := CheckPass
		if index >= 7 {
			wantStatus = CheckFail
		}
		if got.Checks[index].Status != wantStatus || got.Checks[index].Code == "" || got.Checks[index].Message == "" {
			t.Fatalf("Checks[%d] = %#v, want status %s and populated code/message", index, got.Checks[index], wantStatus)
		}
	}
	wantBlockers := []string{CodeExecutorUnavailable, CodeConcurrencyUnavailable, CodeApprovalMissing}
	if !reflect.DeepEqual(got.Blockers, wantBlockers) {
		t.Fatalf("Blockers = %v, want %v", got.Blockers, wantBlockers)
	}
}

func TestBuildPreflightBasisStatusesAndBlockerOrder(t *testing.T) {
	candidate := validPlan(t)
	current := CurrentState{
		EnvironmentID:       "other",
		ConfigDigest:        testObservedDigest,
		ConfigStatus:        StateValid,
		ManagedStateDigest:  "invalid",
		ManagedStateStatus:  StateInvalid,
		ObservedStateStatus: StateUnavailable,
		ObservedStateSafe:   false,
	}
	got := BuildPreflight(PreflightInput{Plan: candidate, Now: mustTime(t, candidate.ExpiresAt), Current: current})
	if got.PreflightStatus != PreflightBlocked {
		t.Fatalf("PreflightStatus = %q", got.PreflightStatus)
	}
	if got.Basis.Config.Status != BasisDrift || got.Basis.ManagedState.Status != BasisInvalid || got.Basis.ObservedState.Status != BasisUnavailable || got.Basis.ObservedState.Current != nil {
		t.Fatalf("Basis = %#v", got.Basis)
	}
	want := []string{
		CodePlanExpired, CodeEnvironmentMismatch, CodeConfigDrift, CodeManagedStateInvalid,
		CodeObservedStateUnavailable, CodeExecutorUnavailable,
		CodeConcurrencyUnavailable, CodeApprovalMissing,
	}
	if !reflect.DeepEqual(got.Blockers, want) {
		t.Fatalf("Blockers = %v, want %v", got.Blockers, want)
	}
}

func TestBuildPreflightInvalidArtifactSkipsDependentChecks(t *testing.T) {
	candidate := validPlan(t)
	candidate.PlanDigest = testConfigDigest
	got := BuildPreflight(PreflightInput{Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate)})
	if got.PreflightStatus != PreflightBlocked || len(got.Checks) != 10 {
		t.Fatalf("invalid artifact preflight = %#v", got)
	}
	if got.Checks[0].Status != CheckFail {
		t.Fatalf("integrity check = %#v", got.Checks[0])
	}
	for index := 1; index < 7; index++ {
		if got.Checks[index].Status != CheckSkipped {
			t.Fatalf("Checks[%d] = %#v, want SKIPPED", index, got.Checks[index])
		}
	}
	want := []string{CodePlanTampered, CodeExecutorUnavailable, CodeConcurrencyUnavailable, CodeApprovalInvalid}
	if !reflect.DeepEqual(got.Blockers, want) {
		t.Fatalf("Blockers = %v, want %v", got.Blockers, want)
	}
}

func TestBuildPreflightReportsApprovalStatesWithoutCapabilities(t *testing.T) {
	candidate := validPlan(t)
	for _, status := range []string{ApprovalMissing, ApprovalApproved, ApprovalClaimed, ApprovalRevoked, ApprovalExpired, ApprovalInvalid} {
		t.Run(status, func(t *testing.T) {
			got := BuildPreflight(PreflightInput{
				Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"),
				Current: matchingCurrent(candidate), ApprovalStatus: status,
			})
			if got.ApprovalStatus != status || got.ApplyDecision != ApplyDecisionBlocked || got.ExecutionAvailable {
				t.Fatalf("approval boundary = %#v", got)
			}
			approvalCheck := got.Checks[len(got.Checks)-1]
			if status == ApprovalApproved {
				if approvalCheck.Status != CheckPass || approvalCheck.Code != CodeCheckPassed {
					t.Fatalf("approved check = %#v", approvalCheck)
				}
			} else if approvalCheck.Status != CheckFail {
				t.Fatalf("%s check = %#v", status, approvalCheck)
			}
		})
	}
}

func TestBuildPreflightReturnsReadyOnlyForApprovedExecutablePlan(t *testing.T) {
	candidate := validPlan(t)
	got := BuildPreflight(PreflightInput{
		Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate),
		ApprovalStatus: ApprovalApproved, ExecutorAvailable: true, ConcurrencyAvailable: true,
	})
	if got.PreflightStatus != PreflightPassed || got.ApplyDecision != ApplyDecisionReady || !got.ExecutionAvailable || got.AdmissionStatus != "OPEN" {
		t.Fatalf("BuildPreflight() = %#v, want executable READY result", got)
	}
	if len(got.Blockers) != 0 {
		t.Fatalf("blockers = %#v, want none", got.Blockers)
	}
}

func TestBuildPreflightReturnsReadyForApprovedExecutableLifecyclePlans(t *testing.T) {
	for _, action := range []string{plan.ActionVMStop, plan.ActionVMRestart} {
		t.Run(action, func(t *testing.T) {
			candidate := validLifecyclePlan(t, action)
			got := BuildPreflight(PreflightInput{
				Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate),
				ApprovalStatus: ApprovalApproved, ExecutorAvailable: true, ConcurrencyAvailable: true, AdmissionStatus: "OPEN",
				Maintenance: matchingLifecycleMaintenance(candidate),
			})

			if got.PreflightStatus != PreflightPassed || got.ApplyDecision != ApplyDecisionReady || !got.ExecutionAvailable {
				t.Fatalf("executable lifecycle preflight = %#v", got)
			}
			if got.ApprovalStatus != ApprovalApproved || got.AdmissionStatus != "OPEN" || got.OperationStatus != nil {
				t.Fatalf("lifecycle approval/admission projection = %#v", got)
			}
			var executorCheck PreflightCheck
			for _, check := range got.Checks {
				if check.ID == CheckExecutorCapability {
					executorCheck = check
					break
				}
			}
			if executorCheck.ID != CheckExecutorCapability || executorCheck.Status != CheckPass || executorCheck.Code != CodeCheckPassed {
				t.Fatalf("executor capability check = %#v", executorCheck)
			}
			if slices.Contains(got.Blockers, CodePlanOnlyCapability) || len(got.Blockers) != 0 {
				t.Fatalf("executable lifecycle blockers = %#v", got.Blockers)
			}
		})
	}
}

func TestBuildPreflightBlocksPlanningOnlyLifecyclePlanAndClaimProjection(t *testing.T) {
	candidate := validLifecyclePlan(t, plan.ActionVMStop)
	got := BuildPreflight(PreflightInput{
		Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate),
		ApprovalStatus: ApprovalClaimed, ExecutorAvailable: false, ConcurrencyAvailable: true,
		AdmissionStatus: "CLAIMED", OperationStatus: "RUNNING",
		Maintenance: matchingLifecycleMaintenance(candidate),
	})
	if got.PreflightStatus != PreflightBlocked || got.ApplyDecision != ApplyDecisionBlocked || got.ExecutionAvailable || got.OperationStatus != nil {
		t.Fatalf("planning-only lifecycle Plan was treated as resumable: %#v", got)
	}
	if got.ApprovalStatus != ApprovalInvalid || got.AdmissionStatus != "INVALID" || !slices.Contains(got.Blockers, CodePlanOnlyCapability) {
		t.Fatalf("planning-only lifecycle Plan did not fail closed: %#v", got)
	}
}

func TestBuildPreflightRendersFreshLifecycleEvidenceSeparately(t *testing.T) {
	candidate := validLifecyclePlan(t, plan.ActionVMRestart)
	got := BuildPreflight(PreflightInput{
		Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate),
		ExecutorAvailable: true, ConcurrencyAvailable: true,
		Maintenance: &MaintenanceCurrentState{
			InventoryDigest: candidate.Basis.InventoryDigest, InventoryStatus: StateValid,
			DisruptionDigest: candidate.Basis.DisruptionDigest, DisruptionStatus: StateValid,
			DisruptionSafe: true, TargetIdentitySafe: true, TargetInitiallySchedulable: true,
		},
	})
	if got.Maintenance == nil || got.Maintenance.Inventory.Status != BasisMatch || got.Maintenance.Disruption.Status != BasisMatch || !got.Maintenance.DisruptionSafe || !got.Maintenance.TargetIdentitySafe || !got.Maintenance.TargetInitiallySchedulable {
		t.Fatalf("maintenance = %#v", got.Maintenance)
	}
	for _, id := range []string{CheckInventoryMatch, CheckDisruptionMatch, CheckLifecycleTarget} {
		found := false
		for _, check := range got.Checks {
			if check.ID == id {
				found = true
				if check.Status != CheckPass {
					t.Fatalf("%s = %#v", id, check)
				}
			}
		}
		if !found {
			t.Fatalf("missing lifecycle preflight check %q: %#v", id, got.Checks)
		}
	}
	if got.PreflightStatus != PreflightPassed || got.ApplyDecision != ApplyDecisionBlocked || got.ExecutionAvailable {
		t.Fatalf("lifecycle evidence preflight = %#v", got)
	}
	if slices.Contains(got.Blockers, CodePlanOnlyCapability) || !slices.Contains(got.Blockers, CodeApprovalMissing) {
		t.Fatalf("lifecycle evidence blockers = %#v", got.Blockers)
	}
}

func TestBuildPreflightReturnsReadyForApprovedClusterIntent(t *testing.T) {
	candidate := validClusterLifecyclePlan(t, plan.ActionClusterStop)
	got := BuildPreflight(PreflightInput{
		Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate),
		ApprovalStatus: ApprovalApproved, ExecutorAvailable: true, ConcurrencyAvailable: true,
		Cluster: &ClusterCurrentState{InventoryDigest: candidate.Basis.InventoryDigest, InventoryStatus: StateValid, TopologySafe: true, PowerState: "RUNNING", PowerStateSafe: true},
	})
	if got.PreflightStatus != PreflightPassed || got.ApplyDecision != ApplyDecisionReady || !got.ExecutionAvailable || got.Cluster == nil || got.Cluster.Inventory.Status != BasisMatch {
		t.Fatalf("cluster executable preflight = %#v", got)
	}
	if slices.Contains(got.Blockers, CodePlanOnlyCapability) || len(got.Blockers) != 0 {
		t.Fatalf("cluster executor blockers = %#v", got.Blockers)
	}
	for _, id := range []string{CheckClusterTopology, CheckClusterPowerState} {
		found := false
		for _, check := range got.Checks {
			if check.ID == id {
				found = true
				if check.Status != CheckPass {
					t.Fatalf("%s = %#v", id, check)
				}
			}
		}
		if !found {
			t.Fatalf("missing cluster preflight check %q: %#v", id, got.Checks)
		}
	}
}

func TestBuildPreflightReturnsExistingClaimedOperation(t *testing.T) {
	candidate := validPlan(t)
	got := BuildPreflight(PreflightInput{
		Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate),
		ApprovalStatus: ApprovalClaimed, ExecutorAvailable: true, ConcurrencyAvailable: true,
		AdmissionStatus: "CLAIMED", OperationStatus: "RUNNING",
	})
	if got.ApplyDecision != ApplyDecisionReturnExisting || got.ExecutionAvailable || got.OperationStatus == nil || *got.OperationStatus != "RUNNING" {
		t.Fatalf("BuildPreflight() = %#v, want RETURN_EXISTING", got)
	}
}

func TestBuildPreflightBlocksOrphanCreatedOperationWithoutCallingItClaimed(t *testing.T) {
	candidate := validPlan(t)
	got := BuildPreflight(PreflightInput{
		Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: matchingCurrent(candidate),
		ApprovalStatus: ApprovalApproved, ExecutorAvailable: true, ConcurrencyAvailable: true,
		AdmissionStatus: "OPEN", OperationStatus: "CREATED",
	})
	if got.PreflightStatus != PreflightBlocked || got.ApplyDecision != ApplyDecisionBlocked || got.ExecutionAvailable || got.ApprovalStatus != ApprovalApproved || got.AdmissionStatus != "OPEN" || got.OperationStatus == nil || *got.OperationStatus != "CREATED" {
		t.Fatalf("orphan-intent preflight = %#v", got)
	}
	if !slices.Contains(got.Blockers, CodeOperationRecoveryBlocked) {
		t.Fatalf("orphan-intent blockers = %#v", got.Blockers)
	}
}

func TestUnavailableBasisMarshalsCurrentAsNull(t *testing.T) {
	candidate := validPlan(t)
	got := BuildPreflight(PreflightInput{Plan: candidate, Now: mustTime(t, "2026-07-17T00:10:00Z"), Current: CurrentState{}})
	encoded, err := json.Marshal(got.Basis.Config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"current":null`) {
		t.Fatalf("unavailable basis JSON = %s", encoded)
	}
}

func validPlan(t *testing.T) plan.Plan {
	t.Helper()
	createdAt := mustTime(t, "2026-07-17T00:00:00Z")
	observed := vm.List{
		Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"},
		Machines: []vm.Machine{
			{Name: "k8s-1", Index: 1, Expected: true, Managed: true, Health: "RUNNING_DEGRADED", LibvirtState: "running", Kubernetes: vm.Kubernetes{Present: true, Ready: true}, Sources: map[string]string{"vagrant": "observed", "libvirt": "observed"}},
			{Name: "k8s-3", Index: 3, Expected: true, Managed: true, Health: "STOPPED", LibvirtID: "33333333-3333-4333-8333-333333333333", LibvirtState: "shut off", Identity: vm.Identity{VagrantMachine: "k8s-3", DomainName: "fixture_k8s-3"}, Sources: map[string]string{"vagrant": "observed", "libvirt": "observed"}},
		},
	}
	candidate, err := plan.NewVMStart(plan.VMStartInput{EnvironmentID: "env-1", ConfigDigest: testConfigDigest, ManagedStateDigest: testManagedDigest, ObservedStateDigest: testObservedDigest, Observed: observed, Node: "k8s-3", Now: createdAt})
	if err != nil {
		t.Fatal(err)
	}
	return candidate
}

func historicalNodeAddPlan(t *testing.T) plan.Plan {
	t.Helper()
	candidate, err := plan.NewNodeAdd(plan.EnvironmentMutationInput{
		EnvironmentID:       "env-1",
		ConfigDigest:        testConfigDigest,
		ManagedStateDigest:  testManagedDigest,
		ObservedStateDigest: testObservedDigest,
		InventoryDigest:     testConfigDigest,
		NodeCount:           3,
		Prefix:              "k8s",
		Now:                 mustTime(t, "2026-07-17T00:00:00Z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	candidate.Steps = []plan.Step{candidate.Steps[0], candidate.Steps[2], candidate.Steps[3], candidate.Steps[4]}
	candidate.RiskLevel = "R2"
	stepIDs := []string{"node.add-01", "node.add-02", "node.add-03", "node.add-04"}
	for index := range candidate.Steps {
		candidate.Steps[index].ID = stepIDs[index]
	}
	candidate.PlanDigest, err = candidate.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	candidate.PlanID, err = candidate.ExpectedID()
	if err != nil {
		t.Fatal(err)
	}
	if !plan.IsHistoricalNodeAddContract(candidate) {
		t.Fatal("historical test Plan does not match the exact compatibility contract")
	}
	return candidate
}

func validLifecyclePlan(t *testing.T, action string) plan.Plan {
	t.Helper()
	createdAt := mustTime(t, "2026-07-17T00:00:00Z")
	observed := vm.List{
		Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"},
		Machines: []vm.Machine{
			{Name: "k8s-1", Index: 1, Expected: true, Managed: true, Role: topology.RolePrimary, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", Kubernetes: vm.Kubernetes{Present: true, Ready: true}, Sources: map[string]string{"vagrant": "observed", "libvirt": "observed"}},
			{Name: "k8s-2", Index: 2, Expected: true, Managed: true, Role: topology.RoleService, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", Kubernetes: vm.Kubernetes{Present: true, Ready: true}, Sources: map[string]string{"vagrant": "observed", "libvirt": "observed"}},
			{Name: "k8s-3", Index: 3, Expected: true, Managed: true, Role: topology.RoleWorker, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtID: "33333333-3333-4333-8333-333333333333", LibvirtState: "running", Identity: vm.Identity{VagrantMachine: "k8s-3", DomainName: "fixture_k8s-3", KubernetesNode: "k8s-3", KubernetesNodeUID: "node-3"}, Kubernetes: vm.Kubernetes{Present: true, Ready: true, UID: "node-3", BootID: "boot-before-3"}, Sources: map[string]string{"vagrant": "observed", "libvirt": "observed"}},
		},
	}
	disruptionEvidence := disruption.Result{
		Snapshot: disruption.Snapshot{
			Complete: true, TargetNode: disruption.NodeSnapshot{Name: "k8s-3", UID: "node-3", BootID: "boot-before-3", Ready: true},
			TargetPods: []disruption.PodSnapshot{}, PersistentVolumes: []disruption.PersistentVolumeSnapshot{}, PDBs: []disruption.PDBSnapshot{},
		},
		Findings: []disruption.Finding{}, Safe: true,
	}
	var err error
	disruptionEvidence.Digest, err = disruption.ResultDigest(disruptionEvidence)
	if err != nil {
		t.Fatal(err)
	}
	input := plan.VMLifecycleInput{
		EnvironmentID: "env-1", ConfigDigest: testConfigDigest, ManagedStateDigest: testManagedDigest, ObservedStateDigest: testObservedDigest,
		Observed: observed,
		Inventory: inventory.Result{SemanticDigest: testConfigDigest, Nodes: []inventory.Node{
			{Name: "k8s-1", KubeControlPlane: true, Etcd: true, KubeNode: true},
			{Name: "k8s-2", KubeNode: true},
			{Name: "k8s-3", KubeNode: true},
		}},
		Disruption: disruptionEvidence, Node: "k8s-3", Now: createdAt,
	}
	switch action {
	case plan.ActionVMStop:
		candidate, err := plan.NewVMStop(input)
		if err != nil {
			t.Fatal(err)
		}
		return candidate
	case plan.ActionVMRestart:
		candidate, err := plan.NewVMRestart(input)
		if err != nil {
			t.Fatal(err)
		}
		return candidate
	default:
		t.Fatalf("unsupported lifecycle action %q", action)
		return plan.Plan{}
	}
}

func validClusterLifecyclePlan(t *testing.T, action string) plan.Plan {
	t.Helper()
	candidate, err := plan.NewClusterLifecycle(plan.ClusterLifecycleInput{
		EnvironmentID: "env-1", ConfigDigest: testConfigDigest, ManagedStateDigest: testManagedDigest, ObservedStateDigest: testObservedDigest,
		Action: action, PowerState: "RUNNING", Now: mustTime(t, "2026-07-17T00:00:00Z"),
		Topology: topology.Binding{InventoryDigest: testConfigDigest, Nodes: []topology.Node{
			{Name: "k8s-1", Role: topology.RolePrimary}, {Name: "k8s-2", Role: topology.RoleService}, {Name: "k8s-3", Role: topology.RoleWorker},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return candidate
}

func matchingCurrent(candidate plan.Plan) CurrentState {
	return CurrentState{
		EnvironmentID: candidate.EnvironmentID,
		ConfigDigest:  candidate.Basis.ConfigDigest, ConfigStatus: StateValid,
		ManagedStateDigest: candidate.Basis.ManagedStateDigest, ManagedStateStatus: StateValid,
		ObservedStateDigest: candidate.Basis.ObservedStateDigest, ObservedStateStatus: StateValid,
		ObservedStateSafe: true,
	}
}

func matchingLifecycleMaintenance(candidate plan.Plan) *MaintenanceCurrentState {
	return &MaintenanceCurrentState{
		InventoryDigest:            candidate.Basis.InventoryDigest,
		InventoryStatus:            StateValid,
		DisruptionDigest:           candidate.Basis.DisruptionDigest,
		DisruptionStatus:           StateValid,
		DisruptionSafe:             true,
		TargetIdentitySafe:         true,
		TargetInitiallySchedulable: true,
	}
}

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}
