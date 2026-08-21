// Package operation defines and persists immutable operation intents and their
// append-only execution journals.
package operation

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/digest"
	"github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

const (
	APIVersion = "upmctl.upm.io/v1alpha1"

	KindOperation            = "Operation"
	KindJournalEntry         = "OperationJournalEntry"
	KindInspection           = "OperationInspection"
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
	RiskR1                   = "R1"
	RiskR2                   = "R2"
	RiskR3                   = "R3"
	ExecutorVagrantStart     = "VAGRANT_LIBVIRT_VM_START"
	ExecutorWorkflow         = "VAGRANT_LIBVIRT_VM_WORKFLOW"
	// EnvironmentPolicyCleanAllowlist is the legacy vm.start policy. Lifecycle
	// workflows persist their Vagrant and kubectl policies independently below.
	EnvironmentPolicyCleanAllowlist = "CLEAN_ALLOWLIST"
	// EnvironmentPolicyVagrantCleanAllowlist and
	// EnvironmentPolicyKubectlCleanAllowlist name the two distinct, closed
	// process-environment policies used by a Phase 3a workflow. The values are
	// policy identifiers only: individual environment values are deliberately
	// not persisted in an Operation.
	EnvironmentPolicyVagrantCleanAllowlist = "CLEAN_ALLOWLIST_VAGRANT_V1"
	EnvironmentPolicyKubectlCleanAllowlist = "CLEAN_ALLOWLIST_KUBECTL_V1"
	// Lifecycle timeout values are product policy, not CLI inputs. They are
	// persisted per command so an Operation can be independently audited even
	// when it contains both Vagrant and kubectl steps.
	LifecycleCordonExecutionTimeoutSeconds   = 120
	LifecycleDrainExecutionTimeoutSeconds    = 600
	LifecycleHaltExecutionTimeoutSeconds     = 300
	LifecycleStartExecutionTimeoutSeconds    = 1800
	LifecycleUncordonExecutionTimeoutSeconds = 120
	LifecyclePostconditionTimeoutSeconds     = 600
	CommandVagrantStart                      = "VAGRANT_LIBVIRT_VM_START"
	CommandVagrantStop                       = "VAGRANT_LIBVIRT_VM_STOP"
	CommandKubectlCordon                     = "KUBERNETES_NODE_CORDON"
	CommandKubectlDrain                      = "KUBERNETES_NODE_DRAIN"
	CommandKubectlUncordon                   = "KUBERNETES_NODE_UNCORDON"
	CommandVagrantProvision                  = "VAGRANT_LIBVIRT_CLUSTER_PROVISION"
	CommandVagrantGuestBaseline              = "VAGRANT_LIBVIRT_GUEST_BASELINE"
	CommandVagrantDestroy                    = "VAGRANT_LIBVIRT_CLUSTER_DESTROY"
	CommandKubesprayFacts                    = "KUBESPRAY_FACTS"
	CommandKubesprayScale                    = "KUBESPRAY_SCALE"
	CommandKubesprayRemoveNode               = "KUBESPRAY_REMOVE_NODE"
	CommandStateTopologyReconcile            = "UPMCTL_STATE_TOPOLOGY_RECONCILE"
	// CommandEnvironmentVerify is a durable, observation-only workflow
	// boundary.  It intentionally has no external argv: the Application
	// Service records a synthetic successful receipt only after the fresh
	// Vagrant/libvirt/Kubernetes observation satisfies the immutable verify
	// contract for the action.
	CommandEnvironmentVerify           = "UPMCTL_ENVIRONMENT_VERIFY"
	StepCodeClusterHalt                = "CLUSTER_VM_HALT"
	StepCodeClusterUp                  = "CLUSTER_VM_UP_NO_PROVISION"
	StepCodeClusterProvision           = "CLUSTER_PROVISION"
	StepCodeClusterDestroy             = "CLUSTER_DESTROY"
	StepCodeNodeAddVM                  = "NODE_ADD_VM"
	StepCodeNodeAddGuestBaseline       = "NODE_ADD_GUEST_BASELINE"
	StepCodeNodeAddFacts               = "NODE_ADD_FACTS"
	StepCodeNodeAddScale               = "NODE_ADD_SCALE"
	StepCodeNodeRemoveKubespray        = "NODE_REMOVE_KUBESPRAY"
	StepCodeNodeRemoveVM               = "NODE_REMOVE_VM"
	StepCodeNodeAddRecoveryVM          = "NODE_ADD_RECOVERY_VM"
	StepCodeNodeRemoveRecoveryTopology = "NODE_REMOVE_RECOVERY_TOPOLOGY"
	StepCodeEnvironmentVerify          = "ENVIRONMENT_VERIFY"
	// The following names document the Plan-level verification intent. The
	// durable Operation uses the single closed StepCodeEnvironmentVerify value
	// so its journal contract does not grow a command vocabulary per action.
	StepCodeVerifyCluster            = "VERIFY_CLUSTER"
	StepCodeVerifyClusterAbsent      = "VERIFY_CLUSTER_ABSENT"
	StepCodeVerifyNodeAdd            = "VERIFY_NODE_ADD"
	StepCodeVerifyNodeRemove         = "VERIFY_NODE_REMOVE"
	StepCodeVerifyNodeAddRecovery    = "VERIFY_NODE_ADD_RECOVERY"
	StepCodeVerifyNodeRemoveRecovery = "VERIFY_NODE_REMOVE_RECOVERY"
	ReceiptCommand                   = "COMMAND_COMPLETED"

	PayloadClaimRecorded       = "CLAIM_RECORDED"
	PayloadStepRunning         = "STEP_RUNNING"
	PayloadCommandCompleted    = "COMMAND_COMPLETED"
	PayloadObservation         = "OBSERVATION_RECORDED"
	PayloadStepCompleted       = "STEP_COMPLETED"
	PayloadOperationTerminal   = "OPERATION_TERMINAL"
	StepCodeVMStartNoProvision = "VM_START_NO_PROVISION"
	StepCodeVMStopGraceful     = "VM_STOP_GRACEFUL"
	StepCodeNodeCordon         = "NODE_CORDON"
	StepCodeNodeDrain          = "NODE_DRAIN"
	StepCodeNodeUncordon       = "NODE_UNCORDON"

	FailureSummaryCodeCommandExitNonzero = "COMMAND_EXIT_NONZERO"
	FailureSummaryCodeCommandStartError  = "COMMAND_START_ERROR"
	FailureSummaryCodeCommandTimedOut    = "COMMAND_TIMED_OUT"
	FailureSummaryCodeCommandSignaled    = "COMMAND_SIGNALED"
	FailureSummaryCodeCommandUnknown     = "COMMAND_OUTCOME_UNKNOWN"
)

