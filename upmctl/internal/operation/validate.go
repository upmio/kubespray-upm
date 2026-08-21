package operation

import (
	"fmt"
	"net"
	"strings"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
)

func ValidateIntegrity(o Operation) error {
	if o.APIVersion != APIVersion || o.Kind != KindOperation {
		return fmt.Errorf("operation identity is invalid")
	}
	if !operationIDPattern.MatchString(o.OperationID) {
		return fmt.Errorf("operationId is invalid")
	}
	if !digestPattern.MatchString(o.OperationDigest) {
		return fmt.Errorf("operationDigest is invalid")
	}
	createdAt, err := canonicalTime("createdAt", o.CreatedAt)
	if err != nil {
		return err
	}
	if strings.TrimSpace(o.RequestID) == "" || len(o.RequestID) > 128 {
		return fmt.Errorf("requestId is invalid")
	}
	if strings.TrimSpace(o.CLIVersion) == "" || len(o.CLIVersion) > 128 {
		return fmt.Errorf("cliVersion is invalid")
	}
	if !planIDPattern.MatchString(o.PlanBinding.PlanID) || !digestPattern.MatchString(o.PlanBinding.PlanDigest) {
		return fmt.Errorf("planBinding is invalid")
	}
	if !approvalIDPattern.MatchString(o.ApprovalBinding.ApprovalID) || !digestPattern.MatchString(o.ApprovalBinding.ApprovalDigest) {
		return fmt.Errorf("approvalBinding is invalid")
	}
	if !claimIDPattern.MatchString(o.ClaimBinding.ClaimID) || !digestPattern.MatchString(o.ClaimBinding.ClaimDigest) {
		return fmt.Errorf("claimBinding is invalid")
	}
	claimedAt, err := canonicalTime("claimBinding.claimedAt", o.ClaimBinding.ClaimedAt)
	if err != nil {
		return err
	}
	if claimedAt.Before(createdAt) {
		return fmt.Errorf("claimBinding.claimedAt precedes operation creation")
	}
	if !environmentPattern.MatchString(o.EnvironmentBinding.EnvironmentID) || !digestPattern.MatchString(o.EnvironmentBinding.WorkspaceDigest) || !digestPattern.MatchString(o.EnvironmentBinding.ManagedEnvironmentDigest) {
		return fmt.Errorf("environmentBinding is invalid")
	}
	if isEnvironmentAction(o.Action) {
		return validateEnvironmentOperationIntegrity(o)
	}
	if isClusterAction(o.Action) {
		return validateClusterOperationIntegrity(o)
	}
	if !oneOf(o.Action, ActionVMStart, ActionVMStop, ActionVMRestart) || !scopePattern.MatchString(o.Scope) {
		return fmt.Errorf("operation action, riskLevel, or scope is invalid")
	}
	if o.Scope != o.Action+":"+o.Target.Name {
		return fmt.Errorf("scope does not match target")
	}
	if o.Target.Kind != "VirtualMachine" || !lifecyclePattern.MatchString(o.Target.Name) || o.Target.VagrantMachine != o.Target.Name || !uuidPattern.MatchString(o.Target.LibvirtUUID) || !validLifecycleTarget(o) || !validInitialHealth(o.Action, o.Target.InitialHealth) {
		return fmt.Errorf("target is invalid")
	}
	if o.Target.KubernetesNodeName == nil || *o.Target.KubernetesNodeName != o.Target.Name {
		return fmt.Errorf("target.kubernetesNodeName does not match target")
	}
	if o.Action == ActionVMRestart {
		if err := validateOptionalString("target.initialBootId", &o.Target.InitialBootID); err != nil {
			return fmt.Errorf("target.initialBootId is required and invalid")
		}
	} else if o.Target.InitialBootID != "" {
		return fmt.Errorf("target.initialBootId is only valid for vm.restart")
	}
	if err := validateOptionalString("target.kubernetesNodeUID", o.Target.KubernetesNodeUID); err != nil || o.Target.KubernetesNodeUID == nil {
		return fmt.Errorf("target.kubernetesNodeUID is required and invalid")
	}
	if parsed := net.ParseIP(o.Target.InternalIP); parsed == nil || parsed.To4() == nil || strings.Contains(o.Target.InternalIP, ":") {
		return fmt.Errorf("target.internalIP is invalid")
	}
	for name, value := range map[string]string{"basis.configDigest": o.Basis.ConfigDigest, "basis.managedStateDigest": o.Basis.ManagedStateDigest, "basis.observedStateDigest": o.Basis.ObservedStateDigest} {
		if !digestPattern.MatchString(value) {
			return fmt.Errorf("%s is invalid", name)
		}
	}
	if o.Action == ActionVMStart {
		if o.Basis.InventoryDigest != "" || o.Basis.DisruptionDigest != "" {
			return fmt.Errorf("vm.start basis contains unsupported maintenance evidence")
		}
	} else if !digestPattern.MatchString(o.Basis.InventoryDigest) || !digestPattern.MatchString(o.Basis.DisruptionDigest) {
		return fmt.Errorf("vm lifecycle workflow requires inventory and disruption basis digests")
	}
	if err := validateBaseline(o.Baseline, o.Target); err != nil {
		return err
	}
	if !lockIDPattern.MatchString(o.Fencing.LockID) || o.Fencing.Token == 0 {
		return fmt.Errorf("fencing is invalid")
	}
	if lifecycleWorkflow(o) {
		if err := validateLifecycleExecutor(o.Executor, o.EnvironmentBinding); err != nil {
			return err
		}
	} else if err := validateVMStartExecutor(o.Executor); err != nil {
		return err
	}
	if len(o.Workflow) == 0 {
		if o.Action != ActionVMStart || o.Executor.Kind != ExecutorVagrantStart {
			return fmt.Errorf("legacy executor is only valid for vm.start")
		}
		wantArgs := []string{"up", o.Target.Name, "--provider=libvirt", "--no-provision"}
		if len(o.Executor.Arguments) != len(wantArgs) {
			return fmt.Errorf("executor.arguments is invalid")
		}
		for i := range wantArgs {
			if o.Executor.Arguments[i] != wantArgs[i] {
				return fmt.Errorf("executor.arguments is invalid")
			}
		}
	} else {
		if o.Action == ActionVMStart {
			return fmt.Errorf("vm.start does not permit a lifecycle workflow")
		}
		if o.Executor.Kind != ExecutorWorkflow || len(o.Executor.Arguments) != 0 {
			return fmt.Errorf("workflow executor is invalid")
		}
		if err := validateWorkflow(o.Action, o.Workflow); err != nil {
			return err
		}
	}
	if o.RecoveryPolicy.OrdinaryApplyReplay || o.RecoveryPolicy.AutomaticStopOnFailure {
		return fmt.Errorf("recoveryPolicy is invalid")
	}
	if lifecycleWorkflow(o) {
		if len(o.RecoveryPolicy.ResumeRequiredStatuses) != 0 {
			return fmt.Errorf("lifecycle workflow recoveryPolicy must not advertise resume")
		}
	} else if len(o.RecoveryPolicy.ResumeRequiredStatuses) != 2 || o.RecoveryPolicy.ResumeRequiredStatuses[0] != "PARTIAL" || o.RecoveryPolicy.ResumeRequiredStatuses[1] != "INTERRUPTED" {
		return fmt.Errorf("recoveryPolicy is invalid")
	}
	expectedID, err := admission.DeriveOperationID(o.PlanBinding.PlanID, o.ApprovalBinding.ApprovalID, o.EnvironmentBinding.EnvironmentID, o.Action, o.Scope)
	if err != nil || expectedID != o.OperationID {
		return fmt.Errorf("operationId does not match admission tuple")
	}
	expectedDigest, err := o.ExpectedDigest()
	if err != nil {
		return err
	}
	if expectedDigest != o.OperationDigest {
		return fmt.Errorf("operationDigest does not match operation semantics")
	}
	return nil
}

