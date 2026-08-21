// Package readiness builds read-only Phase 2b1 readiness artifacts.
//
// It deliberately has no executor, approval store, lock, filesystem, or
// command-runner dependency. Its results never imply that apply is available.
package readiness

import (
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/plan"
)

const (
	APIVersion = "upmctl.upm.io/v1alpha1"

	KindPlanInspection  = "PlanInspection"
	KindPlanValidation  = "PlanValidation"
	KindPreflightResult = "PreflightResult"

	StateValid       = "VALID"
	StateInvalid     = "INVALID"
	StateUnavailable = "UNAVAILABLE"
	// Compatibility aliases used by contract fixtures and callers that name
	// the values by their CurrentState role.
	CurrentStateValid       = StateValid
	CurrentStateInvalid     = StateInvalid
	CurrentStateUnavailable = StateUnavailable

	FreshnessCurrent = "CURRENT"
	FreshnessExpired = "EXPIRED"
	FreshnessInvalid = "INVALID"

	BindingMatch      = "MATCH"
	BindingMismatch   = "MISMATCH"
	BindingInvalid    = "INVALID"
	BindingUnknown    = "UNKNOWN"
	BindingNotChecked = "NOT_CHECKED"

	BasisMatch       = "MATCH"
	BasisDrift       = "DRIFT"
	BasisInvalid     = "INVALID"
	BasisUnavailable = "UNAVAILABLE"

	PreflightPassed  = "PASSED"
	PreflightBlocked = "BLOCKED"

	CheckPass    = "PASS"
	CheckFail    = "FAIL"
	CheckSkipped = "SKIPPED"

	ApplyDecisionReady          = "READY"
	ApplyDecisionBlocked        = "BLOCKED"
	ApplyDecisionReturnExisting = "RETURN_EXISTING"

	ApprovalMissing  = "MISSING"
	ApprovalApproved = "APPROVED"
	ApprovalClaimed  = "CLAIMED"
	ApprovalRevoked  = "REVOKED"
	ApprovalExpired  = "EXPIRED"
	ApprovalInvalid  = "INVALID"
)

const (
	CheckPlanIntegrity      = "PLAN_INTEGRITY"
	CheckPlanTimeValid      = "PLAN_TIME_VALID"
	CheckEnvironmentMatch   = "ENVIRONMENT_MATCH"
	CheckConfigMatch        = "CONFIG_MATCH"
	CheckManagedStateMatch  = "MANAGED_STATE_MATCH"
	CheckObservationSafe    = "OBSERVATION_SAFE"
	CheckObservedStateMatch = "OBSERVED_STATE_MATCH"
	CheckInventoryMatch     = "INVENTORY_MATCH"
	CheckDisruptionMatch    = "DISRUPTION_MATCH"
	CheckLifecycleTarget    = "LIFECYCLE_TARGET_ELIGIBILITY"
	CheckClusterTopology    = "CLUSTER_TOPOLOGY_MATCH"
	CheckClusterPowerState  = "CLUSTER_POWER_STATE"
	CheckExecutorCapability = "EXECUTOR_CAPABILITY"
	CheckConcurrencyControl = "CONCURRENCY_CONTROL"
	CheckApprovalSubsystem  = "APPROVAL_SUBSYSTEM"
)