var (
	digestPattern      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	operationIDPattern = regexp.MustCompile(`^operation-[0-9a-f]{64}$`)
	eventIDPattern     = regexp.MustCompile(`^event-[0-9a-f]{64}$`)
	planIDPattern      = regexp.MustCompile(`^plan-[0-9a-f]{64}$`)
	approvalIDPattern  = regexp.MustCompile(`^approval-[0-9a-f]{64}$`)
	claimIDPattern     = regexp.MustCompile(`^claim-[0-9a-f]{64}$`)
	environmentPattern = regexp.MustCompile(`^env-[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	workerPattern      = regexp.MustCompile(`^k8s-[3-8]$`)
	// Journal observations are also used by the fixed cluster workflow, whose
	// first/last step may be the control-plane node k8s-1.  VM lifecycle
	// admission still rejects k8s-1 before an Operation is created; this wider
	// journal pattern only permits recording an already-admitted cluster step.
	lifecyclePattern             = regexp.MustCompile(`^k8s-[1-8]$`)
	managedVMPattern             = regexp.MustCompile(`^k8s-[1-8]$`)
	scopePattern                 = regexp.MustCompile(`^vm\.(?:start|stop|restart):k8s-[3-8]$`)
	uuidPattern                  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	lockIDPattern                = regexp.MustCompile(`^lock-[0-9a-f]{64}$`)
	stepIDPattern                = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)
	reasonPattern                = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)
	guestTimeZonePattern         = regexp.MustCompile(`^[A-Za-z0-9_+.-]+(?:/[A-Za-z0-9_+.-]+)+$`)
	guestObservedTimeZonePattern = regexp.MustCompile(`^[A-Za-z0-9_+.-]+(?:/[A-Za-z0-9_+.-]+)*$`)
	guestVGPattern               = regexp.MustCompile(`^[A-Za-z0-9_+][A-Za-z0-9_.+-]{0,126}$`)
	guestFindingPattern          = regexp.MustCompile(`^GUEST_BASELINE_[A-Z0-9_]{1,96}$`)
	storageFindingPattern        = regexp.MustCompile(`^STORAGE_PRECONDITION_[A-Z0-9_]{1,96}$`)
	storageStableIDPattern       = regexp.MustCompile(`^/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-[0-7]$`)
	storageDevicePattern         = regexp.MustCompile(`^/dev/[A-Za-z0-9._+:/-]{1,240}$`)
)

type PlanBinding struct {
	PlanID     string `json:"planId"`
	PlanDigest string `json:"planDigest"`
}

type ApprovalBinding struct {
	ApprovalID     string `json:"approvalId"`
	ApprovalDigest string `json:"approvalDigest"`
}

type ClaimBinding struct {
	ClaimID     string `json:"claimId"`
	ClaimDigest string `json:"claimDigest"`
	ClaimedAt   string `json:"claimedAt"`
}

type EnvironmentBinding struct {
	EnvironmentID            string `json:"environmentId"`
	WorkspaceDigest          string `json:"workspaceDigest"`
	ManagedEnvironmentDigest string `json:"managedEnvironmentDigest"`
}

type Target struct {
	Kind               string  `json:"kind"`
	Name               string  `json:"name"`
	Role               string  `json:"role"`
	VagrantMachine     string  `json:"vagrantMachine"`
	LibvirtUUID        string  `json:"libvirtUUID"`
	KubernetesNodeName *string `json:"kubernetesNodeName"`
	KubernetesNodeUID  *string `json:"kubernetesNodeUID"`
	InternalIP         string  `json:"internalIP"`
	InitialHealth      string  `json:"initialHealth"`
	// InitialBootID is empty for vm.start. A lifecycle restart carries the
	// pre-mutation Kubernetes boot ID so the immutable Operation can prove a
	// real reboot before it restores scheduling.
	InitialBootID string `json:"initialBootId,omitempty"`
}

type Fencing struct {
	LockID string `json:"lockId"`
	Token  uint64 `json:"token"`
}

// BaselineSnapshot is the immutable, complete environment identity captured
// before the first mutation boundary. Recovery compares a fresh observation
// against this snapshot; a target-only observation is never sufficient to
// prove that unrelated managed machines were left unchanged.
type BaselineSnapshot struct {
	SourcesComplete           bool         `json:"sourcesComplete"`
	SourcesDigest             string       `json:"sourcesDigest"`
	EnvironmentFindingsDigest string       `json:"environmentFindingsDigest"`
	VMs                       []BaselineVM `json:"vms"`
}

type BaselineVM struct {
	Name         string `json:"name"`
	LibvirtUUID  string `json:"libvirtUUID"`
	Health       string `json:"health"`
	VagrantState string `json:"vagrantState"`
	LibvirtState string `json:"libvirtState"`
	// SSHHost and SSHPort are the endpoint observed at the immutable
	// lifecycle baseline. A stopped VM may not expose an endpoint during a
	// later read-only observation, so ValidateLifecycleBaseline can restore
	// this baseline projection before comparing the static digest. A newly
	// observed, non-empty endpoint must still match these values exactly.
	SSHHost                 string  `json:"sshHost,omitempty"`
	SSHPort                 int     `json:"sshPort,omitempty"`
	KubernetesNodeName      *string `json:"kubernetesNodeName"`
	KubernetesNodeUID       *string `json:"kubernetesNodeUID"`
	InternalIP              *string `json:"internalIP"`
	Cordoned                *bool   `json:"cordoned"`
	BootID                  string  `json:"bootId,omitempty"`
	DisksDigest             string  `json:"disksDigest"`
	MachineDigest           string  `json:"machineDigest"`
	VMStartStaticDigest     string  `json:"vmStartStaticDigest"`
	VMLifecycleStaticDigest string  `json:"vmLifecycleStaticDigest"`
}

// NewBaselineSnapshot canonicalizes the complete VM observation into the
// immutable proof carried by an Operation. Both Apply and Resume use this
// helper so their allowed-delta comparison cannot drift independently.
func NewBaselineSnapshot(observed vm.List, target string) (BaselineSnapshot, error) {
	if !managedVMPattern.MatchString(target) {
		return BaselineSnapshot{}, fmt.Errorf("baseline target is invalid")
	}
	sourcesDigest, err := plan.SourcesDigest(observed.Sources)
	if err != nil {
		return BaselineSnapshot{}, fmt.Errorf("digest baseline sources: %w", err)
	}
	environmentFindings := make([]vm.Finding, 0, len(observed.Findings))
	for _, finding := range observed.Findings {
		if finding.Resource != target {
			environmentFindings = append(environmentFindings, finding)
		}
	}
	findingsDigest, err := plan.EnvironmentFindingsDigest(environmentFindings)
	if err != nil {
		return BaselineSnapshot{}, fmt.Errorf("digest baseline findings: %w", err)
	}
	machines := append([]vm.Machine(nil), observed.Machines...)
	sort.Slice(machines, func(i, j int) bool { return machines[i].Name < machines[j].Name })
	result := BaselineSnapshot{
		SourcesComplete:           observed.Sources.Vagrant == "observed" && observed.Sources.Libvirt == "observed" && observed.Sources.Kubernetes == "observed" && observed.Sources.KubernetesAPI == "reachable",
		SourcesDigest:             sourcesDigest,
		EnvironmentFindingsDigest: findingsDigest,
		VMs:                       make([]BaselineVM, 0, len(machines)),
	}
	for _, machine := range machines {
		if !machine.Managed {
			continue
		}
		machineDigest, err := plan.MachineDigest(machine)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest baseline machine %q: %w", machine.Name, err)
		}
		staticDigest, err := plan.VMStartStaticDigest(machine)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest baseline static machine %q: %w", machine.Name, err)
		}
		lifecycleStaticDigest, err := plan.VMLifecycleStaticDigest(machine)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest baseline lifecycle static machine %q: %w", machine.Name, err)
		}
		disksDigest, err := plan.DisksDigest(machine.Resources.ObservedDisks)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest baseline disks %q: %w", machine.Name, err)
		}
		baseline := BaselineVM{Name: machine.Name, LibvirtUUID: machine.Identity.LibvirtUUID,
			Health: machine.Health, VagrantState: machine.VagrantState, LibvirtState: machine.LibvirtState,
			SSHHost: machine.Network.SSHHost, SSHPort: machine.Network.SSHPort,
			DisksDigest: disksDigest, MachineDigest: machineDigest, VMStartStaticDigest: staticDigest, VMLifecycleStaticDigest: lifecycleStaticDigest}
		if machine.Identity.KubernetesNode != "" {
			baseline.KubernetesNodeName = stringPointer(machine.Identity.KubernetesNode)
			baseline.KubernetesNodeUID = stringPointer(machine.Identity.KubernetesNodeUID)
			baseline.InternalIP = stringPointer(machine.Network.InternalIP)
			cordoned := machine.Kubernetes.Unschedulable
			baseline.Cordoned = &cordoned
		}
		result.VMs = append(result.VMs, baseline)
	}
	return result, nil
}

// clusterBaselineSourcesComplete allows the expected negative Kubernetes API
// observation at the fully stopped cluster.start boundary. Vagrant/libvirt
// and every managed VM identity remain mandatory; an unavailable API is not
// evidence of a healthy cluster, only the known pre-start state.
func clusterBaselineSourcesComplete(observed vm.List) bool {
	if observed.Sources.Vagrant != "observed" || observed.Sources.Libvirt != "observed" {
		return false
	}
	if observed.Sources.Kubernetes == "observed" && observed.Sources.KubernetesAPI == "reachable" {
		return true
	}
	if observed.Sources.KubernetesAPI != "unavailable" {
		return false
	}
	for _, machine := range observed.Machines {
		if machine.Managed && machine.Health != "STOPPED" {
			return false
		}
	}
	return true
}

// NewClusterBaselineSnapshot is the whole-environment counterpart to
// NewBaselineSnapshot. A cluster lifecycle has no single dynamic target, so
// it binds every managed VM and every environment finding before any command
// boundary. Future postconditions may allow only the explicitly active node's
// state to change; they must never omit unrelated cluster evidence.
func NewClusterBaselineSnapshot(observed vm.List) (BaselineSnapshot, error) {
	sourcesDigest, err := plan.SourcesDigest(observed.Sources)
	if err != nil {
		return BaselineSnapshot{}, fmt.Errorf("digest cluster baseline sources: %w", err)
	}
	findingsDigest, err := plan.EnvironmentFindingsDigest(observed.Findings)
	if err != nil {
		return BaselineSnapshot{}, fmt.Errorf("digest cluster baseline findings: %w", err)
	}
	machines := append([]vm.Machine(nil), observed.Machines...)
	sort.Slice(machines, func(i, j int) bool { return machines[i].Name < machines[j].Name })
	result := BaselineSnapshot{
		SourcesComplete:           clusterBaselineSourcesComplete(observed),
		SourcesDigest:             sourcesDigest,
		EnvironmentFindingsDigest: findingsDigest,
		VMs:                       make([]BaselineVM, 0, len(machines)),
	}
	for _, machine := range machines {
		// A fresh cluster.deploy Plan is allowed to start from a workspace whose
		// Vagrant definitions exist but whose machines are not created yet. Such
		// expected placeholders have no durable identity and therefore do not
		// belong in the immutable identity baseline.
		if !machine.Managed || machine.Identity.LibvirtUUID == "" {
			continue
		}
		machineDigest, err := plan.MachineDigest(machine)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest cluster baseline machine %q: %w", machine.Name, err)
		}
		startDigest, err := plan.VMStartStaticDigest(machine)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest cluster baseline static machine %q: %w", machine.Name, err)
		}
		lifecycleDigest, err := plan.VMLifecycleStaticDigest(machine)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest cluster baseline lifecycle machine %q: %w", machine.Name, err)
		}
		disksDigest, err := plan.DisksDigest(machine.Resources.ObservedDisks)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest cluster baseline disks %q: %w", machine.Name, err)
		}
		item := BaselineVM{Name: machine.Name, LibvirtUUID: machine.Identity.LibvirtUUID, Health: machine.Health, VagrantState: machine.VagrantState, LibvirtState: machine.LibvirtState, SSHHost: machine.Network.SSHHost, SSHPort: machine.Network.SSHPort, DisksDigest: disksDigest, MachineDigest: machineDigest, VMStartStaticDigest: startDigest, VMLifecycleStaticDigest: lifecycleDigest}
		item.BootID = machine.Kubernetes.BootID
		if machine.Identity.KubernetesNode != "" {
			nodeName, nodeUID, internalIP := machine.Identity.KubernetesNode, machine.Identity.KubernetesNodeUID, machine.Network.InternalIP
			cordoned := machine.Kubernetes.Unschedulable
			item.KubernetesNodeName, item.KubernetesNodeUID, item.InternalIP, item.Cordoned = &nodeName, &nodeUID, &internalIP, &cordoned
		}
		result.VMs = append(result.VMs, item)
	}
	return result, nil
}

// NewEnvironmentBaselineSnapshot is the broader baseline used by declarative
// environment mutations. Unlike cluster lifecycle, cluster.deploy may start
// from an empty Vagrant/libvirt workspace, so an unavailable Kubernetes API is
// acceptable only when no managed VM is present. Existing identities and
// static VM evidence remain fully bound.
func NewEnvironmentBaselineSnapshot(observed vm.List) (BaselineSnapshot, error) {
	sourcesDigest, err := plan.SourcesDigest(observed.Sources)
	if err != nil {
		return BaselineSnapshot{}, fmt.Errorf("digest environment baseline sources: %w", err)
	}
	findingsDigest, err := plan.EnvironmentFindingsDigest(observed.Findings)
	if err != nil {
		return BaselineSnapshot{}, fmt.Errorf("digest environment baseline findings: %w", err)
	}
	managedCount := 0
	for _, machine := range observed.Machines {
		// The observer retains config-declared not_created placeholders after
		// cluster.destroy. They are not live managed VMs and must not make an
		// empty deploy baseline invalid.
		if machine.Managed && machine.Identity.LibvirtUUID != "" {
			managedCount++
		}
	}
	complete := observed.Sources.Vagrant == "observed" && observed.Sources.Libvirt == "observed" &&
		(observed.Sources.KubernetesAPI == "reachable" || managedCount == 0)
	result := BaselineSnapshot{SourcesComplete: complete, SourcesDigest: sourcesDigest, EnvironmentFindingsDigest: findingsDigest, VMs: make([]BaselineVM, 0, managedCount)}
	machines := append([]vm.Machine(nil), observed.Machines...)
	sort.Slice(machines, func(i, j int) bool { return machines[i].Name < machines[j].Name })
	for _, machine := range machines {
		if !machine.Managed {
			continue
		}
		if machine.Identity.LibvirtUUID == "" {
			if machine.VagrantState == "not_created" {
				continue
			}
			return BaselineSnapshot{}, fmt.Errorf("environment baseline machine %q has no libvirt identity", machine.Name)
		}
		machineDigest, err := plan.MachineDigest(machine)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest environment baseline machine %q: %w", machine.Name, err)
		}
		startDigest, err := plan.VMStartStaticDigest(machine)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest environment baseline start identity %q: %w", machine.Name, err)
		}
		lifecycleDigest, err := plan.VMLifecycleStaticDigest(machine)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest environment baseline lifecycle identity %q: %w", machine.Name, err)
		}
		disksDigest, err := plan.DisksDigest(machine.Resources.ObservedDisks)
		if err != nil {
			return BaselineSnapshot{}, fmt.Errorf("digest environment baseline disks %q: %w", machine.Name, err)
		}
		item := BaselineVM{Name: machine.Name, LibvirtUUID: machine.Identity.LibvirtUUID, Health: machine.Health, VagrantState: machine.VagrantState, LibvirtState: machine.LibvirtState, SSHHost: machine.Network.SSHHost, SSHPort: machine.Network.SSHPort, DisksDigest: disksDigest, MachineDigest: machineDigest, VMStartStaticDigest: startDigest, VMLifecycleStaticDigest: lifecycleDigest}
		if machine.Identity.KubernetesNode != "" {
			name, uid, ip := machine.Identity.KubernetesNode, machine.Identity.KubernetesNodeUID, machine.Network.InternalIP
			cordoned := machine.Kubernetes.Unschedulable
			item.KubernetesNodeName, item.KubernetesNodeUID, item.InternalIP, item.Cordoned = &name, &uid, &ip, &cordoned
		}
		result.VMs = append(result.VMs, item)
	}
	return result, nil
}

// ValidateClusterIdentityBaseline compares the immutable identity portion of
// a cluster observation while allowing the power/readiness/source fields to
// evolve as each fixed Vagrant step completes.  A fully stopped cluster may
// legitimately lose the Kubernetes API, so Kubernetes-only projections are
// compared when present but are not treated as an identity replacement.
func ValidateClusterIdentityBaseline(intent Operation, observed vm.List) error {
	if !isClusterAction(intent.Action) {
		return fmt.Errorf("operation is not a cluster workflow")
	}
	fresh, err := NewClusterBaselineSnapshot(observed)
	if err != nil {
		return fmt.Errorf("build fresh cluster baseline: %w", err)
	}
	if len(fresh.VMs) != len(intent.Baseline.VMs) {
		return fmt.Errorf("managed VM membership changed from the cluster baseline")
	}
	for index := range intent.Baseline.VMs {
		before, after := intent.Baseline.VMs[index], fresh.VMs[index]
		if before.Name != after.Name || !strings.EqualFold(before.LibvirtUUID, after.LibvirtUUID) {
			return fmt.Errorf("cluster VM identity changed for %q", before.Name)
		}
		if before.DisksDigest != after.DisksDigest {
			return fmt.Errorf("cluster VM static identity changed for %q", before.Name)
		}
		if observed.Sources.KubernetesAPI == "reachable" {
			if before.KubernetesNodeUID != nil && after.KubernetesNodeUID != nil && *before.KubernetesNodeUID != *after.KubernetesNodeUID {
				return fmt.Errorf("cluster Kubernetes Node identity changed for %q", before.Name)
			}
			if before.InternalIP != nil && after.InternalIP != nil && *before.InternalIP != *after.InternalIP {
				return fmt.Errorf("cluster InternalIP identity changed for %q", before.Name)
			}
		}
	}
	return nil
}

func stringPointer(value string) *string { return &value }

type Executor struct {
	Kind string `json:"kind"`
	// The following fields are the closed, single-command vm.start executor
	// binding. They are intentionally absent from lifecycle workflows, whose
	// mixed Vagrant/kubectl boundary uses LifecycleBinding instead.
	ExecutablePathDigest        string   `json:"executablePathDigest,omitempty"`
	Arguments                   []string `json:"arguments,omitempty"`
	WorkingDirectoryDigest      string   `json:"workingDirectoryDigest,omitempty"`
	EnvironmentPolicy           string   `json:"environmentPolicy,omitempty"`
	ExecutionTimeoutSeconds     int      `json:"executionTimeoutSeconds,omitempty"`
	PostconditionTimeoutSeconds int      `json:"postconditionTimeoutSeconds,omitempty"`
	// LifecycleBinding is required for vm.stop and vm.restart. It separately
	// binds every executable/credential/workspace boundary, environment policy,
	// and fixed command timeout used by the immutable workflow.
	LifecycleBinding *LifecycleExecutionBinding `json:"lifecycleBinding,omitempty"`
	// ClusterBinding is the closed Vagrant-only execution boundary for the
	// future R3 full-cluster workflow. It intentionally does not include a
	// kubeconfig or kubectl digest: cluster stop/start mutations are Vagrant
	// transitions and their Kubernetes checks are read-only postconditions.
	ClusterBinding *ClusterExecutionBinding `json:"clusterBinding,omitempty"`
	// EnvironmentBinding is the closed multi-tool boundary for declarative
	// cluster provisioning/destruction and one-worker scaling.  Each digest is
	// optional only when the corresponding fixed workflow does not consume that
	// executable; the Application Service still selects the exact argv.
	EnvironmentBinding *EnvironmentExecutionBinding `json:"environmentBinding,omitempty"`
}

type ClusterExecutionBinding struct {
	VagrantExecutablePathDigest  string `json:"vagrantExecutablePathDigest"`
	WorkspaceDigest              string `json:"workspaceDigest"`
	VagrantEnvironmentPolicy     string `json:"vagrantEnvironmentPolicy"`
	HaltExecutionTimeoutSeconds  int    `json:"haltExecutionTimeoutSeconds"`
	StartExecutionTimeoutSeconds int    `json:"startExecutionTimeoutSeconds"`
	PostconditionTimeoutSeconds  int    `json:"postconditionTimeoutSeconds"`
}

type EnvironmentExecutionBinding struct {
	VagrantExecutablePathDigest  string `json:"vagrantExecutablePathDigest"`
	AnsibleExecutablePathDigest  string `json:"ansibleExecutablePathDigest,omitempty"`
	KubectlExecutablePathDigest  string `json:"kubectlExecutablePathDigest,omitempty"`
	WorkspaceDigest              string `json:"workspaceDigest"`
	RepositoryDigest             string `json:"repositoryDigest"`
	InventoryPathDigest          string `json:"inventoryPathDigest,omitempty"`
	KubeconfigPathDigest         string `json:"kubeconfigPathDigest,omitempty"`
	EnvironmentPolicy            string `json:"environmentPolicy"`
	ProvisionExecutionTimeoutSec int    `json:"provisionExecutionTimeoutSeconds"`
	CommandExecutionTimeoutSec   int    `json:"commandExecutionTimeoutSeconds"`
	PostconditionTimeoutSec      int    `json:"postconditionTimeoutSeconds"`
}

// LifecycleExecutionBinding is the independently auditable execution
// boundary for a Phase 3a mixed Vagrant/kubectl workflow. The values are
// digests of canonical absolute path strings, rather than paths or
// environment values themselves, so an Operation never writes credentials or
// unrestricted process state to disk.
type LifecycleExecutionBinding struct {
	VagrantExecutablePathDigest string                 `json:"vagrantExecutablePathDigest"`
	KubectlExecutablePathDigest string                 `json:"kubectlExecutablePathDigest"`
	KubeconfigPathDigest        string                 `json:"kubeconfigPathDigest"`
	WorkspaceDigest             string                 `json:"workspaceDigest"`
	VagrantEnvironmentPolicy    string                 `json:"vagrantEnvironmentPolicy"`
	KubectlEnvironmentPolicy    string                 `json:"kubectlEnvironmentPolicy"`
	TimeoutPolicy               LifecycleTimeoutPolicy `json:"timeoutPolicy"`
}

// LifecycleTimeoutPolicy records the product-fixed timeout for every command
// that may appear in a Phase 3a workflow. It is a closed struct instead of a
// map so callers cannot add, remove, or reinterpret timeout entries.
type LifecycleTimeoutPolicy struct {
	CordonExecutionTimeoutSeconds   int `json:"cordonExecutionTimeoutSeconds"`
	DrainExecutionTimeoutSeconds    int `json:"drainExecutionTimeoutSeconds"`
	HaltExecutionTimeoutSeconds     int `json:"haltExecutionTimeoutSeconds"`
	StartExecutionTimeoutSeconds    int `json:"startExecutionTimeoutSeconds"`
	UncordonExecutionTimeoutSeconds int `json:"uncordonExecutionTimeoutSeconds"`
	PostconditionTimeoutSeconds     int `json:"postconditionTimeoutSeconds"`
}

// FixedLifecycleTimeoutPolicy returns the only timeout policy permitted in a
// Phase 3a lifecycle Operation. It is exported so the application layer can
// construct an intent that exactly reflects the closed executor constants.
func FixedLifecycleTimeoutPolicy() LifecycleTimeoutPolicy {
	return LifecycleTimeoutPolicy{
		CordonExecutionTimeoutSeconds:   LifecycleCordonExecutionTimeoutSeconds,
		DrainExecutionTimeoutSeconds:    LifecycleDrainExecutionTimeoutSeconds,
		HaltExecutionTimeoutSeconds:     LifecycleHaltExecutionTimeoutSeconds,
		StartExecutionTimeoutSeconds:    LifecycleStartExecutionTimeoutSeconds,
		UncordonExecutionTimeoutSeconds: LifecycleUncordonExecutionTimeoutSeconds,
		PostconditionTimeoutSeconds:     LifecyclePostconditionTimeoutSeconds,
	}
}

type RecoveryPolicy struct {
	OrdinaryApplyReplay    bool     `json:"ordinaryApplyReplay"`
	AutomaticStopOnFailure bool     `json:"automaticStopOnFailure"`
	ResumeRequiredStatuses []string `json:"resumeRequiredStatuses"`
}

// WorkflowStep is immutable execution intent. CommandKind names a closed
// executor adapter; RequiredReceipt names the durable journal receipt that
// must be integrity-bound before this step can complete.
type WorkflowStep struct {
	StepID      string `json:"stepId"`
	StepCode    string `json:"stepCode"`
	CommandKind string `json:"commandKind"`
	// Resource is empty for the single-VM lifecycle workflow because Target
	// already identifies that VM. Cluster workflow steps must bind the exact
	// Vagrant machine name so a durable intent cannot reorder or retarget nodes.
	Resource        string `json:"resource,omitempty"`
	RequiredReceipt string `json:"requiredReceipt"`
}

// Operation is the immutable intent published before a PlanClaim and any
// external side effect. OperationDigest covers every field except itself.
type Operation struct {
	APIVersion         string             `json:"apiVersion"`
	Kind               string             `json:"kind"`
	OperationID        string             `json:"operationId"`
	OperationDigest    string             `json:"operationDigest"`
	CreatedAt          string             `json:"createdAt"`
	RequestID          string             `json:"requestId"`
	CLIVersion         string             `json:"cliVersion"`
	PlanBinding        PlanBinding        `json:"planBinding"`
	ApprovalBinding    ApprovalBinding    `json:"approvalBinding"`
	ClaimBinding       ClaimBinding       `json:"claimBinding"`
	EnvironmentBinding EnvironmentBinding `json:"environmentBinding"`
	Action             string             `json:"action"`
	RiskLevel          string             `json:"riskLevel"`
	Scope              string             `json:"scope"`
	Target             Target             `json:"target"`
	Basis              plan.Basis         `json:"basis"`
	Baseline           BaselineSnapshot   `json:"baseline"`
	Fencing            Fencing            `json:"fencing"`
	Executor           Executor           `json:"executor"`
	RecoveryPolicy     RecoveryPolicy     `json:"recoveryPolicy"`
	Workflow           []WorkflowStep     `json:"workflow,omitempty"`
}

type semanticOperation struct {
	APIVersion         string             `json:"apiVersion"`
	Kind               string             `json:"kind"`
	OperationID        string             `json:"operationId"`
	CreatedAt          string             `json:"createdAt"`
	RequestID          string             `json:"requestId"`
	CLIVersion         string             `json:"cliVersion"`
	PlanBinding        PlanBinding        `json:"planBinding"`
	ApprovalBinding    ApprovalBinding    `json:"approvalBinding"`
	ClaimBinding       ClaimBinding       `json:"claimBinding"`
	EnvironmentBinding EnvironmentBinding `json:"environmentBinding"`
	Action             string             `json:"action"`
	RiskLevel          string             `json:"riskLevel"`
	Scope              string             `json:"scope"`
	Target             Target             `json:"target"`
	Basis              plan.Basis         `json:"basis"`
	Baseline           BaselineSnapshot   `json:"baseline"`
	Fencing            Fencing            `json:"fencing"`
	Executor           Executor           `json:"executor"`
	RecoveryPolicy     RecoveryPolicy     `json:"recoveryPolicy"`
	Workflow           []WorkflowStep     `json:"workflow,omitempty"`
}

func (o Operation) semantic() semanticOperation {
	return semanticOperation{o.APIVersion, o.Kind, o.OperationID, o.CreatedAt, o.RequestID, o.CLIVersion,
		o.PlanBinding, o.ApprovalBinding, o.ClaimBinding, o.EnvironmentBinding, o.Action, o.RiskLevel,
		o.Scope, cloneTarget(o.Target), o.Basis, cloneBaseline(o.Baseline), o.Fencing, cloneExecutor(o.Executor), cloneRecovery(o.RecoveryPolicy), cloneWorkflow(o.Workflow)}
}

func (o Operation) ExpectedDigest() (string, error) { return digest.Sum(o.semantic()) }

// NewIntent fills the fixed protocol fields and integrity digest. The caller
// supplies an already-derived OperationID and the exact projected claim
// binding; ValidateIntegrity proves their admission tuple binding.
func NewIntent(value Operation) (Operation, error) {
	value.APIVersion = APIVersion
	value.Kind = KindOperation
	if value.Action == "" {
		value.Action = ActionVMStart
	}
	if isEnvironmentAction(value.Action) {
		if value.Action == ActionNodeAdd || value.Action == ActionNodeRemove || value.Action == ActionNodeAddRecovery || value.Action == ActionNodeRemoveRecovery {
			value.Target.Kind = "Node"
			value.Target.Role = "worker"
			if value.Action == ActionNodeAdd {
				value.RiskLevel = RiskR3
			} else {
				value.RiskLevel = RiskR2
			}
		} else {
			value.Target.Kind = "Cluster"
			value.Target.Name = "cluster"
			value.Target.Role = "cluster"
			value.RiskLevel = RiskR3
		}
		value.Executor.Kind = ExecutorWorkflow
		value.Executor.Arguments = nil
		value.RecoveryPolicy = RecoveryPolicy{ResumeRequiredStatuses: []string{}}
	} else if isClusterAction(value.Action) {
		value.Target.Kind = "Cluster"
		value.Target.Name = "cluster"
		value.Target.Role = "cluster"
		value.RiskLevel = RiskR3
		value.Target.InitialHealth = ""
		value.Executor.Kind = ExecutorWorkflow
		value.Executor.Arguments = nil
		value.RecoveryPolicy = RecoveryPolicy{ResumeRequiredStatuses: []string{}}
	} else {
		value.Target.Kind = "VirtualMachine"
		if value.Action == ActionVMStart {
			value.RiskLevel = RiskR1
			value.Target.Role = "worker"
		} else {
			value.RiskLevel = RiskR2
			value.Target.Role = "worker"
		}
	}
	if !isClusterAction(value.Action) && !isEnvironmentAction(value.Action) && value.Target.InitialHealth == "" {
		if value.Action == ActionVMStart {
			value.Target.InitialHealth = "STOPPED"
		} else {
			value.Target.InitialHealth = "RUNNING_HEALTHY"
		}
	}
	if !isClusterAction(value.Action) && !isEnvironmentAction(value.Action) && len(value.Workflow) == 0 {
		value.Executor.Kind = ExecutorVagrantStart
		value.Executor.EnvironmentPolicy = EnvironmentPolicyCleanAllowlist
	} else {
		value.Executor.Kind = ExecutorWorkflow
		// Workflow executors have no free-form argv, but the persisted JSON
		// contract omits the vm.start-only argv binding entirely.
		value.Executor.Arguments = nil
	}
	if lifecycleWorkflow(value) || isEnvironmentAction(value.Action) {
		// Phase 3a mixed lifecycle and declarative environment workflows still
		// require action-specific recovery contracts. They must never infer or
		// replay a command boundary from a partial journal.
		value.RecoveryPolicy = RecoveryPolicy{ResumeRequiredStatuses: []string{}}
	} else if isClusterAction(value.Action) {
		// Cluster lifecycle recovery is safe only through the dedicated
		// action-specific protocol. The immutable Operation advertises that
		// PARTIAL/INTERRUPTED states require an explicit fresh RECOVERY
		// observation; it never grants ordinary Apply replay.
		value.RecoveryPolicy = RecoveryPolicy{ResumeRequiredStatuses: []string{"PARTIAL", "INTERRUPTED"}}
	} else {
		value.RecoveryPolicy = RecoveryPolicy{ResumeRequiredStatuses: []string{"PARTIAL", "INTERRUPTED"}}
	}
	value.Target = cloneTarget(value.Target)
	value.Executor = cloneExecutor(value.Executor)
	value.Workflow = cloneWorkflow(value.Workflow)
	value.OperationDigest = ""
	d, err := value.ExpectedDigest()
	if err != nil {
		return Operation{}, err
	}
	value.OperationDigest = d
	if err := ValidateCurrentContract(value); err != nil {
		return Operation{}, err
	}
	return value, nil
}

func isClusterAction(action string) bool {
	return action == ActionClusterStart || action == ActionClusterStop || action == ActionClusterRestart
}

func isEnvironmentAction(action string) bool {
	return action == ActionClusterDeploy || action == ActionClusterDestroy || action == ActionNodeAdd || action == ActionNodeRemove || action == ActionNodeAddRecovery || action == ActionNodeRemoveRecovery
}

// JournalPayload is the closed union accepted by JournalEntry.
type JournalPayload interface{ operationJournalPayload() }

type ClaimRecorded struct {
	Type        string `json:"type"`
	ClaimID     string `json:"claimId"`
	ClaimDigest string `json:"claimDigest"`
	ClaimedAt   string `json:"claimedAt"`
}

func (ClaimRecorded) operationJournalPayload() {}

type StepRunning struct {
	Type      string `json:"type"`
	StepID    string `json:"stepId"`
	StepCode  string `json:"stepCode"`
	StartedAt string `json:"startedAt"`
}

func (StepRunning) operationJournalPayload() {}

type CommandCompleted struct {
	Type            string `json:"type"`
	StepID          string `json:"stepId"`
	Outcome         string `json:"outcome"`
	ExitCode        *int   `json:"exitCode"`
	StdoutDigest    string `json:"stdoutDigest"`
	StderrDigest    string `json:"stderrDigest"`
	StdoutBytes     int    `json:"stdoutBytes"`
	StderrBytes     int    `json:"stderrBytes"`
	StdoutTruncated bool   `json:"stdoutTruncated"`
	StderrTruncated bool   `json:"stderrTruncated"`
	FinishedAt      string `json:"finishedAt"`
	// FailureSummary is a bounded, redacted diagnostic derived from a failed
	// command result. It is never raw stdout, stderr, an argv, or an
	// environment value, so the immutable journal remains safe to inspect.
	FailureSummary *FailureSummary `json:"failureSummary,omitempty"`
}

func (CommandCompleted) operationJournalPayload() {}

// FailureSummary is the safe diagnostic surface for a failed external command.
// Code is a stable classifier; Message is a deliberately small canonical
// explanation rather than a copy of process output.
type FailureSummary struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// StepCompleted is a durable, integrity-bound workflow receipt. ReceiptDigest
// binds the required receipt entry and ObservationDigest binds the fresh
// post-step observation used to declare the step complete.
type StepCompleted struct {
	Type              string `json:"type"`
	StepID            string `json:"stepId"`
	ObservationDigest string `json:"observationDigest"`
	ReceiptDigest     string `json:"receiptDigest"`
	CompletedAt       string `json:"completedAt"`
}

func (StepCompleted) operationJournalPayload() {}

// GuestBaselineObservation is the bounded, structured proof produced after
// node.add applies the fixed Vagrant shell provisioners. Expected values are
// recorded beside observed values so an Operation remains independently
// auditable without storing command output or rereading mutable configuration.
type GuestBaselineObservation struct {
	Complete             bool     `json:"complete"`
	ExpectedTimeZone     string   `json:"expectedTimeZone"`
	TimeZone             string   `json:"timeZone"`
	LocalRTC             string   `json:"localRTC"`
	NTP                  bool     `json:"ntp"`
	NTPSynchronized      bool     `json:"ntpSynchronized"`
	ChronydActive        bool     `json:"chronydActive"`
	ChronydEnabled       bool     `json:"chronydEnabled"`
	SwapDisabled         bool     `json:"swapDisabled"`
	FirewalldInactive    bool     `json:"firewalldInactive"`
	VolumeGroupRequired  bool     `json:"volumeGroupRequired"`
	ExpectedVolumeGroup  *string  `json:"expectedVolumeGroup,omitempty"`
	VolumeGroupReady     bool     `json:"volumeGroupReady"`
	ObservedVolumeGroups []string `json:"observedVolumeGroups"`
	Findings             []string `json:"findings"`
}

// StoragePreconditionObservation is the durable read-only witness recorded
// inside NODE_ADD_GUEST_BASELINE before any selected shell provisioner runs.
// It binds the exact libvirt-owned stable IDs, byte size and target VG.
type StoragePreconditionObservation struct {
	Complete                bool                       `json:"complete"`
	ExpectedCount           int                        `json:"expectedCount"`
	ExpectedSizeBytes       int64                      `json:"expectedSizeBytes"`
	ExpectedVolumeGroup     string                     `json:"expectedVolumeGroup"`
	MatchedStableIDCount    int                        `json:"matchedStableIdCount"`
	TargetVolumeGroupExists bool                       `json:"targetVolumeGroupExists"`
	Devices                 []StorageDeviceObservation `json:"devices"`
	Findings                []string                   `json:"findings"`
}

type StorageDeviceObservation struct {
	StableID     string `json:"stableId"`
	Device       string `json:"device"`
	SizeBytes    int64  `json:"sizeBytes"`
	RootDevice   bool   `json:"rootDevice"`
	Mounted      bool   `json:"mounted"`
	HasSignature bool   `json:"hasSignature"`
	ExistingPV   bool   `json:"existingPV"`
	ExistingVG   string `json:"existingVG"`
}

type TargetObservation struct {
	Name                      string                          `json:"name"`
	Health                    string                          `json:"health"`
	VagrantState              string                          `json:"vagrantState"`
	LibvirtState              string                          `json:"libvirtState"`
	SSHState                  string                          `json:"sshState"`
	KubernetesState           string                          `json:"kubernetesState"`
	NodeReady                 *bool                           `json:"nodeReady"`
	CNIHealthy                *bool                           `json:"cniHealthy"`
	CriticalDaemonSetsHealthy *bool                           `json:"criticalDaemonSetsHealthy"`
	LibvirtUUID               *string                         `json:"libvirtUUID"`
	KubernetesNodeUID         *string                         `json:"kubernetesNodeUID"`
	InternalIP                *string                         `json:"internalIP"`
	NodeUnschedulable         *bool                           `json:"nodeUnschedulable"`
	BootID                    *string                         `json:"bootId"`
	GuestBaseline             *GuestBaselineObservation       `json:"guestBaseline,omitempty"`
	StoragePrecondition       *StoragePreconditionObservation `json:"storagePrecondition,omitempty"`
	// WorkloadsDrained and DrainEvidenceDigest are emitted only after the
	// workflow's drain command. They carry a bounded, digest-bound witness that
	// no evictable workload remains on the target; raw Pod objects are never
	// placed in the journal.
	WorkloadsDrained    *bool   `json:"workloadsDrained,omitempty"`
	DrainEvidenceDigest *string `json:"drainEvidenceDigest,omitempty"`
}

type ObservationRecorded struct {
	Type                string            `json:"type"`
	Phase               string            `json:"phase"`
	ObservedAt          string            `json:"observedAt"`
	ObservedStateDigest string            `json:"observedStateDigest"`
	ObservationComplete bool              `json:"observationComplete"`
	Target              TargetObservation `json:"target"`
	RecoveryFencing     *Fencing          `json:"recoveryFencing,omitempty"`
	// PublicationFencing records the newer Environment lease that performed
	// the narrowly permitted local node.remove topology roll-forward. It is
	// not a general workflow-resume marker: only the durable destroy-step
	// POST_EXECUTION observation may carry it.
	PublicationFencing        *Fencing `json:"publicationFencing,omitempty"`
	TopologyPublicationDigest *string  `json:"topologyPublicationDigest,omitempty"`
}

func (ObservationRecorded) operationJournalPayload() {}

type OperationTerminal struct {
	Type            string   `json:"type"`
	Status          string   `json:"status"`
	SideEffectState string   `json:"sideEffectState"`
	ReasonCode      string   `json:"reasonCode"`
	Message         string   `json:"message"`
	CompletedAt     string   `json:"completedAt"`
	Evidence        []string `json:"evidence"`
}

func (OperationTerminal) operationJournalPayload() {}

type JournalEntry struct {
	APIVersion          string         `json:"apiVersion"`
	Kind                string         `json:"kind"`
	EntryID             string         `json:"entryId"`
	EntryDigest         string         `json:"entryDigest"`
	OperationID         string         `json:"operationId"`
	OperationDigest     string         `json:"operationDigest"`
	Attempt             int            `json:"attempt"`
	Sequence            int            `json:"sequence"`
	PreviousEntryDigest *string        `json:"previousEntryDigest"`
	RecordedAt          string         `json:"recordedAt"`
	Payload             JournalPayload `json:"payload"`
}

type semanticEntryID struct {
	APIVersion          string         `json:"apiVersion"`
	Kind                string         `json:"kind"`
	OperationID         string         `json:"operationId"`
	OperationDigest     string         `json:"operationDigest"`
	Attempt             int            `json:"attempt"`
	Sequence            int            `json:"sequence"`
	PreviousEntryDigest *string        `json:"previousEntryDigest"`
	RecordedAt          string         `json:"recordedAt"`
	Payload             JournalPayload `json:"payload"`
}

type semanticEntryDigest struct {
	APIVersion          string         `json:"apiVersion"`
	Kind                string         `json:"kind"`
	EntryID             string         `json:"entryId"`
	OperationID         string         `json:"operationId"`
	OperationDigest     string         `json:"operationDigest"`
	Attempt             int            `json:"attempt"`
	Sequence            int            `json:"sequence"`
	PreviousEntryDigest *string        `json:"previousEntryDigest"`
	RecordedAt          string         `json:"recordedAt"`
	Payload             JournalPayload `json:"payload"`
}

func (e JournalEntry) ExpectedID() (string, error) {
	d, err := digest.Sum(semanticEntryID{e.APIVersion, e.Kind, e.OperationID, e.OperationDigest, e.Attempt, e.Sequence, cloneString(e.PreviousEntryDigest), e.RecordedAt, e.Payload})
	if err != nil {
		return "", err
	}
	return "event-" + strings.TrimPrefix(d, "sha256:"), nil
}

func (e JournalEntry) ExpectedDigest() (string, error) {
	return digest.Sum(semanticEntryDigest{e.APIVersion, e.Kind, e.EntryID, e.OperationID, e.OperationDigest, e.Attempt, e.Sequence, cloneString(e.PreviousEntryDigest), e.RecordedAt, e.Payload})
}

func NewJournalEntry(o Operation, attempt, sequence int, previous *string, recordedAt time.Time, payload JournalPayload) (JournalEntry, error) {
	entry := JournalEntry{APIVersion: APIVersion, Kind: KindJournalEntry, OperationID: o.OperationID,
		OperationDigest: o.OperationDigest, Attempt: attempt, Sequence: sequence,
		PreviousEntryDigest: cloneString(previous), RecordedAt: recordedAt.UTC().Format(time.RFC3339Nano), Payload: payload}
	if recordedAt.IsZero() {
		return JournalEntry{}, fmt.Errorf("recordedAt is required")
	}
	var err error
	entry.EntryID, err = entry.ExpectedID()
	if err != nil {
		return JournalEntry{}, err
	}
	entry.EntryDigest, err = entry.ExpectedDigest()
	if err != nil {
		return JournalEntry{}, err
	}
	if err := ValidateJournalEntry(entry, o); err != nil {
		return JournalEntry{}, err
	}
	return entry, nil
}

type JournalProjection struct {
	Integrity    string         `json:"integrity"`
	EntryCount   int            `json:"entryCount"`
	LastSequence int            `json:"lastSequence"`
	HeadDigest   *string        `json:"headDigest"`
	Entries      []JournalEntry `json:"entries"`
}

type TerminalProjection struct {
	ReasonCode  string   `json:"reasonCode"`
	Message     string   `json:"message"`
	CompletedAt string   `json:"completedAt"`
	Evidence    []string `json:"evidence"`
}

type RecoveryProjection struct {
	OrdinaryApplyAllowed bool `json:"ordinaryApplyAllowed"`
	ResumeRequired       bool `json:"resumeRequired"`
	ResumeAvailable      bool `json:"resumeAvailable"`
	CancelAvailable      bool `json:"cancelAvailable"`
	AutomaticReplay      bool `json:"automaticReplay"`
}

type Inspection struct {
	APIVersion        string               `json:"apiVersion"`
	Kind              string               `json:"kind"`
	CheckedAt         string               `json:"checkedAt"`
	Operation         Operation            `json:"operation"`
	Claim             *admission.PlanClaim `json:"claim,omitempty"`
	Status            string               `json:"status"`
	Phase             string               `json:"phase"`
	UpdatedAt         string               `json:"updatedAt"`
	SideEffectState   string               `json:"sideEffectState"`
	CurrentStep       string               `json:"currentStep,omitempty"`
	LastCompletedStep string               `json:"lastCompletedStep,omitempty"`
	Journal           JournalProjection    `json:"journal"`
	Terminal          *TerminalProjection  `json:"terminal,omitempty"`
	Recovery          RecoveryProjection   `json:"recovery"`
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
func cloneTarget(value Target) Target {
	value.KubernetesNodeName = cloneString(value.KubernetesNodeName)
	value.KubernetesNodeUID = cloneString(value.KubernetesNodeUID)
	return value
}
func cloneExecutor(value Executor) Executor {
	value.Arguments = append(make([]string, 0, len(value.Arguments)), value.Arguments...)
	if value.LifecycleBinding != nil {
		binding := *value.LifecycleBinding
		value.LifecycleBinding = &binding
	}
	if value.ClusterBinding != nil {
		binding := *value.ClusterBinding
		value.ClusterBinding = &binding
	}
	if value.EnvironmentBinding != nil {
		binding := *value.EnvironmentBinding
		value.EnvironmentBinding = &binding
	}
	return value
}
func cloneBaseline(value BaselineSnapshot) BaselineSnapshot {
	value.VMs = append([]BaselineVM(nil), value.VMs...)
	for index := range value.VMs {
		value.VMs[index].KubernetesNodeName = cloneString(value.VMs[index].KubernetesNodeName)
		value.VMs[index].KubernetesNodeUID = cloneString(value.VMs[index].KubernetesNodeUID)
		value.VMs[index].InternalIP = cloneString(value.VMs[index].InternalIP)
		if value.VMs[index].Cordoned != nil {
			cordoned := *value.VMs[index].Cordoned
			value.VMs[index].Cordoned = &cordoned
		}
	}
	return value
}
func cloneRecovery(value RecoveryPolicy) RecoveryPolicy {
	value.ResumeRequiredStatuses = append([]string(nil), value.ResumeRequiredStatuses...)
	return value
}
func cloneWorkflow(value []WorkflowStep) []WorkflowStep {
	return append([]WorkflowStep(nil), value...)
}

func canonicalTime(name, value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || parsed.UTC().Format(time.RFC3339Nano) != value {
		return time.Time{}, fmt.Errorf("%s is invalid or non-canonical", name)
	}
	return parsed, nil
}