// ValidateCurrentContract is the creation/publication gate for new Operation
// intents. ValidateIntegrity deliberately remains backward compatible so old
// four-step node.add Operations stay readable, while this function prevents a
// current binary from creating or publishing one without Guest Baseline.
func ValidateCurrentContract(o Operation) error {
	if o.Action == ActionNodeAdd && (len(o.Workflow) != 5 || o.Workflow[1].StepCode != StepCodeNodeAddGuestBaseline || o.Workflow[1].CommandKind != CommandVagrantGuestBaseline) {
		return fmt.Errorf("node.add Operation uses a stale workflow contract; generate a new Plan")
	}
	return ValidateIntegrity(o)
}

func validateEnvironmentOperationIntegrity(o Operation) error {
	if o.Target.Kind == "Cluster" {
		if o.Target.Name != "cluster" || o.Target.Role != "cluster" || o.RiskLevel != RiskR3 || o.Scope != o.Action+":cluster" {
			return fmt.Errorf("environment cluster target or scope is invalid")
		}
	} else if o.Target.Kind == "Node" {
		expectedRisk := RiskR2
		if o.Action == ActionNodeAdd {
			// The exact historical four-step node.add intent was published as
			// R2. The current five-step intent adds the destructive Guest
			// Baseline storage boundary and is therefore R3. Keep both exact
			// combinations readable, but never accept a cross-combination.
			if len(o.Workflow) == 5 {
				expectedRisk = RiskR3
			}
		}
		if !workerPattern.MatchString(o.Target.Name) || o.Target.Role != "worker" || o.RiskLevel != expectedRisk || o.Scope != o.Action+":"+o.Target.Name {
			return fmt.Errorf("environment node target or scope is invalid")
		}
		if o.Target.VagrantMachine != "" && o.Target.VagrantMachine != o.Target.Name {
			return fmt.Errorf("environment node Vagrant target is invalid")
		}
	} else {
		return fmt.Errorf("environment target kind is invalid")
	}
	for name, value := range map[string]string{
		"basis.configDigest":        o.Basis.ConfigDigest,
		"basis.managedStateDigest":  o.Basis.ManagedStateDigest,
		"basis.observedStateDigest": o.Basis.ObservedStateDigest,
		"basis.inventoryDigest":     o.Basis.InventoryDigest,
	} {
		if !digestPattern.MatchString(value) {
			return fmt.Errorf("%s is invalid", name)
		}
	}
	if o.Basis.DisruptionDigest != "" {
		return fmt.Errorf("environment operation contains unsupported disruption evidence")
	}
	if err := validateEnvironmentBaseline(o.Action, o.Baseline); err != nil {
		return err
	}
	if !lockIDPattern.MatchString(o.Fencing.LockID) || o.Fencing.Token == 0 {
		return fmt.Errorf("fencing is invalid")
	}
	if err := validateEnvironmentExecutor(o.Action, o.Workflow, o.Executor, o.Executor.EnvironmentBinding); err != nil {
		return err
	}
	if err := validateEnvironmentWorkflow(o.Action, o.Workflow); err != nil {
		return err
	}
	if o.RecoveryPolicy.OrdinaryApplyReplay || o.RecoveryPolicy.AutomaticStopOnFailure || len(o.RecoveryPolicy.ResumeRequiredStatuses) != 0 {
		return fmt.Errorf("environment workflow recoveryPolicy is invalid")
	}
	expectedID, err := admission.DeriveOperationID(o.PlanBinding.PlanID, o.ApprovalBinding.ApprovalID, o.EnvironmentBinding.EnvironmentID, o.Action, o.Scope)
	if err != nil || expectedID != o.OperationID {
		return fmt.Errorf("operationId does not match admission tuple")
	}
	expectedDigest, err := o.ExpectedDigest()
	if err != nil || expectedDigest != o.OperationDigest {
		return fmt.Errorf("operationDigest does not match operation semantics")
	}
	return nil
}

func validateEnvironmentExecutor(action string, workflow []WorkflowStep, value Executor, binding *EnvironmentExecutionBinding) error {
	if value.Kind != ExecutorWorkflow || len(value.Arguments) != 0 || value.LifecycleBinding != nil || value.ClusterBinding != nil || value.ExecutablePathDigest != "" || value.WorkingDirectoryDigest != "" || value.EnvironmentPolicy != "" || value.ExecutionTimeoutSeconds != 0 || value.PostconditionTimeoutSeconds != 0 || binding == nil {
		return fmt.Errorf("environment workflow executor is invalid")
	}
	for name, digestValue := range map[string]string{
		"environmentBinding.vagrantExecutablePathDigest": binding.VagrantExecutablePathDigest,
		"environmentBinding.workspaceDigest":             binding.WorkspaceDigest,
		"environmentBinding.repositoryDigest":            binding.RepositoryDigest,
	} {
		if !digestPattern.MatchString(digestValue) {
			return fmt.Errorf("%s is invalid", name)
		}
	}
	needsAnsible := action == ActionClusterDeploy
	for _, step := range workflow {
		if step.CommandKind == CommandKubesprayFacts || step.CommandKind == CommandKubesprayScale || step.CommandKind == CommandKubesprayRemoveNode {
			needsAnsible = true
			break
		}
	}
	if needsAnsible != (binding.AnsibleExecutablePathDigest != "") || (needsAnsible && !digestPattern.MatchString(binding.AnsibleExecutablePathDigest)) {
		return fmt.Errorf("environmentBinding.ansibleExecutablePathDigest is invalid for the workflow")
	}
	if binding.EnvironmentPolicy != "CLEAN_ALLOWLIST_ENVIRONMENT_V1" || binding.ProvisionExecutionTimeoutSec < 1 || binding.ProvisionExecutionTimeoutSec > 3600 || binding.CommandExecutionTimeoutSec < 1 || binding.CommandExecutionTimeoutSec > 3600 || binding.PostconditionTimeoutSec < 1 || binding.PostconditionTimeoutSec > 3600 {
		return fmt.Errorf("environment workflow executor binding is invalid")
	}
	return nil
}

