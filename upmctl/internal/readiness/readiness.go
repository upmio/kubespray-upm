package readiness

import (
	"fmt"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/plan"
)

func BuildInspection(candidate plan.Plan, now time.Time) (PlanInspection, error) {
	if now.IsZero() {
		return PlanInspection{}, fmt.Errorf("inspection time is required")
	}
	if err := plan.ValidateReadableActionContract(candidate); err != nil {
		return PlanInspection{}, fmt.Errorf("inspect plan: %w", err)
	}
	expired, err := candidate.Expired(now)
	if err != nil {
		return PlanInspection{}, fmt.Errorf("inspect plan expiry: %w", err)
	}
	return PlanInspection{
		APIVersion: APIVersion, Kind: KindPlanInspection, Plan: candidate,
		Expired: expired, ExecutionAvailable: false, CheckedAt: formatTime(now),
	}, nil
}

func BuildValidation(input ValidationInput) PlanValidation {
	result := PlanValidation{
		APIVersion: APIVersion, Kind: KindPlanValidation, PlanID: input.Plan.PlanID,
		CheckedAt: formatTime(input.Now), ArtifactStatus: StateValid,
		FreshnessStatus: FreshnessCurrent, EnvironmentBinding: BindingUnknown,
		ConfigBinding: BindingUnknown, ManagedStateBinding: BindingUnknown,
		ObservedStateBinding: BindingNotChecked, ExecutionAvailable: false, Blockers: []string{},
	}
	if err := validateArtifactIntegrity(input.Plan); err != nil {
		result.ArtifactStatus = StateInvalid
		result.FreshnessStatus = FreshnessInvalid
		result.Blockers = append(result.Blockers, CodePlanTampered)
		return result
	}
	historicalContract := plan.IsHistoricalNodeAddContract(input.Plan)
	if err := plan.ValidateActionContract(input.Plan); err != nil && !historicalContract {
		result.ArtifactStatus = StateInvalid
		result.FreshnessStatus = FreshnessInvalid
		result.Blockers = append(result.Blockers, CodePlanContractStale)
		return result
	}
	if historicalContract {
		result.Blockers = append(result.Blockers, CodePlanContractStale)
	}
	if err := plan.ValidateTiming(input.Plan, input.Now); err != nil {
		expired, _ := input.Plan.Expired(input.Now)
		if expired {
			result.FreshnessStatus = FreshnessExpired
			result.Blockers = append(result.Blockers, CodePlanExpired)
		} else {
			result.FreshnessStatus = FreshnessInvalid
			result.Blockers = append(result.Blockers, CodePlanTimeInvalid)
		}
	}
	result.EnvironmentBinding = environmentBinding(input.Plan.EnvironmentID, input.Current.EnvironmentID)
	if result.EnvironmentBinding == BindingMismatch {
		result.Blockers = append(result.Blockers, CodeEnvironmentMismatch)
	} else if result.EnvironmentBinding == BindingUnknown {
		result.Blockers = append(result.Blockers, CodeEnvironmentUnknown)
	}
	result.ConfigBinding, result.Blockers = validationBinding(input.Plan.Basis.ConfigDigest, input.Current.ConfigDigest, input.Current.ConfigStatus, CodeConfigDrift, CodeConfigInvalid, CodeConfigUnavailable, result.Blockers)
	result.ManagedStateBinding, result.Blockers = validationBinding(input.Plan.Basis.ManagedStateDigest, input.Current.ManagedStateDigest, input.Current.ManagedStateStatus, CodeManagedStateDrift, CodeManagedStateInvalid, CodeManagedStateUnavailable, result.Blockers)
	return result
}

