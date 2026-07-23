package app

import (
	"fmt"
	"strings"

	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upminventory "github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	upmtopology "github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// clusterAdmission is the fresh, read-only proof consumed before creating a
// cluster Claim. It intentionally contains no command or executor input.
type clusterAdmission struct {
	Topology   upmtopology.Binding
	PowerState string
}

func (s *Service) verifyClusterAdmission(deployment upmcontext.Deployment, config upmconfig.Config, candidate upmplan.Plan, observed vm.List) (clusterAdmission, *Error) {
	proof := clusterAdmission{}
	if !clusterApprovalCandidate(candidate) {
		return proof, clusterAdmissionError("UPMCTL_CLUSTER_PLAN_INVALID", "cluster Apply requires a closed actionable R3 cluster Plan", "generate a fresh supported cluster Plan", 3)
	}
	inventoryResult, err := upminventory.Load(deployment.Workspace, lifecycleExpectedNodeNames(config))
	if err != nil {
		return proof, lifecycleInventoryError(err)
	}
	binding, err := upmtopology.Bind(inventoryResult)
	if err != nil {
		return proof, clusterAdmissionError("UPMCTL_CLUSTER_TOPOLOGY_INVALID", err.Error(), "restore the fixed Kubespray inventory and generate a new cluster Plan", 3)
	}
	if binding.InventoryDigest != candidate.Basis.InventoryDigest {
		return proof, clusterAdmissionError("UPMCTL_CLUSTER_INVENTORY_DRIFT", "fresh Kubespray inventory does not match the immutable Plan", "generate a new Plan after reviewing topology changes", 3)
	}
	powerState := clusterPowerState(observed, binding)
	if powerState != expectedClusterPowerState(candidate.Action) {
		return proof, clusterAdmissionError("UPMCTL_CLUSTER_POWER_STATE_DRIFT", fmt.Sprintf("fresh cluster power state is %s, want %s", powerState, expectedClusterPowerState(candidate.Action)), "restore a uniform cluster state and generate a new Plan", 3)
	}
	if !clusterObservationSafe(candidate.Action, observed, powerState) {
		return proof, clusterAdmissionError("UPMCTL_CLUSTER_OBSERVATION_UNSAFE", "fresh cluster observation is incomplete or contains an unsafe identity finding", "restore complete Vagrant, libvirt and Kubernetes observation before retrying", 3)
	}
	for _, node := range binding.Nodes {
		machine, found := findMachine(observed, node.Name)
		if !found || !machine.Expected || !machine.Managed || machine.Role != node.Role || machine.Identity.VagrantMachine != node.Name || strings.TrimSpace(machine.Identity.LibvirtUUID) == "" || strings.TrimSpace(machine.Identity.DomainName) == "" {
			return proof, clusterAdmissionError("UPMCTL_CLUSTER_IDENTITY_DRIFT", fmt.Sprintf("fresh identity for %s does not match the bound topology", node.Name), "do not execute; repair identity observation and generate a new Plan", 3)
		}
		if powerState == "RUNNING" && (!machine.Kubernetes.Present || !machine.Kubernetes.Ready || machine.Identity.KubernetesNode != node.Name || machine.Identity.KubernetesNodeUID == "" || machine.Network.InternalIP == "") {
			return proof, clusterAdmissionError("UPMCTL_CLUSTER_NODE_NOT_READY", fmt.Sprintf("fresh Kubernetes identity for %s is not complete and Ready", node.Name), "restore the cluster Node identity and generate a new Plan", 3)
		}
	}
	proof.Topology, proof.PowerState = binding, powerState
	return proof, nil
}

func expectedClusterPowerState(action string) string {
	if action == upmplan.ActionClusterStart {
		return "STOPPED"
	}
	return "RUNNING"
}

func clusterObservationSafe(action string, observed vm.List, powerState string) bool {
	if powerState != "STOPPED" || action != upmplan.ActionClusterStart {
		return observedStateSafe(observed)
	}
	// A fully stopped cluster is expected to have no Kubernetes API. Vagrant,
	// libvirt and the negative SSH probes remain required; only the API source
	// is allowed to be unavailable at this start boundary.
	if observed.Sources.Vagrant != "observed" || observed.Sources.Libvirt != "observed" || observed.Sources.KubernetesAPI != "unavailable" {
		return false
	}
	for _, finding := range observed.Findings {
		if strings.Contains(finding.Code, "UNEXPECTED") || strings.Contains(finding.Code, "DUPLICATE") || strings.Contains(finding.Code, "INVALID") {
			return false
		}
	}
	for _, machine := range observed.Machines {
		if machine.Health == "ORPHANED" || machine.Health == "INCONSISTENT" || machine.Health == "MISSING" || machine.Health == "UNKNOWN" {
			return false
		}
	}
	return true
}

func clusterAdmissionError(code, message, remediation string, exitCode int) *Error {
	return &Error{Code: code, Message: message, Remediation: remediation, ExitCode: exitCode}
}