func validateEnvironmentBaseline(action string, value BaselineSnapshot) error {
	if !digestPattern.MatchString(value.SourcesDigest) || !digestPattern.MatchString(value.EnvironmentFindingsDigest) || len(value.VMs) > 8 || (len(value.VMs) == 0 && action != ActionClusterDeploy) {
		return fmt.Errorf("environment baseline is invalid")
	}
	previous := ""
	for _, machine := range value.VMs {
		if !managedVMPattern.MatchString(machine.Name) || machine.Name <= previous || !uuidPattern.MatchString(machine.LibvirtUUID) || !digestPattern.MatchString(machine.DisksDigest) || !digestPattern.MatchString(machine.MachineDigest) || !digestPattern.MatchString(machine.VMStartStaticDigest) || !digestPattern.MatchString(machine.VMLifecycleStaticDigest) {
			return fmt.Errorf("environment baseline VM is invalid")
		}
		if err := validateBaselineSSHEndpoint(machine); err != nil {
			return err
		}
		previous = machine.Name
	}
	return nil
}

func validateClusterOperationIntegrity(o Operation) error {
	if o.Scope != o.Action+":cluster" || o.Target.Kind != "Cluster" || o.Target.Name != "cluster" || o.Target.Role != "cluster" || o.RiskLevel != RiskR3 || o.Target.VagrantMachine != "" || o.Target.LibvirtUUID != "" || o.Target.KubernetesNodeName != nil || o.Target.KubernetesNodeUID != nil || o.Target.InternalIP != "" || o.Target.InitialHealth != "" || o.Target.InitialBootID != "" {
		return fmt.Errorf("cluster operation target or scope is invalid")
	}
	for name, value := range map[string]string{
		"basis.configDigest": o.Basis.ConfigDigest, "basis.managedStateDigest": o.Basis.ManagedStateDigest,
		"basis.observedStateDigest": o.Basis.ObservedStateDigest, "basis.inventoryDigest": o.Basis.InventoryDigest,
	} {
		if !digestPattern.MatchString(value) {
			return fmt.Errorf("%s is invalid", name)
		}
	}
	if o.Basis.DisruptionDigest != "" {
		return fmt.Errorf("cluster workflow basis contains unsupported disruption evidence")
	}
	if err := validateClusterBaseline(o.Baseline); err != nil {
		return err
	}
	if !lockIDPattern.MatchString(o.Fencing.LockID) || o.Fencing.Token == 0 {
		return fmt.Errorf("fencing is invalid")
	}
	if err := validateClusterExecutor(o.Executor, o.EnvironmentBinding); err != nil {
		return err
	}
	if err := validateClusterWorkflow(o.Action, o.Workflow); err != nil {
		return err
	}
	if o.RecoveryPolicy.OrdinaryApplyReplay || o.RecoveryPolicy.AutomaticStopOnFailure || len(o.RecoveryPolicy.ResumeRequiredStatuses) != 2 || o.RecoveryPolicy.ResumeRequiredStatuses[0] != "PARTIAL" || o.RecoveryPolicy.ResumeRequiredStatuses[1] != "INTERRUPTED" {
		return fmt.Errorf("cluster workflow recoveryPolicy is invalid")
	}
	expectedID, err := admission.DeriveOperationID(o.PlanBinding.PlanID, o.ApprovalBinding.ApprovalID, o.EnvironmentBinding.EnvironmentID, o.Action, o.Scope)
	if err != nil || expectedID != o.OperationID {
		return fmt.Errorf("operationId does not match admission tuple")
	}
	expectedDigest, err := o.ExpectedDigest()
	if err != nil || expectedDigest != o.OperationDigest {
		return fmt.Errorf("operationDigest does not match operation semantics")
	}
	return nil
}

func validateClusterExecutor(value Executor, environment EnvironmentBinding) error {
	if value.Kind != ExecutorWorkflow || len(value.Arguments) != 0 || value.LifecycleBinding != nil || value.ExecutablePathDigest != "" || value.WorkingDirectoryDigest != "" || value.EnvironmentPolicy != "" || value.ExecutionTimeoutSeconds != 0 || value.PostconditionTimeoutSeconds != 0 {
		return fmt.Errorf("cluster workflow executor is invalid")
	}
	binding := value.ClusterBinding
	if binding == nil || !digestPattern.MatchString(binding.VagrantExecutablePathDigest) || !digestPattern.MatchString(binding.WorkspaceDigest) || binding.WorkspaceDigest != environment.WorkspaceDigest || binding.VagrantEnvironmentPolicy != EnvironmentPolicyVagrantCleanAllowlist || binding.HaltExecutionTimeoutSeconds != LifecycleHaltExecutionTimeoutSeconds || binding.StartExecutionTimeoutSeconds != LifecycleStartExecutionTimeoutSeconds || binding.PostconditionTimeoutSeconds != LifecyclePostconditionTimeoutSeconds {
		return fmt.Errorf("cluster workflow executor binding is invalid")
	}
	return nil
}

func validateClusterWorkflow(action string, workflow []WorkflowStep) error {
	if len(workflow) < 3 || len(workflow) > 16 {
		return fmt.Errorf("cluster workflow step count is invalid")
	}
	count := len(workflow)
	if action == ActionClusterRestart {
		if count%2 != 0 {
			return fmt.Errorf("cluster restart workflow phase boundary is invalid")
		}
		count /= 2
	}
	validatePhase := func(offset, length int, code, command string, descending bool) error {
		for index := 0; index < length; index++ {
			step := workflow[offset+index]
			wantNode := index + 1
			if descending {
				wantNode = length - index
			}
			if step.StepID != fmt.Sprintf("cluster-%02d-%s", offset+index+1, map[string]string{StepCodeClusterHalt: "halt", StepCodeClusterUp: "start"}[code]) || step.StepCode != code || step.CommandKind != command || step.Resource != fmt.Sprintf("k8s-%d", wantNode) || step.RequiredReceipt != ReceiptCommand {
				return fmt.Errorf("cluster workflow does not match its fixed %s sequence", action)
			}
		}
		return nil
	}
	switch action {
	case ActionClusterStop:
		return validatePhase(0, count, StepCodeClusterHalt, CommandVagrantStop, true)
	case ActionClusterStart:
		return validatePhase(0, count, StepCodeClusterUp, CommandVagrantStart, false)
	case ActionClusterRestart:
		if err := validatePhase(0, count, StepCodeClusterHalt, CommandVagrantStop, true); err != nil {
			return err
		}
		return validatePhase(count, count, StepCodeClusterUp, CommandVagrantStart, false)
	default:
		return fmt.Errorf("cluster workflow action is invalid")
	}
}