func BuildPreflight(input PreflightInput) PreflightResult {
	// Lifecycle and fixed environment Plans may pass the same fresh preflight
	// and enter the human-approval path only when the application supplies the
	// matching closed executor capability. Unsupported single-node targets are
	// kept planning-only by the application release gate.
	planOnly := lifecyclePlanOnly(input.Plan) && !input.ExecutorAvailable
	lifecycle := lifecycleMaintenanceRequired(input.Plan)
	clusterLifecycle := clusterLifecycleRequired(input.Plan)
	approvalStatus := normalizeApprovalStatus(input.ApprovalStatus)
	admissionStatus := input.AdmissionStatus
	// A planning-only lifecycle Plan must not consume Approval, Claim, or
	// Operation projections. Preserve a missing state, but reject any supplied
	// projection rather than accidentally rendering it executable or resumable.
	if planOnly && (approvalStatus != ApprovalMissing || input.OperationStatus != "") {
		approvalStatus = ApprovalInvalid
		admissionStatus = "INVALID"
	}
	result := PreflightResult{
		APIVersion: APIVersion, Kind: KindPreflightResult,
		PlanID: input.Plan.PlanID, PlanDigest: input.Plan.PlanDigest, CheckedAt: formatTime(input.Now),
		PreflightStatus: PreflightPassed, ApplyDecision: ApplyDecisionBlocked,
		ExecutionAvailable: false, ApprovalStatus: approvalStatus,
		AdmissionStatus: admissionStatus,
		Basis: Basis{
			Config:        compareBasis(input.Plan.Basis.ConfigDigest, input.Current.ConfigDigest, input.Current.ConfigStatus),
			ManagedState:  compareBasis(input.Plan.Basis.ManagedStateDigest, input.Current.ManagedStateDigest, input.Current.ManagedStateStatus),
			ObservedState: compareBasis(input.Plan.Basis.ObservedStateDigest, input.Current.ObservedStateDigest, input.Current.ObservedStateStatus),
		},
		Checks: make([]PreflightCheck, 0, 13), Blockers: []string{},
	}
	if lifecycle {
		result.Maintenance = buildMaintenancePreflight(input.Plan, input.Maintenance)
	}
	if clusterLifecycle {
		result.Cluster = buildClusterPreflight(input.Plan, input.Cluster)
	}

	artifactErr := validateArtifact(input.Plan)
	artifactOK := artifactErr == nil
	artifactCode := CodePlanTampered
	artifactMessage := "Plan artifact and closed action contract are valid"
	if artifactErr != nil && plan.IsHistoricalNodeAddContract(input.Plan) {
		artifactCode = CodePlanContractStale
		artifactMessage = "Plan artifact is intact but its action contract is stale; generate a new Plan"
	}
	if !artifactOK {
		result.ApprovalStatus = ApprovalInvalid
	}
	result.add(CheckPlanIntegrity, artifactOK, artifactCode, artifactMessage)
	if !artifactOK {
		for _, item := range []struct{ id, message string }{
			{CheckPlanTimeValid, "Plan time validation requires a valid artifact"},
			{CheckEnvironmentMatch, "Environment comparison requires a valid artifact"},
			{CheckConfigMatch, "Config comparison requires a valid artifact"},
			{CheckManagedStateMatch, "Managed State comparison requires a valid artifact"},
			{CheckObservationSafe, "Observation safety requires a valid artifact"},
			{CheckObservedStateMatch, "Observed State comparison requires a valid artifact"},
		} {
			result.Checks = append(result.Checks, PreflightCheck{ID: item.id, Status: CheckSkipped, Code: CodeCheckSkipped, Message: item.message})
		}
		if lifecycle {
			for _, item := range []struct{ id, message string }{
				{CheckInventoryMatch, "Lifecycle inventory comparison requires a valid Plan artifact"},
				{CheckDisruptionMatch, "Lifecycle disruption comparison requires a valid Plan artifact"},
				{CheckLifecycleTarget, "Lifecycle target eligibility requires a valid Plan artifact"},
			} {
				result.Checks = append(result.Checks, PreflightCheck{ID: item.id, Status: CheckSkipped, Code: CodeCheckSkipped, Message: item.message})
			}
		}
		if clusterLifecycle {
			for _, item := range []struct{ id, message string }{
				{CheckClusterTopology, "Cluster topology comparison requires a valid Plan artifact"},
				{CheckClusterPowerState, "Cluster power-state comparison requires a valid Plan artifact"},
			} {
				result.Checks = append(result.Checks, PreflightCheck{ID: item.id, Status: CheckSkipped, Code: CodeCheckSkipped, Message: item.message})
			}
		}
		result.add(CheckExecutorCapability, false, CodeExecutorUnavailable, "The Plan is not eligible for the Phase 2b2b1 vm.start executor")
		result.add(CheckConcurrencyControl, false, CodeConcurrencyUnavailable, "Operation locking and concurrency admission are unavailable")
		result.addApprovalCheck()
		result.PreflightStatus = PreflightBlocked
		return result
	}
	timeOK := artifactOK && plan.ValidateTiming(input.Plan, input.Now) == nil
	timeCode := CodePlanTimeInvalid
	if expired, _ := input.Plan.Expired(input.Now); expired {
		timeCode = CodePlanExpired
	}
	result.addOrSkip(CheckPlanTimeValid, artifactOK, timeOK, timeCode, "Plan creation time, fixed TTL and expiry are valid")

	environmentOK := input.Current.EnvironmentID != "" && input.Plan.EnvironmentID == input.Current.EnvironmentID
	environmentCode := CodeEnvironmentMismatch
	if input.Current.EnvironmentID == "" {
		environmentCode = CodeEnvironmentUnknown
	}
	result.addOrSkip(CheckEnvironmentMatch, artifactOK, environmentOK, environmentCode, "Plan environment matches the current workspace")
	result.addBindingCheck(CheckConfigMatch, result.Basis.Config, CodeConfigDrift, CodeConfigInvalid, CodeConfigUnavailable, "Config digest matches the Plan basis")
	result.addBindingCheck(CheckManagedStateMatch, result.Basis.ManagedState, CodeManagedStateDrift, CodeManagedStateInvalid, CodeManagedStateUnavailable, "Managed State digest matches the Plan basis")

	observationAvailable := input.Current.ObservedStateStatus == StateValid
	result.addOrSkip(CheckObservationSafe, observationAvailable, observationAvailable && input.Current.ObservedStateSafe, CodeObservationUnsafe, "Observed VM and cluster identity is safe for comparison")
	result.addBindingCheck(CheckObservedStateMatch, result.Basis.ObservedState, CodeObservedStateDrift, CodeObservedStateInvalid, CodeObservedStateUnavailable, "Observed State digest matches the Plan basis")
	if lifecycle {
		result.addMaintenanceChecks()
	}
	if clusterLifecycle {
		result.addClusterChecks(input.Plan)
	}

	executorAvailable, executorCode, executorMessage := executorCapability(input.Plan, input.ExecutorAvailable)
	result.add(CheckExecutorCapability, executorAvailable, executorCode, executorMessage)
	result.add(CheckConcurrencyControl, input.ConcurrencyAvailable, CodeConcurrencyUnavailable, "Workspace-scoped operation locking and concurrency admission are available")
	result.addApprovalCheck()
	for _, check := range result.Checks {
		if check.ID == CheckExecutorCapability || check.ID == CheckConcurrencyControl || check.ID == CheckApprovalSubsystem {
			continue
		}
		if check.Status != CheckPass {
			result.PreflightStatus = PreflightBlocked
			break
		}
	}
	if planOnly {
		// Unlike ordinary vm.start readiness, planning-only lifecycle actions
		// must not be considered an approvable baseline. This closes the path
		// used by approval prepare/grant, which intentionally keys off PASSED.
		result.PreflightStatus = PreflightBlocked
	}
	if input.OperationStatus != "" && !planOnly {
		result.OperationStatus = stringPointer(input.OperationStatus)
		if result.ApprovalStatus != ApprovalClaimed {
			result.PreflightStatus = PreflightBlocked
			result.Blockers = append(result.Blockers, CodeOperationRecoveryBlocked)
		}
	}
	if !planOnly && result.PreflightStatus == PreflightPassed && executorAvailable && input.ConcurrencyAvailable && result.ApprovalStatus == ApprovalApproved && result.OperationStatus == nil && (result.AdmissionStatus == "" || result.AdmissionStatus == "OPEN") {
		result.ApplyDecision = ApplyDecisionReady
		result.ExecutionAvailable = true
		if result.AdmissionStatus == "" {
			result.AdmissionStatus = "OPEN"
		}
	} else if !planOnly && result.ApprovalStatus == ApprovalClaimed && result.OperationStatus != nil {
		result.ApplyDecision = ApplyDecisionReturnExisting
		result.AdmissionStatus = "CLAIMED"
	}
	return result
}

