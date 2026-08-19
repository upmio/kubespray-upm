package plan

import (
	"fmt"
	"strings"

	"github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

// MaintenanceEvidence is the immutable, structured workload/storage safety
// proof required by actionable M1 vm.stop/vm.restart Plans and by the
// recover-add variant that will invoke remove-node. It contains no executable
// command, kubeconfig, raw kubectl output, or credential. Fresh admission must
// obtain an equivalent evidence digest before mutation.
type MaintenanceEvidence struct {
	Topology     topology.Binding  `json:"topology"`
	Disruption   disruption.Result `json:"disruption"`
	TargetBootID string            `json:"targetBootId,omitempty"`
}

func NewMaintenanceEvidence(binding topology.Binding, safety disruption.Result) (MaintenanceEvidence, error) {
	value := MaintenanceEvidence{Topology: binding, Disruption: safety, TargetBootID: safety.Snapshot.TargetNode.BootID}
	if err := value.Validate(""); err != nil {
		return MaintenanceEvidence{}, err
	}
	return value, nil
}

// Validate proves the evidence is internally consistent and safe for Plan
// creation. The optional action is used to apply restart's bootID requirement;
// an empty action is useful while constructing a generic evidence value.
func (e MaintenanceEvidence) Validate(action string) error {
	if err := topology.Validate(e.Topology); err != nil {
		return fmt.Errorf("topology: %w", err)
	}
	if err := disruption.ValidateResult(e.Disruption); err != nil {
		return fmt.Errorf("disruption: %w", err)
	}
	if !e.Disruption.Snapshot.Complete || !e.Disruption.Safe {
		return fmt.Errorf("disruption evidence is incomplete or not safe")
	}
	target := e.Disruption.Snapshot.TargetNode
	if target.Name == "" || target.UID == "" || !target.Ready || target.ControlPlane {
		return fmt.Errorf("disruption target identity or safety state is invalid")
	}
	if _, found := e.Topology.Role(target.Name); !found {
		return fmt.Errorf("disruption target is not a topology member")
	}
	if e.TargetBootID != target.BootID {
		return fmt.Errorf("target bootID does not match disruption evidence")
	}
	if len(e.TargetBootID) > 256 || strings.IndexFunc(e.TargetBootID, func(character rune) bool { return character < 0x20 || character == 0x7f }) >= 0 {
		return fmt.Errorf("target bootID is invalid")
	}
	if action == ActionVMRestart && e.TargetBootID == "" {
		return fmt.Errorf("restart requires a pre-operation Node bootID")
	}
	return nil
}

func (e MaintenanceEvidence) Role(node string) (string, bool) { return e.Topology.Role(node) }