func validateClusterBaseline(value BaselineSnapshot) error {
	if !value.SourcesComplete || !digestPattern.MatchString(value.SourcesDigest) || !digestPattern.MatchString(value.EnvironmentFindingsDigest) || len(value.VMs) < 3 || len(value.VMs) > 8 {
		return fmt.Errorf("cluster baseline is incomplete or invalid")
	}
	for index, machine := range value.VMs {
		if machine.Name != fmt.Sprintf("k8s-%d", index+1) || !uuidPattern.MatchString(machine.LibvirtUUID) || !oneOf(machine.Health, "RUNNING_HEALTHY", "RUNNING_DEGRADED", "STOPPED", "MISSING", "INCONSISTENT", "UNKNOWN") || !digestPattern.MatchString(machine.DisksDigest) || !digestPattern.MatchString(machine.MachineDigest) || !digestPattern.MatchString(machine.VMStartStaticDigest) || !digestPattern.MatchString(machine.VMLifecycleStaticDigest) {
			return fmt.Errorf("cluster baseline VM %q is invalid", machine.Name)
		}
		if err := validateBaselineSSHEndpoint(machine); err != nil {
			return err
		}
	}
	return nil
}

// validateVMStartExecutor preserves the original, closed single-Vagrant
// executor shape. Mixed lifecycle workflows must never reuse it: doing so
// would collapse independent Vagrant/kubectl/kubeconfig bindings into one
// opaque digest.
func validateVMStartExecutor(value Executor) error {
	if value.Kind != ExecutorVagrantStart || !digestPattern.MatchString(value.ExecutablePathDigest) || !digestPattern.MatchString(value.WorkingDirectoryDigest) || value.EnvironmentPolicy != EnvironmentPolicyCleanAllowlist || value.LifecycleBinding != nil {
		return fmt.Errorf("vm.start executor is invalid")
	}
	if value.ExecutionTimeoutSeconds < 1 || value.ExecutionTimeoutSeconds > 3600 || value.PostconditionTimeoutSeconds < 1 || value.PostconditionTimeoutSeconds > 3600 {
		return fmt.Errorf("vm.start executor timeouts are invalid")
	}
	return nil
}

// validateLifecycleExecutor accepts only the complete, fixed Phase 3a
// workflow boundary. Each path digest is intentionally checked independently;
// a combined digest cannot prove which executable or kubeconfig was bound.
func validateLifecycleExecutor(value Executor, environment EnvironmentBinding) error {
	if value.Kind != ExecutorWorkflow || len(value.Arguments) != 0 {
		return fmt.Errorf("lifecycle workflow executor is invalid")
	}
	if value.ExecutablePathDigest != "" || value.WorkingDirectoryDigest != "" || value.EnvironmentPolicy != "" || value.ExecutionTimeoutSeconds != 0 || value.PostconditionTimeoutSeconds != 0 {
		return fmt.Errorf("lifecycle executor contains legacy combined bindings")
	}
	binding := value.LifecycleBinding
	if binding == nil {
		return fmt.Errorf("lifecycle executor binding is required")
	}
	for name, value := range map[string]string{
		"lifecycleBinding.vagrantExecutablePathDigest": binding.VagrantExecutablePathDigest,
		"lifecycleBinding.kubectlExecutablePathDigest": binding.KubectlExecutablePathDigest,
		"lifecycleBinding.kubeconfigPathDigest":        binding.KubeconfigPathDigest,
		"lifecycleBinding.workspaceDigest":             binding.WorkspaceDigest,
	} {
		if !digestPattern.MatchString(value) {
			return fmt.Errorf("%s is invalid", name)
		}
	}
	if binding.WorkspaceDigest != environment.WorkspaceDigest {
		return fmt.Errorf("lifecycleBinding.workspaceDigest does not match environmentBinding")
	}
	if binding.VagrantEnvironmentPolicy != EnvironmentPolicyVagrantCleanAllowlist || binding.KubectlEnvironmentPolicy != EnvironmentPolicyKubectlCleanAllowlist {
		return fmt.Errorf("lifecycle executor environment policies are invalid")
	}
	if binding.TimeoutPolicy != FixedLifecycleTimeoutPolicy() {
		return fmt.Errorf("lifecycle executor timeout policy is invalid")
	}
	return nil
}

func ValidateJournalEntry(e JournalEntry, o Operation) error {
	if e.APIVersion != APIVersion || e.Kind != KindJournalEntry {
		return fmt.Errorf("journal entry identity is invalid")
	}
	if !eventIDPattern.MatchString(e.EntryID) || !digestPattern.MatchString(e.EntryDigest) {
		return fmt.Errorf("journal entry ID or digest is invalid")
	}
	if e.OperationID != o.OperationID || e.OperationDigest != o.OperationDigest {
		return fmt.Errorf("journal entry operation binding is invalid")
	}
	if e.Attempt < 1 || e.Attempt > 4096 || e.Sequence < 1 || e.Sequence > 4096 {
		return fmt.Errorf("journal attempt or sequence is invalid")
	}
	if e.Sequence == 1 && e.PreviousEntryDigest != nil {
		return fmt.Errorf("first journal entry has a previous digest")
	}
	if e.Sequence > 1 && (e.PreviousEntryDigest == nil || !digestPattern.MatchString(*e.PreviousEntryDigest)) {
		return fmt.Errorf("journal previousEntryDigest is invalid")
	}
	if _, err := canonicalTime("recordedAt", e.RecordedAt); err != nil {
		return err
	}
	if err := validatePayload(e.Payload); err != nil {
		return err
	}
	expectedID, err := e.ExpectedID()
	if err != nil {
		return err
	}
	if expectedID != e.EntryID {
		return fmt.Errorf("entryId does not match journal semantics")
	}
	expectedDigest, err := e.ExpectedDigest()
	if err != nil {
		return err
	}
	if expectedDigest != e.EntryDigest {
		return fmt.Errorf("entryDigest does not match journal semantics")
	}
	return nil
}