func lifecycleMaintenanceRequired(candidate plan.Plan) bool {
	return candidate.Action == plan.ActionVMStop || candidate.Action == plan.ActionVMRestart
}

func clusterLifecycleRequired(candidate plan.Plan) bool {
	return candidate.Action == plan.ActionClusterDeploy || candidate.Action == plan.ActionClusterDestroy || candidate.Action == plan.ActionNodeAdd || candidate.Action == plan.ActionNodeRemove || candidate.Action == plan.ActionNodeAddRecovery || candidate.Action == plan.ActionNodeRemoveRecovery || candidate.Action == plan.ActionClusterStart || candidate.Action == plan.ActionClusterStop || candidate.Action == plan.ActionClusterRestart
}

func buildClusterPreflight(candidate plan.Plan, current *ClusterCurrentState) *ClusterPreflight {
	result := &ClusterPreflight{Inventory: BasisComparison{Status: BasisUnavailable}}
	if current == nil {
		return result
	}
	result.Inventory = compareBasis(candidate.Basis.InventoryDigest, current.InventoryDigest, current.InventoryStatus)
	result.TopologySafe = current.TopologySafe
	result.PowerState = current.PowerState
	result.PowerStateSafe = current.PowerStateSafe
	result.FailureCode = current.FailureCode
	return result
}

