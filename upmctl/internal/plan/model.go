package plan

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/digest"
)

const (
	APIVersion = "upmctl.upm.io/v1alpha1"
	Kind       = "Plan"

	ActionVMStart            = "vm.start"
	ActionVMStop             = "vm.stop"
	ActionVMRestart          = "vm.restart"
	ActionClusterDeploy      = "cluster.deploy"
	ActionClusterStart       = "cluster.start"
	ActionClusterStop        = "cluster.stop"
	ActionClusterRestart     = "cluster.restart"
	ActionClusterDestroy     = "cluster.destroy"
	ActionNodeAdd            = "node.add"
	ActionNodeRemove         = "node.remove"
	ActionNodeAddRecovery    = "node.add.recover"
	ActionNodeRemoveRecovery = "node.remove.recover"

	DispositionActionRequired = "ACTION_REQUIRED"
	DispositionNoop           = "NOOP"
	DispositionBlocked        = "BLOCKED"

	DefaultTTL = 30 * time.Minute
)

var (
	digestPattern      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	planIDPattern      = regexp.MustCompile(`^plan-[0-9a-f]{64}$`)
	operationIDPattern = regexp.MustCompile(`^operation-[0-9a-f]{64}$`)
	nodePattern        = regexp.MustCompile(`^k8s-[1-8]$`)
	workerPattern      = regexp.MustCompile(`^k8s-[3-8]$`)
)

type Plan struct {
	APIVersion            string               `json:"apiVersion"`
	Kind                  string               `json:"kind"`
	PlanID                string               `json:"planId"`
	PlanDigest            string               `json:"planDigest"`
	EnvironmentID         string               `json:"environmentId"`
	Action                string               `json:"action"`
	Disposition           string               `json:"disposition"`
	CreatedAt             string               `json:"createdAt"`
	ExpiresAt             string               `json:"expiresAt"`
	RiskLevel             string               `json:"riskLevel"`
	Basis                 Basis                `json:"basis"`
	Target                Target               `json:"target"`
	AffectedResources     []string             `json:"affectedResources"`
	Preconditions         []string             `json:"preconditions"`
	Blockers              []string             `json:"blockers"`
	RejectionConditions   []string             `json:"rejectionConditions"`
	IrreversibleActions   []string             `json:"irreversibleActions"`
	DataImpact            []string             `json:"dataImpact"`
	ExpectedDisruption    []string             `json:"expectedDisruption"`
	ApprovalScope         string               `json:"approvalScope"`
	AcceptanceRefs        []string             `json:"acceptanceRefs"`
	Steps                 []Step               `json:"steps"`
	Maintenance           *MaintenanceEvidence `json:"maintenance,omitempty"`
	RecoveryOfOperationID string               `json:"recoveryOfOperationId,omitempty"`
}

type Basis struct {
	ConfigDigest string `json:"configDigest"`
	// EnvironmentConfigDigest binds the typed declarative configuration used
	// by the execution boundary. It is optional only for historical/read-only
	// artifacts; every new managed mutation Plan is populated by the
	// Application Service before persistence.
	EnvironmentConfigDigest string `json:"environmentConfigDigest,omitempty"`
	ManagedStateDigest      string `json:"managedStateDigest"`
	ObservedStateDigest     string `json:"observedStateDigest"`
	InventoryDigest         string `json:"inventoryDigest,omitempty"`
	DisruptionDigest        string `json:"disruptionDigest,omitempty"`
}

type Target struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type Step struct {
	ID             string   `json:"id"`
	Code           string   `json:"code"`
	Resource       string   `json:"resource"`
	Postconditions []string `json:"postconditions"`
	AcceptanceRefs []string `json:"acceptanceRefs"`
}

type semanticPlan struct {
	APIVersion            string               `json:"apiVersion"`
	Kind                  string               `json:"kind"`
	EnvironmentID         string               `json:"environmentId"`
	Action                string               `json:"action"`
	Disposition           string               `json:"disposition"`
	RiskLevel             string               `json:"riskLevel"`
	Basis                 Basis                `json:"basis"`
	Target                Target               `json:"target"`
	AffectedResources     []string             `json:"affectedResources"`
	Preconditions         []string             `json:"preconditions"`
	Blockers              []string             `json:"blockers"`
	RejectionConditions   []string             `json:"rejectionConditions"`
	IrreversibleActions   []string             `json:"irreversibleActions"`
	DataImpact            []string             `json:"dataImpact"`
	ExpectedDisruption    []string             `json:"expectedDisruption"`
	ApprovalScope         string               `json:"approvalScope"`
	AcceptanceRefs        []string             `json:"acceptanceRefs"`
	Steps                 []Step               `json:"steps"`
	Maintenance           *MaintenanceEvidence `json:"maintenance,omitempty"`
	RecoveryOfOperationID string               `json:"recoveryOfOperationId,omitempty"`
}