func validatePayload(payload JournalPayload) error {
	switch p := payload.(type) {
	case ClaimRecorded:
		if p.Type != PayloadClaimRecorded || !claimIDPattern.MatchString(p.ClaimID) || !digestPattern.MatchString(p.ClaimDigest) {
			return fmt.Errorf("CLAIM_RECORDED payload is invalid")
		}
		_, err := canonicalTime("payload.claimedAt", p.ClaimedAt)
		return err
	case StepRunning:
		if p.Type != PayloadStepRunning || !stepIDPattern.MatchString(p.StepID) || !oneOf(p.StepCode, StepCodeVMStartNoProvision, StepCodeVMStopGraceful, StepCodeNodeCordon, StepCodeNodeDrain, StepCodeNodeUncordon, StepCodeClusterHalt, StepCodeClusterUp, StepCodeClusterProvision, StepCodeClusterDestroy, StepCodeNodeAddVM, StepCodeNodeAddGuestBaseline, StepCodeNodeAddFacts, StepCodeNodeAddScale, StepCodeNodeRemoveKubespray, StepCodeNodeRemoveVM, StepCodeNodeAddRecoveryVM, StepCodeNodeRemoveRecoveryTopology, StepCodeEnvironmentVerify) {
			return fmt.Errorf("STEP_RUNNING payload is invalid")
		}
		_, err := canonicalTime("payload.startedAt", p.StartedAt)
		return err
	case CommandCompleted:
		if p.Type != PayloadCommandCompleted || !stepIDPattern.MatchString(p.StepID) {
			return fmt.Errorf("COMMAND_COMPLETED payload is invalid")
		}
		switch p.Outcome {
		case "EXITED":
			if p.ExitCode == nil {
				return fmt.Errorf("EXITED requires exitCode")
			}
		case "START_ERROR", "TIMED_OUT", "SIGNALED", "UNKNOWN":
			if p.ExitCode != nil {
				return fmt.Errorf("%s requires null exitCode", p.Outcome)
			}
		default:
			return fmt.Errorf("command outcome is invalid")
		}
		if p.ExitCode != nil && (*p.ExitCode < 0 || *p.ExitCode > 255) {
			return fmt.Errorf("exitCode is invalid")
		}
		if !digestPattern.MatchString(p.StdoutDigest) || !digestPattern.MatchString(p.StderrDigest) || p.StdoutBytes < 0 || p.StdoutBytes > 1<<20 || p.StderrBytes < 0 || p.StderrBytes > 1<<20 {
			return fmt.Errorf("command evidence is invalid")
		}
		if err := validateFailureSummary(p); err != nil {
			return err
		}
		_, err := canonicalTime("payload.finishedAt", p.FinishedAt)
		return err
	case StepCompleted:
		if p.Type != PayloadStepCompleted || !stepIDPattern.MatchString(p.StepID) || !digestPattern.MatchString(p.ObservationDigest) || !digestPattern.MatchString(p.ReceiptDigest) {
			return fmt.Errorf("STEP_COMPLETED payload is invalid")
		}
		_, err := canonicalTime("payload.completedAt", p.CompletedAt)
		return err
	case ObservationRecorded:
		if p.Type != PayloadObservation || !oneOf(p.Phase, "PRE_EXECUTION", "STORAGE_PRECONDITION", "POST_EXECUTION", "RECOVERY") || !digestPattern.MatchString(p.ObservedStateDigest) {
			return fmt.Errorf("OBSERVATION_RECORDED payload is invalid")
		}
		if p.TopologyPublicationDigest != nil && (p.Phase != "POST_EXECUTION" || !digestPattern.MatchString(*p.TopologyPublicationDigest)) {
			return fmt.Errorf("topologyPublicationDigest is only valid as a canonical digest on POST_EXECUTION observation")
		}
		if _, err := canonicalTime("payload.observedAt", p.ObservedAt); err != nil {
			return err
		}
		if p.Phase == "RECOVERY" {
			if p.RecoveryFencing == nil || !lockIDPattern.MatchString(p.RecoveryFencing.LockID) || p.RecoveryFencing.Token == 0 {
				return fmt.Errorf("RECOVERY observation requires valid recoveryFencing")
			}
		} else if p.RecoveryFencing != nil {
			return fmt.Errorf("recoveryFencing is only valid for RECOVERY observation")
		}
		if p.PublicationFencing != nil && (p.Phase != "POST_EXECUTION" || p.TopologyPublicationDigest == nil || !lockIDPattern.MatchString(p.PublicationFencing.LockID) || p.PublicationFencing.Token == 0) {
			return fmt.Errorf("publicationFencing is invalid")
		}
		t := p.Target
		if (!lifecyclePattern.MatchString(t.Name) && t.Name != "cluster") || !oneOf(t.Health, "RUNNING_HEALTHY", "RUNNING_DEGRADED", "STOPPED", "MISSING", "INCONSISTENT", "UNKNOWN") || strings.TrimSpace(t.VagrantState) == "" || len(t.VagrantState) > 128 || strings.TrimSpace(t.LibvirtState) == "" || len(t.LibvirtState) > 128 || !oneOf(t.SSHState, "reachable", "unavailable", "unknown", "not-applicable") || !oneOf(t.KubernetesState, "ready", "not-ready", "missing", "unavailable", "unknown") {
			return fmt.Errorf("target observation is invalid")
		}
		if err := validateOptionalString("target.libvirtUUID", t.LibvirtUUID); err != nil {
			return err
		}
		if err := validateOptionalString("target.kubernetesNodeUID", t.KubernetesNodeUID); err != nil {
			return err
		}
		if err := validateOptionalString("target.internalIP", t.InternalIP); err != nil {
			return err
		}
		if err := validateOptionalString("target.bootId", t.BootID); err != nil {
			return err
		}
		if err := validateOptionalString("target.drainEvidenceDigest", t.DrainEvidenceDigest); err != nil {
			return err
		}
		if t.DrainEvidenceDigest != nil && !digestPattern.MatchString(*t.DrainEvidenceDigest) {
			return fmt.Errorf("target.drainEvidenceDigest is invalid")
		}
		if boolIs(t.WorkloadsDrained, true) && !validDigestPointer(t.DrainEvidenceDigest) {
			return fmt.Errorf("workloadsDrained requires a drainEvidenceDigest")
		}
		if t.WorkloadsDrained == nil && t.DrainEvidenceDigest != nil {
			return fmt.Errorf("drainEvidenceDigest requires workloadsDrained")
		}
		if t.InternalIP != nil {
			parsed := net.ParseIP(*t.InternalIP)
			if parsed == nil || parsed.To4() == nil || strings.Contains(*t.InternalIP, ":") {
				return fmt.Errorf("target.internalIP is invalid")
			}
		}
		if err := validateGuestBaselineObservation(t.GuestBaseline); err != nil {
			return err
		}
		if err := validateStoragePreconditionObservation(t.StoragePrecondition); err != nil {
			return err
		}
		if t.StoragePrecondition != nil && p.Phase != "STORAGE_PRECONDITION" {
			return fmt.Errorf("target.storagePrecondition is only valid on STORAGE_PRECONDITION observation")
		}
		if t.StoragePrecondition != nil && p.ObservationComplete != t.StoragePrecondition.Complete {
			return fmt.Errorf("target.storagePrecondition complete state does not match observationComplete")
		}
	case OperationTerminal:
		if p.Type != PayloadOperationTerminal || !oneOf(p.Status, "SUCCEEDED", "BLOCKED", "FAILED", "PARTIAL", "INTERRUPTED", "CANCELLED") || !oneOf(p.SideEffectState, "NOT_STARTED", "STARTED", "MAY_HAVE_STARTED") || !reasonPattern.MatchString(p.ReasonCode) || strings.TrimSpace(p.Message) == "" || len(p.Message) > 1024 || len(p.Evidence) > 64 {
			return fmt.Errorf("OPERATION_TERMINAL payload is invalid")
		}
		if _, err := canonicalTime("payload.completedAt", p.CompletedAt); err != nil {
			return err
		}
		for _, value := range p.Evidence {
			if strings.TrimSpace(value) == "" || len(value) > 512 {
				return fmt.Errorf("terminal evidence is invalid")
			}
		}
	default:
		return fmt.Errorf("unknown journal payload type %T", payload)
	}
	return nil
}