func (result *PreflightResult) addClusterChecks(candidate plan.Plan) {
	if result.Cluster == nil {
		result.add(CheckClusterTopology, false, CodeClusterTopologyUnavailable, "Fresh fixed cluster topology evidence is unavailable")
		result.add(CheckClusterPowerState, false, CodeClusterPowerState, "Fresh cluster power-state evidence is unavailable")
		return
	}
	topologyOK := result.Cluster.Inventory.Status == BasisMatch && result.Cluster.TopologySafe
	topologyCode := CodeClusterTopologyUnavailable
	switch result.Cluster.Inventory.Status {
	case BasisMatch:
		if !result.Cluster.TopologySafe {
			topologyCode = CodeClusterTopologyInvalid
		}
	case BasisDrift:
		topologyCode = CodeClusterTopologyDrift
	case BasisInvalid:
		topologyCode = CodeClusterTopologyInvalid
	}
	result.add(CheckClusterTopology, topologyOK, topologyCode, "Fresh inventory topology matches the immutable cluster Plan")
	expectedState := ""
	switch candidate.Action {
	case plan.ActionClusterStart:
		expectedState = "STOPPED"
	case plan.ActionClusterStop, plan.ActionClusterRestart:
		expectedState = "RUNNING"
	}
	powerOK := result.Cluster.PowerStateSafe && result.Cluster.PowerState == expectedState
	if candidate.Action == plan.ActionClusterDeploy || candidate.Action == plan.ActionClusterDestroy || candidate.Action == plan.ActionNodeAdd || candidate.Action == plan.ActionNodeRemove || candidate.Action == plan.ActionNodeAddRecovery || candidate.Action == plan.ActionNodeRemoveRecovery {
		powerOK = result.Cluster.PowerStateSafe
	}
	result.add(CheckClusterPowerState, powerOK, CodeClusterPowerState, "All bound cluster VMs remain in the immutable Plan power state")
	if result.Cluster.FailureCode != "" && !containsBlocker(result.Blockers, result.Cluster.FailureCode) {
		result.Blockers = append(result.Blockers, result.Cluster.FailureCode)
	}
}

func buildMaintenancePreflight(candidate plan.Plan, current *MaintenanceCurrentState) *MaintenancePreflight {
	result := &MaintenancePreflight{
		Inventory:                  BasisComparison{Status: BasisUnavailable},
		Disruption:                 BasisComparison{Status: BasisUnavailable},
		DisruptionSafe:             false,
		TargetIdentitySafe:         false,
		TargetInitiallySchedulable: false,
	}
	if candidate.Maintenance == nil {
		return result
	}
	result.Inventory = compareBasis(candidate.Basis.InventoryDigest, "", StateUnavailable)
	result.Disruption = compareBasis(candidate.Basis.DisruptionDigest, "", StateUnavailable)
	if current == nil {
		return result
	}
	result.Inventory = compareBasis(candidate.Basis.InventoryDigest, current.InventoryDigest, current.InventoryStatus)
	result.Disruption = compareBasis(candidate.Basis.DisruptionDigest, current.DisruptionDigest, current.DisruptionStatus)
	result.DisruptionSafe = current.DisruptionSafe
	result.TargetIdentitySafe = current.TargetIdentitySafe
	result.TargetInitiallySchedulable = current.TargetInitiallySchedulable
	result.FailureCode = current.FailureCode
	return result
}