func (p Plan) semantic() semanticPlan {
	return semanticPlan{
		APIVersion: p.APIVersion, Kind: p.Kind, EnvironmentID: p.EnvironmentID,
		Action: p.Action, Disposition: p.Disposition, RiskLevel: p.RiskLevel,
		Basis: p.Basis, Target: p.Target, AffectedResources: nonNil(p.AffectedResources),
		Preconditions: nonNil(p.Preconditions), Blockers: nonNil(p.Blockers),
		RejectionConditions: nonNil(p.RejectionConditions), IrreversibleActions: nonNil(p.IrreversibleActions),
		DataImpact: nonNil(p.DataImpact), ExpectedDisruption: nonNil(p.ExpectedDisruption),
		ApprovalScope: p.ApprovalScope, AcceptanceRefs: nonNil(p.AcceptanceRefs), Steps: nonNilSteps(p.Steps),
		Maintenance: p.Maintenance, RecoveryOfOperationID: p.RecoveryOfOperationID,
	}
}

func (p Plan) ExpectedDigest() (string, error) {
	return digest.Sum(p.semantic())
}

// ExpectedID derives the immutable plan instance identity from the semantic
// digest and the exact validity window. This binds timestamps that are
// deliberately excluded from PlanDigest to PlanID instead.
func (p Plan) ExpectedID() (string, error) {
	instanceDigest, err := digest.Sum(struct {
		PlanDigest string `json:"planDigest"`
		CreatedAt  string `json:"createdAt"`
		ExpiresAt  string `json:"expiresAt"`
	}{PlanDigest: p.PlanDigest, CreatedAt: p.CreatedAt, ExpiresAt: p.ExpiresAt})
	if err != nil {
		return "", err
	}
	return "plan-" + strings.TrimPrefix(instanceDigest, "sha256:"), nil
}

func (p Plan) Expired(now time.Time) (bool, error) {
	expiresAt, err := time.Parse(time.RFC3339Nano, p.ExpiresAt)
	if err != nil {
		return false, fmt.Errorf("expiresAt is invalid: %w", err)
	}
	return !now.UTC().Before(expiresAt), nil
}

func Validate(p Plan) error {
	if p.APIVersion != APIVersion || p.Kind != Kind {
		return fmt.Errorf("plan identity is invalid")
	}
	if !planIDPattern.MatchString(p.PlanID) {
		return fmt.Errorf("planId is invalid")
	}
	if strings.TrimSpace(p.EnvironmentID) == "" || len(p.EnvironmentID) > 128 {
		return fmt.Errorf("environmentId is required")
	}
	if !supportedAction(p.Action) {
		return fmt.Errorf("unsupported plan action %q", p.Action)
	}
	if p.Action == ActionNodeAddRecovery || p.Action == ActionNodeRemoveRecovery {
		if !operationIDPattern.MatchString(p.RecoveryOfOperationID) {
			return fmt.Errorf("recoveryOfOperationId is invalid")
		}
	} else if p.RecoveryOfOperationID != "" {
		return fmt.Errorf("recoveryOfOperationId is only valid for node.add.recover")
	}
	if !validTarget(p.Action, p.Target) {
		return fmt.Errorf("plan target is invalid")
	}
	if p.RiskLevel != "R0" && p.RiskLevel != "R1" && p.RiskLevel != "R2" && p.RiskLevel != "R3" {
		return fmt.Errorf("riskLevel is invalid")
	}
	for name, value := range map[string]string{
		"planDigest":          p.PlanDigest,
		"configDigest":        p.Basis.ConfigDigest,
		"managedStateDigest":  p.Basis.ManagedStateDigest,
		"observedStateDigest": p.Basis.ObservedStateDigest,
	} {
		if !digestPattern.MatchString(value) {
			return fmt.Errorf("%s is invalid", name)
		}
	}
	if p.Basis.EnvironmentConfigDigest != "" && !digestPattern.MatchString(p.Basis.EnvironmentConfigDigest) {
		return fmt.Errorf("environmentConfigDigest is invalid")
	}
	if err := validateMaintenance(p); err != nil {
		return err
	}
	createdAt, err := time.Parse(time.RFC3339Nano, p.CreatedAt)
	if err != nil {
		return fmt.Errorf("createdAt is invalid: %w", err)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, p.ExpiresAt)
	if err != nil || !expiresAt.After(createdAt) {
		return fmt.Errorf("expiresAt is invalid")
	}
	if expiresAt.Sub(createdAt) != DefaultTTL {
		return fmt.Errorf("plan validity window must be exactly %s", DefaultTTL)
	}
	switch p.Disposition {
	case DispositionActionRequired:
		if len(p.Steps) == 0 || len(p.Blockers) != 0 || p.RiskLevel == "R0" {
			return fmt.Errorf("ACTION_REQUIRED plan has invalid steps, blockers, or risk")
		}
	case DispositionNoop:
		if len(p.Steps) != 0 || len(p.Blockers) != 0 || p.RiskLevel != "R0" {
			return fmt.Errorf("NOOP plan has invalid steps, blockers, or risk")
		}
	case DispositionBlocked:
		if len(p.Steps) != 0 || len(p.Blockers) == 0 || p.RiskLevel != "R0" {
			return fmt.Errorf("BLOCKED plan has invalid steps, blockers, or risk")
		}
	default:
		return fmt.Errorf("disposition is invalid")
	}
	expected, err := p.ExpectedDigest()
	if err != nil {
		return err
	}
	if p.PlanDigest != expected {
		return fmt.Errorf("planDigest does not match plan semantics")
	}
	expectedID, err := p.ExpectedID()
	if err != nil {
		return err
	}
	if p.PlanID != expectedID {
		return fmt.Errorf("planId does not match plan digest and validity window")
	}
	return nil
}