func validateStoragePreconditionObservation(value *StoragePreconditionObservation) error {
	if value == nil {
		return nil
	}
	if value.ExpectedCount < 1 || value.ExpectedCount > 8 || value.ExpectedSizeBytes < 1024*1024*1024 || value.ExpectedSizeBytes > 16384*1024*1024*1024 || !guestVGPattern.MatchString(value.ExpectedVolumeGroup) || value.MatchedStableIDCount < 0 || value.MatchedStableIDCount > 64 || len(value.Devices) > 8 || len(value.Findings) > 16 {
		return fmt.Errorf("target.storagePrecondition evidence is invalid")
	}
	seenIDs, seenDevices, seenFindings := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	for _, device := range value.Devices {
		if !storageStableIDPattern.MatchString(device.StableID) || (device.Device != "" && !storageDevicePattern.MatchString(device.Device)) || device.SizeBytes < 0 || (device.ExistingVG != "" && !guestVGPattern.MatchString(device.ExistingVG)) {
			return fmt.Errorf("target.storagePrecondition device is invalid")
		}
		if _, duplicate := seenIDs[device.StableID]; duplicate {
			return fmt.Errorf("target.storagePrecondition stable ID is duplicated")
		}
		seenIDs[device.StableID] = struct{}{}
		if device.Device != "" {
			if _, duplicate := seenDevices[device.Device]; duplicate {
				return fmt.Errorf("target.storagePrecondition device mapping is duplicated")
			}
			seenDevices[device.Device] = struct{}{}
		}
	}
	for _, finding := range value.Findings {
		if !storageFindingPattern.MatchString(finding) {
			return fmt.Errorf("target.storagePrecondition finding is invalid")
		}
		if _, duplicate := seenFindings[finding]; duplicate {
			return fmt.Errorf("target.storagePrecondition finding is duplicated")
		}
		seenFindings[finding] = struct{}{}
	}
	if value.Complete && (value.ExpectedCount != len(value.Devices) || value.MatchedStableIDCount != value.ExpectedCount || value.TargetVolumeGroupExists || len(value.Findings) != 0) {
		return fmt.Errorf("target.storagePrecondition complete evidence is inconsistent")
	}
	if value.Complete {
		for index, device := range value.Devices {
			wantID := fmt.Sprintf("/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-%d", index)
			if device.StableID != wantID || device.Device == "" || device.SizeBytes != value.ExpectedSizeBytes || device.RootDevice || device.Mounted || device.HasSignature || device.ExistingPV || device.ExistingVG != "" {
				return fmt.Errorf("target.storagePrecondition complete device evidence is inconsistent")
			}
		}
	}
	return nil
}

func validateGuestBaselineObservation(value *GuestBaselineObservation) error {
	if value == nil {
		return nil
	}
	if !guestTimeZonePattern.MatchString(value.ExpectedTimeZone) || !guestObservedTimeZonePattern.MatchString(value.TimeZone) || !oneOf(value.LocalRTC, "yes", "no") {
		return fmt.Errorf("target.guestBaseline clock evidence is invalid")
	}
	if len(value.ObservedVolumeGroups) > 32 || len(value.Findings) > 16 {
		return fmt.Errorf("target.guestBaseline evidence exceeds bounded limits")
	}
	seenGroups := map[string]struct{}{}
	for _, group := range value.ObservedVolumeGroups {
		if !guestVGPattern.MatchString(group) {
			return fmt.Errorf("target.guestBaseline observed volume group is invalid")
		}
		if _, duplicate := seenGroups[group]; duplicate {
			return fmt.Errorf("target.guestBaseline observed volume group is duplicated")
		}
		seenGroups[group] = struct{}{}
	}
	seenFindings := map[string]struct{}{}
	for _, finding := range value.Findings {
		if !guestFindingPattern.MatchString(finding) {
			return fmt.Errorf("target.guestBaseline finding is invalid")
		}
		if _, duplicate := seenFindings[finding]; duplicate {
			return fmt.Errorf("target.guestBaseline finding is duplicated")
		}
		seenFindings[finding] = struct{}{}
	}
	if value.VolumeGroupRequired {
		if value.ExpectedVolumeGroup == nil || !guestVGPattern.MatchString(*value.ExpectedVolumeGroup) {
			return fmt.Errorf("target.guestBaseline expected volume group is required and invalid")
		}
	} else if value.ExpectedVolumeGroup != nil {
		return fmt.Errorf("target.guestBaseline expected volume group is only valid when required")
	}
	if value.Complete && !guestBaselineComplete(value) {
		return fmt.Errorf("target.guestBaseline complete evidence is inconsistent")
	}
	return nil
}