func (result *PreflightResult) addMaintenanceChecks() {
	if result.Maintenance == nil {
		result.add(CheckInventoryMatch, false, CodeInventoryUnavailable, "Fresh Kubespray inventory evidence is unavailable")
		result.add(CheckDisruptionMatch, false, CodeDisruptionUnavailable, "Fresh Kubernetes disruption evidence is unavailable")
		result.add(CheckLifecycleTarget, false, CodeLifecycleTargetInvalid, "Fresh lifecycle target eligibility is unavailable")
		return
	}
	result.addBindingCheck(CheckInventoryMatch, result.Maintenance.Inventory, CodeInventoryDrift, CodeInventoryInvalid, CodeInventoryUnavailable, "Kubespray inventory role binding matches the immutable lifecycle Plan")
	disruptionOK := result.Maintenance.Disruption.Status == BasisMatch && result.Maintenance.DisruptionSafe
	disruptionCode := CodeDisruptionUnsafe
	switch result.Maintenance.Disruption.Status {
	case BasisDrift:
		disruptionCode = CodeDisruptionDrift
	case BasisInvalid:
		disruptionCode = CodeDisruptionInvalid
	case BasisUnavailable:
		disruptionCode = CodeDisruptionUnavailable
	}
	result.add(CheckDisruptionMatch, disruptionOK, disruptionCode, "Kubernetes disruption evidence is complete, safe, and matches the immutable lifecycle Plan")
	targetOK := result.Maintenance.TargetIdentitySafe && result.Maintenance.TargetInitiallySchedulable
	targetCode := CodeLifecycleTargetInvalid
	if result.Maintenance.TargetIdentitySafe && !result.Maintenance.TargetInitiallySchedulable {
		targetCode = CodeLifecycleScheduling
	}
	result.add(CheckLifecycleTarget, targetOK, targetCode, "Target VM/Node identity is stable and was schedulable before lifecycle maintenance")
	if result.Maintenance.FailureCode != "" && !containsBlocker(result.Blockers, result.Maintenance.FailureCode) {
		result.Blockers = append(result.Blockers, result.Maintenance.FailureCode)
	}
}