const (
	CodeCheckPassed                = "UPMCTL_CHECK_PASSED"
	CodeCheckSkipped               = "UPMCTL_CHECK_SKIPPED"
	CodePlanTampered               = "UPMCTL_PLAN_TAMPERED"
	CodePlanContractStale          = "UPMCTL_PLAN_CONTRACT_STALE"
	CodePlanExpired                = "UPMCTL_PLAN_EXPIRED"
	CodePlanTimeInvalid            = "UPMCTL_PLAN_TIME_INVALID"
	CodeEnvironmentMismatch        = "UPMCTL_ENVIRONMENT_MISMATCH"
	CodeEnvironmentUnknown         = "UPMCTL_ENVIRONMENT_UNKNOWN"
	CodeConfigDrift                = "UPMCTL_CONFIG_DRIFT"
	CodeConfigInvalid              = "UPMCTL_CONFIG_INVALID"
	CodeConfigUnavailable          = "UPMCTL_CONFIG_UNAVAILABLE"
	CodeManagedStateDrift          = "UPMCTL_MANAGED_STATE_DRIFT"
	CodeManagedStateInvalid        = "UPMCTL_MANAGED_STATE_INVALID"
	CodeManagedStateUnavailable    = "UPMCTL_MANAGED_STATE_UNAVAILABLE"
	CodeObservationUnsafe          = "UPMCTL_OBSERVED_STATE_UNSAFE"
	CodeObservedStateDrift         = "UPMCTL_OBSERVED_STATE_DRIFT"
	CodeObservedStateInvalid       = "UPMCTL_OBSERVED_STATE_INVALID"
	CodeObservedStateUnavailable   = "UPMCTL_OBSERVED_STATE_UNAVAILABLE"
	CodeInventoryDrift             = "UPMCTL_INVENTORY_DRIFT"
	CodeInventoryInvalid           = "UPMCTL_INVENTORY_INVALID"
	CodeInventoryUnavailable       = "UPMCTL_INVENTORY_UNAVAILABLE"
	CodeDisruptionDrift            = "UPMCTL_DISRUPTION_DRIFT"
	CodeDisruptionInvalid          = "UPMCTL_DISRUPTION_INVALID"
	CodeDisruptionUnavailable      = "UPMCTL_DISRUPTION_UNAVAILABLE"
	CodeDisruptionUnsafe           = "UPMCTL_DISRUPTION_PREFLIGHT_BLOCKED"
	CodeLifecycleTargetInvalid     = "UPMCTL_LIFECYCLE_TARGET_NOT_ELIGIBLE"
	CodeLifecycleScheduling        = "UPMCTL_LIFECYCLE_SCHEDULING_STATE_UNSUPPORTED"
	CodeClusterTopologyDrift       = "UPMCTL_CLUSTER_TOPOLOGY_DRIFT"
	CodeClusterTopologyInvalid     = "UPMCTL_CLUSTER_TOPOLOGY_UNSUPPORTED"
	CodeClusterTopologyUnavailable = "UPMCTL_CLUSTER_TOPOLOGY_UNAVAILABLE"
	CodeClusterPowerState          = "UPMCTL_CLUSTER_STATE_NOT_UNIFORM"
	CodeExecutorUnavailable        = "UPMCTL_CAPABILITY_UNAVAILABLE"
	// CodePlanOnlyCapability is deliberately distinct from a missing local
	// executable. A lifecycle action can produce immutable safety Plans even
	// when its target is outside the delivered Phase 3a executor boundary.
	CodePlanOnlyCapability       = "UPMCTL_PLAN_ONLY_CAPABILITY"
	CodeConcurrencyUnavailable   = "UPMCTL_CONCURRENCY_CHECK_NOT_IMPLEMENTED"
	CodeApprovalMissing          = "UPMCTL_APPROVAL_MISSING"
	CodeApprovalRevoked          = "UPMCTL_APPROVAL_REVOKED"
	CodeApprovalExpired          = "UPMCTL_APPROVAL_EXPIRED"
	CodeApprovalInvalid          = "UPMCTL_APPROVAL_INVALID"
	CodeOperationRecoveryBlocked = "UPMCTL_OPERATION_RECOVERY_BLOCKED"
)

type CurrentState struct {
	EnvironmentID       string
	ConfigDigest        string
	ConfigStatus        string
	ManagedStateDigest  string
	ManagedStateStatus  string
	ObservedStateDigest string
	ObservedStateStatus string
	ObservedStateSafe   bool
}

type PlanInspection struct {
	APIVersion         string    `json:"apiVersion"`
	Kind               string    `json:"kind"`
	Plan               plan.Plan `json:"plan"`
	Expired            bool      `json:"expired"`
	ExecutionAvailable bool      `json:"executionAvailable"`
	CheckedAt          string    `json:"checkedAt"`
}