func guestBaselineComplete(value *GuestBaselineObservation) bool {
	if value == nil || !value.Complete || value.ExpectedTimeZone != value.TimeZone || value.LocalRTC != "no" || !value.NTP || !value.NTPSynchronized || !value.ChronydActive || !value.ChronydEnabled || !value.SwapDisabled || !value.FirewalldInactive || !value.VolumeGroupReady || len(value.Findings) != 0 {
		return false
	}
	if !value.VolumeGroupRequired {
		return value.ExpectedVolumeGroup == nil
	}
	if value.ExpectedVolumeGroup == nil {
		return false
	}
	for _, group := range value.ObservedVolumeGroups {
		if group == *value.ExpectedVolumeGroup {
			return true
		}
	}
	return false
}

// validateFailureSummary keeps the journal's diagnostic field deliberately
// narrower than a process error. It is optional for compatibility with
// already-persisted journals, but when present it must be a bounded canonical
// classifier and can never look like a credential or raw key/value output.
func validateFailureSummary(receipt CommandCompleted) error {
	summary := receipt.FailureSummary
	if summary == nil {
		return nil
	}
	if receipt.Outcome == "EXITED" && receipt.ExitCode != nil && *receipt.ExitCode == 0 {
		return fmt.Errorf("successful command receipt must not contain failureSummary")
	}
	wantCode := FailureSummaryCodeCommandUnknown
	switch receipt.Outcome {
	case "EXITED":
		wantCode = FailureSummaryCodeCommandExitNonzero
	case "START_ERROR":
		wantCode = FailureSummaryCodeCommandStartError
	case "TIMED_OUT":
		wantCode = FailureSummaryCodeCommandTimedOut
	case "SIGNALED":
		wantCode = FailureSummaryCodeCommandSignaled
	case "UNKNOWN":
		wantCode = FailureSummaryCodeCommandUnknown
	}
	if summary.Code != wantCode {
		return fmt.Errorf("failureSummary.code does not match command outcome")
	}
	if strings.TrimSpace(summary.Message) != summary.Message || len(summary.Message) == 0 || len(summary.Message) > 256 {
		return fmt.Errorf("failureSummary.message is invalid")
	}
	for _, character := range summary.Message {
		if character < 0x20 || character > 0x7e {
			return fmt.Errorf("failureSummary.message contains non-printable text")
		}
	}
	lower := strings.ToLower(summary.Message)
	for _, marker := range []string{
		"kubeconfig", "password", "passwd", "secret", "token", "credential",
		"authorization", "bearer", "cookie", "netrc", "api_key", "api-key",
		"access_key", "access-key", "private_key", "private-key",
	} {
		if strings.Contains(lower, marker) {
			return fmt.Errorf("failureSummary.message contains sensitive text")
		}
	}
	if strings.Contains(summary.Message, "=") {
		return fmt.Errorf("failureSummary.message contains raw key-value text")
	}
	return nil
}

func validInitialHealth(action, health string) bool {
	if action == ActionVMStart {
		return health == "STOPPED"
	}
	return health == "RUNNING_HEALTHY"
}

func validLifecycleTarget(o Operation) bool {
	if o.Action == ActionVMStart {
		return workerPattern.MatchString(o.Target.Name) && o.Target.Role == "worker" && o.RiskLevel == RiskR1
	}
	return workerPattern.MatchString(o.Target.Name) && o.Target.Role == "worker" && o.RiskLevel == RiskR2
}

func validateWorkflow(action string, workflow []WorkflowStep) error {
	if len(workflow) == 0 || len(workflow) > 8 {
		return fmt.Errorf("workflow step count is invalid")
	}
	seen := make(map[string]struct{}, len(workflow))
	for _, step := range workflow {
		if !stepIDPattern.MatchString(step.StepID) || step.RequiredReceipt != ReceiptCommand {
			return fmt.Errorf("workflow step is invalid")
		}
		if _, exists := seen[step.StepID]; exists {
			return fmt.Errorf("workflow stepId is duplicated")
		}
		seen[step.StepID] = struct{}{}
		commandKinds := map[string]string{
			StepCodeNodeCordon:         CommandKubectlCordon,
			StepCodeNodeDrain:          CommandKubectlDrain,
			StepCodeVMStopGraceful:     CommandVagrantStop,
			StepCodeVMStartNoProvision: CommandVagrantStart,
			StepCodeNodeUncordon:       CommandKubectlUncordon,
		}
		if commandKinds[step.StepCode] == "" || step.CommandKind != commandKinds[step.StepCode] {
			return fmt.Errorf("workflow step code and command kind do not match")
		}
	}
	wantCodes := map[string][]string{
		ActionVMStart: {StepCodeVMStartNoProvision},
		ActionVMStop:  {StepCodeNodeCordon, StepCodeNodeDrain, StepCodeVMStopGraceful},
	}[action]
	if action == ActionVMRestart {
		// Phase 3a only executes Workers that were schedulable before the
		// workflow. A restart therefore has no valid four-step variant: its
		// immutable intent must reserve the final uncordon receipt before any
		// cordon, drain, halt, or start boundary can be recorded.
		wantCodes = []string{StepCodeNodeCordon, StepCodeNodeDrain, StepCodeVMStopGraceful, StepCodeVMStartNoProvision, StepCodeNodeUncordon}
	}
	if len(workflow) != len(wantCodes) {
		return fmt.Errorf("workflow does not match operation action")
	}
	for index := range wantCodes {
		if workflow[index].StepCode != wantCodes[index] {
			return fmt.Errorf("workflow step order does not match operation action")
		}
	}
	return nil
}