func supportedAction(action string) bool {
	switch action {
	case ActionVMStart, ActionVMStop, ActionVMRestart, ActionClusterDeploy, ActionClusterStart, ActionClusterStop, ActionClusterRestart, ActionClusterDestroy, ActionNodeAdd, ActionNodeRemove, ActionNodeAddRecovery, ActionNodeRemoveRecovery:
		return true
	default:
		return false
	}
}

func validTarget(action string, target Target) bool {
	if action == ActionClusterDeploy || action == ActionClusterStart || action == ActionClusterStop || action == ActionClusterRestart || action == ActionClusterDestroy {
		return target.Kind == "Cluster" && target.Name == "cluster"
	}
	if action == ActionNodeAdd || action == ActionNodeRemove || action == ActionNodeAddRecovery || action == ActionNodeRemoveRecovery {
		return target.Kind == "Node" && workerPattern.MatchString(target.Name)
	}
	return target.Kind == "VirtualMachine" && nodePattern.MatchString(target.Name)
}

func validateMaintenance(p Plan) error {
	switch p.Action {
	case ActionVMStart:
		if p.Maintenance != nil || p.Basis.InventoryDigest != "" || p.Basis.DisruptionDigest != "" {
			return fmt.Errorf("vm.start Plan must not carry maintenance evidence")
		}
	case ActionVMStop, ActionVMRestart:
		if p.Disposition != DispositionActionRequired {
			if p.Maintenance != nil || p.Basis.InventoryDigest != "" || p.Basis.DisruptionDigest != "" {
				return fmt.Errorf("non-actionable maintenance Plan must not carry stale safety evidence")
			}
			return nil
		}
		if p.Maintenance == nil || !digestPattern.MatchString(p.Basis.InventoryDigest) || !digestPattern.MatchString(p.Basis.DisruptionDigest) {
			return fmt.Errorf("actionable maintenance Plan requires safety evidence")
		}
		if err := p.Maintenance.Validate(p.Action); err != nil {
			return fmt.Errorf("maintenance evidence is invalid: %w", err)
		}
		if p.Basis.InventoryDigest != p.Maintenance.Topology.InventoryDigest || p.Basis.DisruptionDigest != p.Maintenance.Disruption.Digest {
			return fmt.Errorf("maintenance basis digests do not match embedded evidence")
		}
		role, found := p.Maintenance.Role(p.Target.Name)
		if !found {
			return fmt.Errorf("maintenance evidence does not contain Plan target")
		}
		if p.Target.Name == "k8s-1" || role == topologyRolePrimary {
			return fmt.Errorf("single-node lifecycle does not support the primary control-plane/etcd node")
		}
		wantRisk := "R2"
		if role == topologyRoleService {
			wantRisk = "R3"
		}
		if role != topologyRoleWorker && role != topologyRoleService {
			return fmt.Errorf("maintenance target role is unsupported")
		}
		if p.RiskLevel != wantRisk || p.ApprovalScope != p.Action+":"+p.Target.Name {
			return fmt.Errorf("maintenance riskLevel or approvalScope is invalid")
		}
	case ActionClusterStart, ActionClusterStop, ActionClusterRestart:
		if p.Disposition != DispositionActionRequired {
			if p.Maintenance != nil || p.Basis.InventoryDigest != "" {
				return fmt.Errorf("non-actionable cluster lifecycle Plan must not carry stale inventory evidence")
			}
			return nil
		}
		if p.Disposition != DispositionActionRequired || p.Maintenance != nil || !digestPattern.MatchString(p.Basis.InventoryDigest) {
			return fmt.Errorf("cluster lifecycle Plan requires immutable inventory evidence")
		}
		if p.RiskLevel != "R3" || p.ApprovalScope != p.Action+":cluster" {
			return fmt.Errorf("cluster lifecycle riskLevel or approvalScope is invalid")
		}
	case ActionClusterDeploy, ActionClusterDestroy, ActionNodeAdd, ActionNodeRemove, ActionNodeAddRecovery, ActionNodeRemoveRecovery:
		if p.Disposition != DispositionActionRequired {
			if p.Basis.InventoryDigest != "" || p.Basis.DisruptionDigest != "" || p.Maintenance != nil {
				return fmt.Errorf("non-actionable environment mutation Plan must not carry stale safety evidence")
			}
			return nil
		}
		if !digestPattern.MatchString(p.Basis.InventoryDigest) {
			return fmt.Errorf("actionable environment mutation Plan requires immutable inventory evidence")
		}
		needsDisruption := nodeAddRecoveryNeedsDisruptionEvidence(p)
		if needsDisruption {
			if p.Maintenance == nil || !digestPattern.MatchString(p.Basis.DisruptionDigest) {
				return fmt.Errorf("recover-add remove-node requires immutable disruption evidence")
			}
			if err := p.Maintenance.Validate(ActionNodeAddRecovery); err != nil {
				return fmt.Errorf("recover-add disruption evidence is invalid: %w", err)
			}
			if p.Basis.InventoryDigest != p.Maintenance.Topology.InventoryDigest || p.Basis.DisruptionDigest != p.Maintenance.Disruption.Digest {
				return fmt.Errorf("recover-add basis digests do not match embedded disruption evidence")
			}
			if p.Maintenance.Disruption.Snapshot.TargetNode.Name != p.Target.Name {
				return fmt.Errorf("recover-add disruption evidence does not match Plan target")
			}
			if role, found := p.Maintenance.Role(p.Target.Name); !found || role != topologyRoleWorker {
				return fmt.Errorf("recover-add disruption target is not an ordinary Worker")
			}
		} else if p.Maintenance != nil || p.Basis.DisruptionDigest != "" {
			return fmt.Errorf("environment mutation without recover-add remove-node must not carry disruption evidence")
		}
		if (p.Action == ActionClusterDeploy || p.Action == ActionClusterDestroy) && (p.Target.Kind != "Cluster" || p.Target.Name != "cluster" || p.RiskLevel != "R3" || p.ApprovalScope != p.Action+":cluster") {
			return fmt.Errorf("cluster mutation riskLevel or approvalScope is invalid")
		}
		if p.Action == ActionNodeAdd && (p.Target.Kind != "Node" || !workerPattern.MatchString(p.Target.Name) || (p.RiskLevel != "R2" && p.RiskLevel != "R3") || p.ApprovalScope != p.Action+":"+p.Target.Name) {
			return fmt.Errorf("node.add target or approvalScope is invalid")
		}
		if (p.Action == ActionNodeRemove || p.Action == ActionNodeAddRecovery || p.Action == ActionNodeRemoveRecovery) && (p.Target.Kind != "Node" || !workerPattern.MatchString(p.Target.Name) || p.RiskLevel != "R2" || p.ApprovalScope != p.Action+":"+p.Target.Name) {
			return fmt.Errorf("node mutation target or approvalScope is invalid")
		}
	default:
		return fmt.Errorf("unsupported Plan action")
	}
	return nil
}

func nodeAddRecoveryNeedsDisruptionEvidence(p Plan) bool {
	if p.Action != ActionNodeAddRecovery {
		return false
	}
	for _, step := range p.Steps {
		if step.Code == "KUBESPRAY_REMOVE_NODE" {
			return true
		}
	}
	return false
}

const (
	topologyRolePrimary = "control-plane-etcd-worker"
	topologyRoleService = "upm-service-worker"
	topologyRoleWorker  = "worker"
)

// ValidateTiming applies checks relative to a caller-supplied clock. Store
// reads intentionally use Validate only, so an immutable historical plan
// remains readable for audit after it expires.
func ValidateTiming(p Plan, now time.Time) error {
	if err := Validate(p); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("validation time is required")
	}
	createdAt, _ := time.Parse(time.RFC3339Nano, p.CreatedAt)
	if createdAt.After(now.UTC()) {
		return fmt.Errorf("createdAt is in the future")
	}
	expired, err := p.Expired(now)
	if err != nil {
		return err
	}
	if expired {
		return fmt.Errorf("plan is expired")
	}
	return nil
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func nonNilSteps(values []Step) []Step {
	if values == nil {
		return []Step{}
	}
	return values
}
