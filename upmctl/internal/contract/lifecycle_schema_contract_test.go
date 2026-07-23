package contract

import (
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	upmoperation "github.com/upmio/kubespray-upm/upmctl/internal/operation"
)

func TestLifecycleApprovalAndClaimSchemasRequireMaintenanceBasis(t *testing.T) {
	candidate := validRepresentativePlan(t)
	approved, claim := representativeApprovalAndClaim(t, candidate, time.Date(2026, 7, 17, 0, 1, 0, 0, time.UTC))

	approvalDocument := lifecycleApprovalDocument(t, approved)
	validateDocument(t, "approval.schema.json", approvalDocument)
	for _, missing := range []string{"inventoryDigest", "disruptionDigest"} {
		t.Run("approval-missing-"+missing, func(t *testing.T) {
			value := lifecycleApprovalDocument(t, approved)
			delete(value["basis"].(map[string]any), missing)
			assertSchemaRejects(t, "approval.schema.json", value)
		})
	}

	claimDocument := lifecycleClaimDocument(t, claim)
	validateDocument(t, "plan-claim.schema.json", claimDocument)
	for _, missing := range []string{"inventoryDigest", "disruptionDigest"} {
		t.Run("claim-missing-"+missing, func(t *testing.T) {
			value := lifecycleClaimDocument(t, claim)
			delete(value["basis"].(map[string]any), missing)
			assertSchemaRejects(t, "plan-claim.schema.json", value)
		})
	}
}

func TestLifecycleOperationSchemaRequiresDurableUncordonStep(t *testing.T) {
	intent := representativeOperation(t)
	intent.Action = upmoperation.ActionVMRestart
	intent.Scope = "vm.restart:k8s-3"
	intent.OperationDigest = ""
	intent.Target.InitialHealth = "RUNNING_HEALTHY"
	intent.Target.InitialBootID = "boot-before-restart"
	intent.Basis.InventoryDigest = contractDigest("b")
	intent.Basis.DisruptionDigest = contractDigest("c")
	intent.Baseline.VMs[0].Health = "RUNNING_HEALTHY"
	intent.Baseline.VMs[0].VagrantState = "running"
	intent.Baseline.VMs[0].LibvirtState = "running"
	intent.Executor = upmoperation.Executor{LifecycleBinding: &upmoperation.LifecycleExecutionBinding{
		VagrantExecutablePathDigest: contractDigest("d"),
		KubectlExecutablePathDigest: contractDigest("e"),
		KubeconfigPathDigest:        contractDigest("f"),
		WorkspaceDigest:             intent.EnvironmentBinding.WorkspaceDigest,
		VagrantEnvironmentPolicy:    upmoperation.EnvironmentPolicyVagrantCleanAllowlist,
		KubectlEnvironmentPolicy:    upmoperation.EnvironmentPolicyKubectlCleanAllowlist,
		TimeoutPolicy:               upmoperation.FixedLifecycleTimeoutPolicy(),
	}}
	intent.Workflow = []upmoperation.WorkflowStep{
		{StepID: "lifecycle-cordon", StepCode: upmoperation.StepCodeNodeCordon, CommandKind: upmoperation.CommandKubectlCordon, RequiredReceipt: upmoperation.ReceiptCommand},
		{StepID: "lifecycle-drain", StepCode: upmoperation.StepCodeNodeDrain, CommandKind: upmoperation.CommandKubectlDrain, RequiredReceipt: upmoperation.ReceiptCommand},
		{StepID: "lifecycle-stop", StepCode: upmoperation.StepCodeVMStopGraceful, CommandKind: upmoperation.CommandVagrantStop, RequiredReceipt: upmoperation.ReceiptCommand},
		{StepID: "lifecycle-start", StepCode: upmoperation.StepCodeVMStartNoProvision, CommandKind: upmoperation.CommandVagrantStart, RequiredReceipt: upmoperation.ReceiptCommand},
		{StepID: "lifecycle-uncordon", StepCode: upmoperation.StepCodeNodeUncordon, CommandKind: upmoperation.CommandKubectlUncordon, RequiredReceipt: upmoperation.ReceiptCommand},
	}
	operationID, err := admission.DeriveOperationID(intent.PlanBinding.PlanID, intent.ApprovalBinding.ApprovalID, intent.EnvironmentBinding.EnvironmentID, intent.Action, intent.Scope)
	if err != nil {
		t.Fatal(err)
	}
	intent.OperationID = operationID
	intent, err = upmoperation.NewIntent(intent)
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation.schema.json", intent)

	missingUncordon := asJSONDocument(t, intent).(map[string]any)
	workflow := missingUncordon["workflow"].([]any)
	missingUncordon["workflow"] = workflow[:4]
	assertSchemaRejects(t, "operation.schema.json", missingUncordon)

	missingKubeconfig := asJSONDocument(t, intent).(map[string]any)
	delete(missingKubeconfig["executor"].(map[string]any)["lifecycleBinding"].(map[string]any), "kubeconfigPathDigest")
	assertSchemaRejects(t, "operation.schema.json", missingKubeconfig)

	wrongEnvironmentPolicy := asJSONDocument(t, intent).(map[string]any)
	wrongEnvironmentPolicy["executor"].(map[string]any)["lifecycleBinding"].(map[string]any)["kubectlEnvironmentPolicy"] = upmoperation.EnvironmentPolicyCleanAllowlist
	assertSchemaRejects(t, "operation.schema.json", wrongEnvironmentPolicy)

	wrongTimeout := asJSONDocument(t, intent).(map[string]any)
	wrongTimeout["executor"].(map[string]any)["lifecycleBinding"].(map[string]any)["timeoutPolicy"].(map[string]any)["haltExecutionTimeoutSeconds"] = float64(301)
	assertSchemaRejects(t, "operation.schema.json", wrongTimeout)

	legacyCombinedBinding := asJSONDocument(t, intent).(map[string]any)
	legacyCombinedBinding["executor"].(map[string]any)["executablePathDigest"] = contractDigest("d")
	assertSchemaRejects(t, "operation.schema.json", legacyCombinedBinding)
}

func lifecycleApprovalDocument(t *testing.T, value any) map[string]any {
	t.Helper()
	document := asJSONDocument(t, value).(map[string]any)
	document["action"] = "vm.restart"
	document["riskLevel"] = "R2"
	document["approvalScope"] = "vm.restart:k8s-3"
	basis := document["basis"].(map[string]any)
	basis["inventoryDigest"] = contractDigest("b")
	basis["disruptionDigest"] = contractDigest("c")
	return document
}

func lifecycleClaimDocument(t *testing.T, value any) map[string]any {
	t.Helper()
	document := asJSONDocument(t, value).(map[string]any)
	document["action"] = "vm.restart"
	document["scope"] = "vm.restart:k8s-3"
	basis := document["basis"].(map[string]any)
	basis["inventoryDigest"] = contractDigest("b")
	basis["disruptionDigest"] = contractDigest("c")
	return document
}