func validateEnvironmentWorkflow(action string, workflow []WorkflowStep) error {
	if len(workflow) == 0 || len(workflow) > 5 {
		return fmt.Errorf("environment workflow step count is invalid")
	}
	want := map[string][][]struct{ code, command, resource string }{
		ActionClusterDeploy:  {{{StepCodeClusterProvision, CommandVagrantProvision, "cluster"}, {StepCodeEnvironmentVerify, CommandEnvironmentVerify, "cluster"}}},
		ActionClusterDestroy: {{{StepCodeClusterDestroy, CommandVagrantDestroy, "cluster"}, {StepCodeEnvironmentVerify, CommandEnvironmentVerify, "cluster"}}},
		ActionNodeAdd: {
			{{StepCodeNodeAddVM, CommandVagrantStart, ""}, {StepCodeNodeAddGuestBaseline, CommandVagrantGuestBaseline, ""}, {StepCodeNodeAddFacts, CommandKubesprayFacts, ""}, {StepCodeNodeAddScale, CommandKubesprayScale, ""}, {StepCodeEnvironmentVerify, CommandEnvironmentVerify, ""}},
			{{StepCodeNodeAddVM, CommandVagrantStart, ""}, {StepCodeNodeAddFacts, CommandKubesprayFacts, ""}, {StepCodeNodeAddScale, CommandKubesprayScale, ""}, {StepCodeEnvironmentVerify, CommandEnvironmentVerify, ""}},
		},
		ActionNodeRemove: {{{StepCodeNodeDrain, CommandKubectlDrain, ""}, {StepCodeNodeRemoveKubespray, CommandKubesprayRemoveNode, ""}, {StepCodeNodeRemoveVM, CommandVagrantDestroy, ""}, {StepCodeEnvironmentVerify, CommandEnvironmentVerify, ""}}},
		ActionNodeAddRecovery: {
			{{StepCodeNodeAddRecoveryVM, CommandVagrantDestroy, ""}, {StepCodeEnvironmentVerify, CommandEnvironmentVerify, ""}},
			{{StepCodeNodeRemoveKubespray, CommandKubesprayRemoveNode, ""}, {StepCodeNodeAddRecoveryVM, CommandVagrantDestroy, ""}, {StepCodeEnvironmentVerify, CommandEnvironmentVerify, ""}},
		},
		ActionNodeRemoveRecovery: {{{StepCodeNodeRemoveRecoveryTopology, CommandStateTopologyReconcile, ""}, {StepCodeEnvironmentVerify, CommandEnvironmentVerify, ""}}},
	}
	variants, ok := want[action]
	if !ok {
		return fmt.Errorf("environment workflow does not match operation action")
	}
	var expected []struct{ code, command, resource string }
	for _, variant := range variants {
		if len(variant) == len(workflow) {
			expected = variant
			break
		}
	}
	if len(expected) == 0 {
		return fmt.Errorf("environment workflow does not match operation action")
	}
	seen := map[string]struct{}{}
	for index, step := range workflow {
		if !stepIDPattern.MatchString(step.StepID) || step.RequiredReceipt != ReceiptCommand || step.StepID != fmt.Sprintf("environment-%02d", index+1) {
			return fmt.Errorf("environment workflow step identity is invalid")
		}
		if _, exists := seen[step.StepID]; exists {
			return fmt.Errorf("environment workflow stepId is duplicated")
		}
		seen[step.StepID] = struct{}{}
		item := expected[index]
		if step.StepCode != item.code || step.CommandKind != item.command || (item.resource != "" && step.Resource != item.resource) {
			return fmt.Errorf("environment workflow step order does not match operation action")
		}
		if item.resource == "" && !workerPattern.MatchString(step.Resource) {
			return fmt.Errorf("environment workflow resource is invalid")
		}
	}
	return nil
}

func validateBaseline(value BaselineSnapshot, target Target) error {
	if !value.SourcesComplete || !digestPattern.MatchString(value.SourcesDigest) || !digestPattern.MatchString(value.EnvironmentFindingsDigest) || len(value.VMs) < 1 || len(value.VMs) > 8 {
		return fmt.Errorf("baseline is incomplete or invalid")
	}
	foundTarget := false
	previousName := ""
	for index, machine := range value.VMs {
		if !managedVMPattern.MatchString(machine.Name) || (index > 0 && machine.Name <= previousName) {
			return fmt.Errorf("baseline VMs must have unique canonical name order")
		}
		previousName = machine.Name
		if !uuidPattern.MatchString(machine.LibvirtUUID) || !oneOf(machine.Health, "RUNNING_HEALTHY", "RUNNING_DEGRADED", "STOPPED", "MISSING", "INCONSISTENT", "UNKNOWN") || strings.TrimSpace(machine.VagrantState) == "" || len(machine.VagrantState) > 128 || strings.TrimSpace(machine.LibvirtState) == "" || len(machine.LibvirtState) > 128 || !digestPattern.MatchString(machine.DisksDigest) || !digestPattern.MatchString(machine.MachineDigest) || !digestPattern.MatchString(machine.VMStartStaticDigest) || !digestPattern.MatchString(machine.VMLifecycleStaticDigest) {
			return fmt.Errorf("baseline VM %q is invalid", machine.Name)
		}
		if err := validateBaselineSSHEndpoint(machine); err != nil {
			return err
		}
		for name, optional := range map[string]*string{
			"kubernetesNodeName": machine.KubernetesNodeName,
			"kubernetesNodeUID":  machine.KubernetesNodeUID,
			"internalIP":         machine.InternalIP,
		} {
			if err := validateOptionalString("baseline."+name, optional); err != nil {
				return err
			}
		}
		if machine.InternalIP != nil {
			parsed := net.ParseIP(*machine.InternalIP)
			if parsed == nil || parsed.To4() == nil || strings.Contains(*machine.InternalIP, ":") {
				return fmt.Errorf("baseline.internalIP is invalid")
			}
		}
		if machine.KubernetesNodeName == nil {
			if machine.KubernetesNodeUID != nil || machine.InternalIP != nil || machine.Cordoned != nil {
				return fmt.Errorf("baseline VM %q has partial Kubernetes identity", machine.Name)
			}
		} else if *machine.KubernetesNodeName != machine.Name || machine.KubernetesNodeUID == nil || machine.InternalIP == nil || machine.Cordoned == nil {
			return fmt.Errorf("baseline VM %q has partial Kubernetes identity", machine.Name)
		}
		if machine.Name == target.Name {
			foundTarget = true
			if machine.LibvirtUUID != target.LibvirtUUID || machine.Health != target.InitialHealth || !equalOptionalString(machine.KubernetesNodeName, target.KubernetesNodeName) || !equalOptionalString(machine.KubernetesNodeUID, target.KubernetesNodeUID) || machine.InternalIP == nil || *machine.InternalIP != target.InternalIP {
				return fmt.Errorf("baseline target does not match operation target")
			}
		}
	}
	if !foundTarget {
		return fmt.Errorf("baseline does not contain operation target")
	}
	return nil
}

func validateBaselineSSHEndpoint(machine BaselineVM) error {
	host := strings.TrimSpace(machine.SSHHost)
	if host == "" && machine.SSHPort == 0 {
		return nil
	}
	if host == "" || machine.SSHPort < 1 || machine.SSHPort > 65535 || len(host) > 255 || strings.ContainsAny(host, " \t\r\n") {
		return fmt.Errorf("baseline VM %q has an invalid SSH endpoint", machine.Name)
	}
	return nil
}

func equalOptionalString(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func validateOptionalString(name string, value *string) error {
	if value != nil && (strings.TrimSpace(*value) == "" || len(*value) > 512) {
		return fmt.Errorf("%s is invalid", name)
	}
	return nil
}
func oneOf(value string, values ...string) bool {
	for _, candidate := range values {
		if value == candidate {
			return true
		}
	}
	return false
}