type PlanValidation struct {
	APIVersion           string   `json:"apiVersion"`
	Kind                 string   `json:"kind"`
	PlanID               string   `json:"planId"`
	CheckedAt            string   `json:"checkedAt"`
	ArtifactStatus       string   `json:"artifactStatus"`
	FreshnessStatus      string   `json:"freshnessStatus"`
	EnvironmentBinding   string   `json:"environmentBinding"`
	ConfigBinding        string   `json:"configBinding"`
	ManagedStateBinding  string   `json:"managedStateBinding"`
	ObservedStateBinding string   `json:"observedStateBinding"`
	ExecutionAvailable   bool     `json:"executionAvailable"`
	Blockers             []string `json:"blockers"`
}

type ValidationInput struct {
	Plan    plan.Plan
	Now     time.Time
	Current CurrentState
}

type PreflightInput struct {
	Plan                 plan.Plan
	Now                  time.Time
	Current              CurrentState
	ApprovalStatus       string
	ExecutorAvailable    bool
	ConcurrencyAvailable bool
	AdmissionStatus      string
	OperationStatus      string
	Maintenance          *MaintenanceCurrentState
	Cluster              *ClusterCurrentState
}

// MaintenanceCurrentState is the safe-to-render result of fresh lifecycle
// evidence collection. It deliberately retains only digests and booleans;
// raw kubectl output, kubeconfig content, Pod details, and executor paths do
// not belong in a Preflight result.
type MaintenanceCurrentState struct {
	InventoryDigest            string
	InventoryStatus            string
	DisruptionDigest           string
	DisruptionStatus           string
	DisruptionSafe             bool
	TargetIdentitySafe         bool
	TargetInitiallySchedulable bool
	// FailureCode is an optional stable, high-level admission classification.
	// It never carries raw command output, paths, or an arbitrary error string.
	FailureCode string
}

// ClusterCurrentState is the bounded, read-only evidence required by an R3
// cluster lifecycle Plan. It deliberately contains only a normalized
// inventory digest and aggregate power state; raw VM data remains in the
// observer and must never be rendered as approval evidence.
type ClusterCurrentState struct {
	InventoryDigest string
	InventoryStatus string
	TopologySafe    bool
	PowerState      string
	PowerStateSafe  bool
	FailureCode     string
}

type Basis struct {
	Config        BasisComparison `json:"config"`
	ManagedState  BasisComparison `json:"managedState"`
	ObservedState BasisComparison `json:"observedState"`
}

type MaintenancePreflight struct {
	Inventory                  BasisComparison `json:"inventory"`
	Disruption                 BasisComparison `json:"disruption"`
	DisruptionSafe             bool            `json:"disruptionSafe"`
	TargetIdentitySafe         bool            `json:"targetIdentitySafe"`
	TargetInitiallySchedulable bool            `json:"targetInitiallySchedulable"`
	FailureCode                string          `json:"failureCode,omitempty"`
}

type ClusterPreflight struct {
	Inventory      BasisComparison `json:"inventory"`
	TopologySafe   bool            `json:"topologySafe"`
	PowerState     string          `json:"powerState"`
	PowerStateSafe bool            `json:"powerStateSafe"`
	FailureCode    string          `json:"failureCode,omitempty"`
}

type BasisComparison struct {
	Expected string  `json:"expected"`
	Current  *string `json:"current"`
	Status   string  `json:"status"`
}

type PreflightCheck struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type PreflightResult struct {
	APIVersion         string                `json:"apiVersion"`
	Kind               string                `json:"kind"`
	PlanID             string                `json:"planId"`
	PlanDigest         string                `json:"planDigest"`
	CheckedAt          string                `json:"checkedAt"`
	PreflightStatus    string                `json:"preflightStatus"`
	ApplyDecision      string                `json:"applyDecision"`
	ExecutionAvailable bool                  `json:"executionAvailable"`
	ApprovalStatus     string                `json:"approvalStatus"`
	AdmissionStatus    string                `json:"admissionStatus,omitempty"`
	OperationStatus    *string               `json:"operationStatus"`
	Basis              Basis                 `json:"basis"`
	Maintenance        *MaintenancePreflight `json:"maintenance,omitempty"`
	Cluster            *ClusterPreflight     `json:"cluster,omitempty"`
	Checks             []PreflightCheck      `json:"checks"`
	Blockers           []string              `json:"blockers"`
}