func containsBlocker(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// lifecyclePlanOnly identifies the lifecycle action family.  BuildPreflight
// combines it with the application-owned executor eligibility decision: only
// lifecycle Plans outside the delivered Phase 3a executor boundary are
// planning-only.
func lifecyclePlanOnly(candidate plan.Plan) bool {
	return candidate.Action == plan.ActionVMStop || candidate.Action == plan.ActionVMRestart
}

func executorCapability(candidate plan.Plan, requested bool) (bool, string, string) {
	if candidate.Action == plan.ActionClusterDeploy || candidate.Action == plan.ActionClusterDestroy || candidate.Action == plan.ActionNodeAdd || candidate.Action == plan.ActionNodeRemove || candidate.Action == plan.ActionNodeAddRecovery || candidate.Action == plan.ActionNodeRemoveRecovery {
		if !requested {
			return false, CodeExecutorUnavailable, "The environment mutation executor is unavailable"
		}
		return true, "", "The Plan is eligible for the fixed Vagrant/Kubespray environment executor"
	}
	if clusterLifecycleRequired(candidate) {
		if !requested {
			return false, CodeExecutorUnavailable, "The fixed cluster/environment executor is unavailable"
		}
		return true, "", "The Plan is eligible for the fixed cluster/environment executor"
	}
	if lifecyclePlanOnly(candidate) && !requested {
		return false, CodePlanOnlyCapability, "This lifecycle Plan is outside the executable Phase 3a ordinary Worker scope and remains planning-only"
	}
	if lifecyclePlanOnly(candidate) {
		return true, "", "The Plan is eligible for the Phase 3a ordinary Worker lifecycle executor"
	}
	return requested, CodeExecutorUnavailable, "The Plan is eligible for the Phase 2b2b1 ordinary Worker vm.start executor"
}

func normalizeApprovalStatus(status string) string {
	switch status {
	case ApprovalApproved, ApprovalClaimed, ApprovalRevoked, ApprovalExpired, ApprovalInvalid:
		return status
	default:
		return ApprovalMissing
	}
}

func (result *PreflightResult) addApprovalCheck() {
	switch result.ApprovalStatus {
	case ApprovalApproved:
		result.add(CheckApprovalSubsystem, true, "", "A current immutable human Approval is bound to this Plan")
	case ApprovalClaimed:
		result.add(CheckApprovalSubsystem, false, CodeApprovalInvalid, "The Approval was permanently consumed by an existing Operation")
	case ApprovalRevoked:
		result.add(CheckApprovalSubsystem, false, CodeApprovalRevoked, "The Approval bound to this Plan was revoked")
	case ApprovalExpired:
		result.add(CheckApprovalSubsystem, false, CodeApprovalExpired, "The Approval bound to this Plan has expired")
	case ApprovalInvalid:
		result.add(CheckApprovalSubsystem, false, CodeApprovalInvalid, "Approval evidence is invalid or cannot be bound to this Plan")
	default:
		result.add(CheckApprovalSubsystem, false, CodeApprovalMissing, "This Plan has no human Approval evidence")
	}
}

func validateArtifact(candidate plan.Plan) error {
	if err := validateArtifactIntegrity(candidate); err != nil {
		return err
	}
	return plan.ValidateActionContract(candidate)
}

func validateArtifactIntegrity(candidate plan.Plan) error {
	return plan.Validate(candidate)
}

func (result *PreflightResult) add(id string, passed bool, failureCode, message string) {
	status, code := CheckFail, failureCode
	if passed {
		status, code = CheckPass, CodeCheckPassed
	} else {
		result.Blockers = append(result.Blockers, failureCode)
	}
	result.Checks = append(result.Checks, PreflightCheck{ID: id, Status: status, Code: code, Message: message})
}

func (result *PreflightResult) addOrSkip(id string, available, passed bool, failureCode, message string) {
	if !available {
		result.Checks = append(result.Checks, PreflightCheck{ID: id, Status: CheckSkipped, Code: CodeCheckSkipped, Message: message})
		return
	}
	result.add(id, passed, failureCode, message)
}

func (result *PreflightResult) addBindingCheck(id string, comparison BasisComparison, driftCode, invalidCode, unavailableCode, message string) {
	switch comparison.Status {
	case BasisMatch:
		result.add(id, true, "", message)
	case BasisDrift:
		result.add(id, false, driftCode, message)
	case BasisInvalid:
		result.add(id, false, invalidCode, message)
	default:
		result.add(id, false, unavailableCode, message)
	}
}

func compareBasis(expected, current, state string) BasisComparison {
	comparison := BasisComparison{Expected: expected, Status: BasisUnavailable}
	if state == StateInvalid {
		comparison.Status = BasisInvalid
		return comparison
	}
	if state != StateValid || current == "" {
		return comparison
	}
	comparison.Current = stringPointer(current)
	comparison.Status = BasisDrift
	if expected == current {
		comparison.Status = BasisMatch
	}
	return comparison
}

func validationBinding(expected, current, state, driftCode, invalidCode, unavailableCode string, blockers []string) (string, []string) {
	comparison := compareBasis(expected, current, state)
	switch comparison.Status {
	case BasisMatch:
		return BindingMatch, blockers
	case BasisDrift:
		return BindingMismatch, append(blockers, driftCode)
	case BasisInvalid:
		return BindingInvalid, append(blockers, invalidCode)
	default:
		return BindingUnknown, append(blockers, unavailableCode)
	}
}

func environmentBinding(expected, current string) string {
	if current == "" {
		return BindingUnknown
	}
	if expected == current {
		return BindingMatch
	}
	return BindingMismatch
}

func stringPointer(value string) *string { return &value }

func formatTime(value time.Time) string { return value.UTC().Format(time.RFC3339Nano) }
