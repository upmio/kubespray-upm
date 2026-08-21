package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/app"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upmlogging "github.com/upmio/kubespray-upm/upmctl/internal/logging"
	"github.com/upmio/kubespray-upm/upmctl/internal/managedenv"
	upmoperation "github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	upmreadiness "github.com/upmio/kubespray-upm/upmctl/internal/readiness"
	upmstatus "github.com/upmio/kubespray-upm/upmctl/internal/status"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

func TestManagedEnvironmentAdoptionConformsToSchema(t *testing.T) {
	state := managedenv.State{
		APIVersion: managedenv.APIVersion, Kind: managedenv.Kind, EnvironmentID: "env-contract", Workspace: "/workspace",
		Files: map[string]string{
			"Vagrantfile":       "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"vagrant/config.rb": "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		},
		Machines: map[string]string{
			"k8s-1": "11111111-1111-4111-8111-111111111111",
			"k8s-2": "22222222-2222-4222-8222-222222222222",
			"k8s-3": "33333333-3333-4333-8333-333333333333",
		},
		Adoption: managedenv.Adoption{
			AdoptedAt:     "2026-07-17T12:00:00Z",
			Actor:         managedenv.Actor{Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "host", Source: "human-cli", AuthMethod: "interactive-tty"},
			HumanPresence: managedenv.HumanPresence{Method: "typed-challenge", Terminal: "/dev/tty", ChallengeDigest: "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", ConfirmedAt: "2026-07-17T12:00:00Z"},
			Reason:        "verified legacy identities", RequestID: "req-contract", CLIVersion: "0.1.0-test",
		},
	}
	validateDocument(t, "managed-environment.schema.json", state)
}

func TestEnvironmentStatusConformsToSchema(t *testing.T) {
	value := upmstatus.Environment{
		Mode: "managed", Health: "DEGRADED", ObservationComplete: false,
		RepositoryRoot: "/repo", Workspace: "/workspace",
		Config:       upmstatus.ConfigStatus{Present: true, Safe: true, Complete: true, Valid: true, Digest: "sha256:test", Status: "SAFE_COMPLETE"},
		ManagedState: upmstatus.ManagedStatus{Present: true, Valid: true, Trust: upmcontext.TrustManagedValid},
		Cluster:      upmstatus.ClusterStatus{APIState: "reachable", KubeconfigPresent: true, ExpectedNodes: 1, VagrantMachines: 1, LibvirtDomains: 1, KubernetesNodes: 1},
		VMSummary:    upmstatus.VMSummary{Expected: 1, Degraded: 1},
		Findings:     []upmstatus.Finding{{Code: "SSH_NOT_CHECKED", Severity: "warning", Scope: "ssh", Resource: "k8s-1", Message: "SSH reachability is not checked in Phase 1b"}},
	}
	validateDocument(t, "observed-state.schema.json", value)
}

func TestDeclarativeEnvironmentConfigSchemasConformToPublicDefaultsAndRedaction(t *testing.T) {
	input := map[string]any{
		"apiVersion": "upmctl.upm.io/v1alpha1",
		"kind":       "EnvironmentConfig",
		"metadata":   map[string]any{"environmentId": "env-contract"},
		"spec": map[string]any{
			"provider": "libvirt",
			"topology": map[string]any{
				"prefix": "k8s", "controlPlaneCount": 1, "etcdCount": 1, "upmServiceWorkerCount": 1,
			},
			"virtualization": map[string]any{
				"guestOS": "rockylinux9", "timeZone": "Asia/Shanghai",
				"resources": map[string]any{
					"controlPlane":     map[string]any{"cpu": 4, "memoryMiB": 4096},
					"upmServiceWorker": map[string]any{"cpu": 4, "memoryMiB": 4096},
					"worker":           map[string]any{"cpu": 6, "memoryMiB": 8192},
				},
				"dataDisks": map[string]any{},
			},
			"network":    map[string]any{"mode": "nat", "dnsServers": []string{"8.8.8.8"}},
			"kubernetes": map[string]any{"version": "1.36.1", "cni": map[string]any{"name": "calico"}},
		},
	}
	// Published defaults are optional at the serialized input boundary and are
	// materialized by environmentconfig.Decode before any digest is computed.
	validateDocument(t, "environment-config.schema.json", input)

	summary := map[string]any{
		"environmentId": "env-contract", "nodeCount": 5, "totalCPU": 26,
		"totalMemoryMiB": 32768, "totalDataDiskGiB": 0, "networkMode": "nat",
		"cni": "calico", "kubernetesVersion": "1.36.1", "secretReferenceCount": 0,
	}
	initResult := map[string]any{
		"disposition": "CREATED", "path": "/configs/env-contract.json",
		"configDigest": "sha256:" + strings.Repeat("a", 64), "summary": summary,
		"secretReferences": []any{},
	}
	validateDocument(t, "config-init-result.schema.json", initResult)
	// The public init result intentionally has no raw EnvironmentConfig field:
	// a raw secret reference would expose its absolute local path.
	unsafeInit := asJSONDocument(t, initResult).(map[string]any)
	unsafeInit["config"] = input
	assertSchemaRejects(t, "config-init-result.schema.json", unsafeInit)

	checks := []any{
		map[string]any{"group": "schema", "status": "PASSED", "message": "strict document decoding passed"},
		map[string]any{"group": "semantics", "status": "PASSED", "message": "typed semantic validation passed"},
		map[string]any{"group": "capacity", "status": "NOT_CHECKED", "message": "requires deploy-time host observation"},
		map[string]any{"group": "network", "status": "NOT_CHECKED", "message": "requires deploy-time host observation"},
		map[string]any{"group": "secrets", "status": "NOT_CHECKED", "message": "only reference shape was checked"},
	}
	validateDocument(t, "environment-config-validation.schema.json", map[string]any{
		"path": "/configs/env-contract.json", "valid": true,
		"configDigest": "sha256:" + strings.Repeat("b", 64), "checks": checks,
		"findings": []any{}, "summary": summary, "secretReferences": []any{},
	})
	invalidChecks := append([]any{}, checks...)
	invalidChecks[0] = map[string]any{"group": "schema", "status": "FAILED", "message": "strict document decoding failed"}
	invalidChecks[1] = map[string]any{"group": "semantics", "status": "NOT_CHECKED", "message": "not evaluated after decode failure"}
	validateDocument(t, "environment-config-validation.schema.json", map[string]any{
		"path": "/configs/env-contract.json", "valid": false, "checks": invalidChecks,
		"findings": []any{map[string]any{"code": "DECODE", "field": "/", "message": "configuration content could not be decoded safely"}},
	})

	for _, test := range []struct {
		name  string
		value string
		valid bool
	}{
		{name: "63 characters", value: strings.Repeat("a", 63), valid: true},
		{name: "64 characters", value: strings.Repeat("a", 64), valid: true},
		{name: "127 characters", value: strings.Repeat("a", 127), valid: true},
		{name: "128 characters", value: strings.Repeat("a", 128)},
		{name: "leading plus", value: "+vg.data-1", valid: true},
		{name: "leading underscore", value: "_vg.data-1", valid: true},
		{name: "leading hyphen", value: "-vg"},
		{name: "leading dot", value: ".vg"},
	} {
		t.Run("volume group "+test.name, func(t *testing.T) {
			candidate := cloneJSONDocument(t, input).(map[string]any)
			candidate["spec"].(map[string]any)["virtualization"].(map[string]any)["dataDisks"] = map[string]any{
				"enabled": true, "countPerWorker": float64(1), "sizeGiB": float64(200),
				"volumeGroup": test.value, "createVolumeGroup": true,
			}
			if test.valid {
				validateDocument(t, "environment-config.schema.json", candidate)
				return
			}
			assertSchemaRejects(t, "environment-config.schema.json", candidate)
		})
	}
}

func TestVMInspectionConformsToSchema(t *testing.T) {
	value := vm.Machine{
		Name: "k8s-1", Index: 1, Expected: true, Managed: true,
		Role: "control-plane-etcd-worker", Health: "RUNNING_DEGRADED", Consistency: "degraded",
		VagrantState: "running", LibvirtID: "11111111-1111-4111-8111-111111111111", LibvirtState: "running", KubernetesState: "ready",
		Identity:   vm.Identity{VagrantMachine: "k8s-1", LibvirtUUID: "11111111-1111-4111-8111-111111111111", DomainName: "env_k8s-1", KubernetesNode: "k8s-1", KubernetesNodeUID: "uid-1"},
		Power:      vm.Power{Desired: "unknown", Vagrant: "running", Libvirt: "running"},
		Network:    vm.Network{Addresses: []string{"192.168.200.101"}, InternalIP: "192.168.200.101", SSHHost: "192.168.200.101", SSHPort: 22, SSHState: "endpoint-configured"},
		Kubernetes: vm.Kubernetes{Present: true, Ready: true, State: "ready"},
		Resources:  vm.Resources{CPU: 4, MemoryMiB: 4096, DataDisks: 0, ObservedDisks: []vm.Disk{{Type: "file", Device: "disk", Target: "vda", Source: "/var/lib/libvirt/images/node.img"}}},
		Sources:    map[string]string{"config": "declared", "vagrant": "observed", "libvirt": "observed", "libvirtInventory": "observed", "libvirtInfo": "observed", "blockDevices": "observed", "kubernetes": "observed", "ssh": "endpoint-configured"},
		Findings:   []vm.Finding{{Code: "SSH_REACHABILITY_NOT_CHECKED", Severity: "warning", Source: "ssh", Resource: "k8s-1", Message: "only endpoint metadata is observed"}},
	}
	validateDocument(t, "vm-inspection.schema.json", value)
}

func TestRuntimeLogEventsConformToSchema(t *testing.T) {
	exitCode := 3
	errorCode := "UPMCTL_USAGE"
	validateDocument(t, "runtime-log-event.schema.json", upmlogging.Event{
		LogVersion: "upmctl.runtime/v1", Timestamp: "2026-07-17T01:02:03Z",
		RequestID: "req-runtime-log", Command: "approval grant", Event: "start",
	})
	validateDocument(t, "runtime-log-event.schema.json", upmlogging.Event{
		LogVersion: "upmctl.runtime/v1", Timestamp: "2026-07-17T01:02:04Z",
		RequestID: "req-runtime-log", Command: "approval grant", Event: "error",
		ExitCode: &exitCode, ErrorCode: &errorCode,
	})
	validateDocument(t, "runtime-log-event.schema.json", upmlogging.Event{
		LogVersion: "upmctl.runtime/v1", Timestamp: "2026-07-17T01:02:05Z",
		RequestID: "req-runtime-log", Command: "apply", Event: "complete", ExitCode: &exitCode,
	})
	validateDocument(t, "runtime-log-event.schema.json", upmlogging.Event{
		LogVersion: "upmctl.runtime/v1", Timestamp: "2026-07-17T01:02:06Z",
		RequestID: "req-runtime-log", Command: "operation get", Event: "complete", ExitCode: &exitCode,
	})

	invalid := asJSONDocument(t, upmlogging.Event{
		LogVersion: "upmctl.runtime/v1", Timestamp: "2026-07-17T01:02:03Z",
		RequestID: "req-runtime-log", Command: "approval grant secret", Event: "start",
	})
	if err := validateSchemaDocument(t, "runtime-log-event.schema.json", invalid); err == nil {
		t.Fatal("runtime log schema accepted a command containing an argument value")
	}
}

func TestPhase2PlanConformsToSchema(t *testing.T) {
	validateDocument(t, "plan.schema.json", representativePlan())
}

func TestM1EnvironmentPlansConformToSchema(t *testing.T) {
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tests := []struct {
		name       string
		action     string
		targetKind string
		targetName string
		recovery   bool
	}{
		{name: "cluster deploy", action: upmplan.ActionClusterDeploy, targetKind: "Cluster", targetName: "cluster"},
		{name: "cluster destroy", action: upmplan.ActionClusterDestroy, targetKind: "Cluster", targetName: "cluster"},
		{name: "node add", action: upmplan.ActionNodeAdd, targetKind: "Node", targetName: "k8s-4"},
		{name: "node remove", action: upmplan.ActionNodeRemove, targetKind: "Node", targetName: "k8s-4"},
		{name: "node add recovery", action: upmplan.ActionNodeAddRecovery, targetKind: "Node", targetName: "k8s-4", recovery: true},
		{name: "node remove recovery", action: upmplan.ActionNodeRemoveRecovery, targetKind: "Node", targetName: "k8s-4", recovery: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.action == upmplan.ActionNodeAdd {
				validateDocument(t, "plan.schema.json", representativeNodeAddPlan(t))
				return
			}
			candidate := representativePlan()
			candidate.Action = test.action
			candidate.RiskLevel = "R2"
			if test.targetKind == "Cluster" {
				candidate.RiskLevel = "R3"
			}
			candidate.Basis.InventoryDigest = digest
			candidate.Target = upmplan.Target{Kind: test.targetKind, Name: test.targetName}
			candidate.ApprovalScope = test.action + ":" + test.targetName
			candidate.AcceptanceRefs = []string{"AC-M1-ENV-001"}
			candidate.Steps = []upmplan.Step{{ID: "environment-01", Code: "FIXED_STEP", Resource: test.targetName, Postconditions: []string{"fixed postcondition"}, AcceptanceRefs: []string{"AC-M1-ENV-001"}}}
			if test.recovery {
				candidate.RecoveryOfOperationID = "operation-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			}
			validateDocument(t, "plan.schema.json", candidate)
		})
	}

	t.Run("node add exact current and historical contracts", func(t *testing.T) {
		current := representativeNodeAddPlan(t)
		validateDocument(t, "plan.schema.json", current)

		historical := current
		historical.RiskLevel = "R2"
		historical.Steps = []upmplan.Step{current.Steps[0], current.Steps[2], current.Steps[3], current.Steps[4]}
		for index := range historical.Steps {
			historical.Steps[index].ID = fmt.Sprintf("node.add-%02d", index+1)
		}
		validateDocument(t, "plan.schema.json", historical)

		currentDocument := asJSONDocument(t, current).(map[string]any)
		historicalDocument := asJSONDocument(t, historical).(map[string]any)
		for _, test := range []struct {
			name   string
			base   map[string]any
			mutate func(map[string]any)
		}{
			{name: "five-step R2", base: currentDocument, mutate: func(value map[string]any) { value["riskLevel"] = "R2" }},
			{name: "four-step R3", base: historicalDocument, mutate: func(value map[string]any) { value["riskLevel"] = "R3" }},
			{name: "reordered", base: currentDocument, mutate: func(value map[string]any) {
				steps := value["steps"].([]any)
				steps[1], steps[2] = steps[2], steps[1]
			}},
			{name: "duplicated", base: currentDocument, mutate: func(value map[string]any) {
				steps := value["steps"].([]any)
				steps[2] = steps[1]
			}},
			{name: "inserted", base: currentDocument, mutate: func(value map[string]any) {
				steps := value["steps"].([]any)
				value["steps"] = append(steps, steps[len(steps)-1])
			}},
			{name: "unknown", base: currentDocument, mutate: func(value map[string]any) {
				value["steps"].([]any)[1].(map[string]any)["code"] = "UNKNOWN_GUEST_MUTATION"
			}},
		} {
			t.Run(test.name, func(t *testing.T) {
				candidate := cloneJSONDocument(t, test.base).(map[string]any)
				test.mutate(candidate)
				assertSchemaRejects(t, "plan.schema.json", candidate)
			})
		}
	})

	t.Run("recovery requires operation binding", func(t *testing.T) {
		candidate := representativePlan()
		candidate.Action = upmplan.ActionNodeAddRecovery
		candidate.RiskLevel = "R2"
		candidate.Basis.InventoryDigest = digest
		candidate.Target = upmplan.Target{Kind: "Node", Name: "k8s-4"}
		candidate.ApprovalScope = candidate.Action + ":" + candidate.Target.Name
		candidate.AcceptanceRefs = []string{"AC-M1-ENV-001"}
		candidate.Steps = []upmplan.Step{{ID: "environment-01", Code: "FIXED_STEP", Resource: "k8s-4", Postconditions: []string{"fixed postcondition"}, AcceptanceRefs: []string{"AC-M1-ENV-001"}}}
		if err := validateSchemaDocument(t, "plan.schema.json", asJSONDocument(t, candidate)); err == nil {
			t.Fatal("plan schema accepted recovery without recoveryOfOperationId")
		}
	})

	t.Run("ordinary plan rejects operation binding", func(t *testing.T) {
		candidate := representativePlan()
		candidate.RecoveryOfOperationID = "operation-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		if err := validateSchemaDocument(t, "plan.schema.json", asJSONDocument(t, candidate)); err == nil {
			t.Fatal("plan schema accepted recoveryOfOperationId for a non-recovery action")
		}
	})
}

func TestPhase2bReadinessArtifactsConformToSchemas(t *testing.T) {
	candidate := validRepresentativePlan(t)
	now := time.Date(2026, 7, 17, 0, 10, 0, 0, time.UTC)
	current := upmreadiness.CurrentState{
		EnvironmentID:       candidate.EnvironmentID,
		ConfigDigest:        candidate.Basis.ConfigDigest,
		ConfigStatus:        upmreadiness.CurrentStateValid,
		ManagedStateDigest:  candidate.Basis.ManagedStateDigest,
		ManagedStateStatus:  upmreadiness.CurrentStateValid,
		ObservedStateDigest: candidate.Basis.ObservedStateDigest,
		ObservedStateStatus: upmreadiness.CurrentStateValid,
		ObservedStateSafe:   true,
	}

	inspection, err := upmreadiness.BuildInspection(candidate, now)
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "plan-inspection.schema.json", inspection)
	validateDocument(t, "plan-validation.schema.json", upmreadiness.BuildValidation(upmreadiness.ValidationInput{
		Plan: candidate, Now: now, Current: current,
	}))
	historical, err := upmplan.NewNodeAdd(upmplan.EnvironmentMutationInput{
		EnvironmentID: candidate.EnvironmentID, ConfigDigest: candidate.Basis.ConfigDigest,
		ManagedStateDigest: candidate.Basis.ManagedStateDigest, ObservedStateDigest: candidate.Basis.ObservedStateDigest,
		InventoryDigest: candidate.Basis.ConfigDigest, NodeCount: 3, Prefix: "k8s", Now: time.Date(2026, 7, 17, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	historical.Steps = []upmplan.Step{historical.Steps[0], historical.Steps[2], historical.Steps[3], historical.Steps[4]}
	historical.RiskLevel = "R2"
	for index, id := range []string{"node.add-01", "node.add-02", "node.add-03", "node.add-04"} {
		historical.Steps[index].ID = id
	}
	historical.PlanDigest, err = historical.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	historical.PlanID, err = historical.ExpectedID()
	if err != nil {
		t.Fatal(err)
	}
	historicalValidation := upmreadiness.BuildValidation(upmreadiness.ValidationInput{Plan: historical, Now: now, Current: current})
	if historicalValidation.ArtifactStatus != upmreadiness.StateValid || !reflect.DeepEqual(historicalValidation.Blockers, []string{upmreadiness.CodePlanContractStale}) {
		t.Fatalf("historical validation = %#v", historicalValidation)
	}
	validateDocument(t, "plan-validation.schema.json", historicalValidation)
	validateDocument(t, "preflight-result.schema.json", upmreadiness.BuildPreflight(upmreadiness.PreflightInput{
		Plan: candidate, Now: now, Current: current,
	}))
}

func TestPhase2b2aApprovalArtifactsConformToSchemas(t *testing.T) {
	candidate := validRepresentativePlan(t)
	approvedAt := time.Date(2026, 7, 17, 0, 10, 0, 0, time.UTC)
	value, err := approval.New(candidate, approval.Actor{
		Subject: "os-user:501", UID: "501", Username: "operator", Hostname: "control-host",
	}, approval.Presence{
		Terminal: "/dev/tty", ChallengeDigest: "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
	}, "reviewed immutable plan impact", "req-contract", "0.1.0-test", approvedAt)
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "approval.schema.json", value)
	autoValue, err := approval.NewTestAuto(candidate, approval.Actor{
		Subject: "os-user:501", UID: "501", Username: "runner", Hostname: "test-runner",
	}, approval.Presence{
		Terminal: "test-automation", ChallengeDigest: "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
	}, "authorized automated test approval", "req-auto-contract", "0.1.0-test", approvedAt)
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "approval.schema.json", autoValue)

	revokedAt := approvedAt.Add(time.Minute)
	revocation, err := admission.NewApprovalRevocation(value, candidate, approval.Actor{
		Subject: "os-user:501", UID: "501", Username: "operator", Hostname: "control-host",
	}, approval.Presence{
		Terminal:        "/dev/tty",
		ChallengeDigest: "sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
	}, "approval no longer intended", revokedAt)
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "approval-revocation.schema.json", revocation)
	validateDocument(t, "admission.schema.json", revocation)

	claimedAt := approvedAt.Add(2 * time.Minute)
	claim, err := admission.NewPlanClaim(candidate, value, admission.ActorObservation{
		Subject: "upmctl-apply", UID: "501", Username: "operator", Hostname: "control-host",
		Source: "application-service", AuthMethod: "internal-admission",
	}, admission.AdmissionBasis{
		PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved,
		EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch,
		CheckedAt: approvedAt.Add(90 * time.Second).Format(time.RFC3339Nano),
	}, &admission.LockFencing{LockID: "lock-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Token: 1}, claimedAt)
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "plan-claim.schema.json", claim)
	validateDocument(t, "admission.schema.json", claim)

	inspection := app.ApprovalInspection{
		APIVersion: approval.APIVersion, Kind: "ApprovalInspection",
		CheckedAt: approvedAt.Add(30 * time.Second).Format(time.RFC3339Nano),
		Approval:  value, Status: upmreadiness.ApprovalApproved, ExecutionAvailable: false,
	}
	validateDocument(t, "approval-status.schema.json", inspection)
	validateDocument(t, "approval-status.schema.json", struct {
		APIVersion         string                   `json:"apiVersion"`
		Kind               string                   `json:"kind"`
		CheckedAt          string                   `json:"checkedAt"`
		Items              []app.ApprovalInspection `json:"items"`
		ExecutionAvailable bool                     `json:"executionAvailable"`
	}{
		APIVersion: approval.APIVersion, Kind: "ApprovalInspectionList",
		CheckedAt: approvedAt.Add(30 * time.Second).Format(time.RFC3339Nano),
		Items:     []app.ApprovalInspection{inspection}, ExecutionAvailable: false,
	})
}

func TestPhase2b2b1OperationArtifactsConformToSchemas(t *testing.T) {
	value := representativeOperation(t)
	validateDocument(t, "operation.schema.json", value)

	entry, err := upmoperation.NewJournalEntry(value, 1, 1, nil, operationContractTime.Add(time.Second), upmoperation.ClaimRecorded{
		Type: upmoperation.PayloadClaimRecorded, ClaimID: value.ClaimBinding.ClaimID,
		ClaimDigest: value.ClaimBinding.ClaimDigest, ClaimedAt: value.ClaimBinding.ClaimedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation-journal-entry.schema.json", entry)
	recoveryFencing := upmoperation.Fencing{LockID: value.Fencing.LockID, Token: 2}
	ready, healthy := true, true
	libvirtUUID, nodeUID, internalIP := value.Target.LibvirtUUID, *value.Target.KubernetesNodeUID, value.Target.InternalIP
	recoveryEntry, err := upmoperation.NewJournalEntry(value, 2, 2, &entry.EntryDigest, operationContractTime.Add(2*time.Second), upmoperation.ObservationRecorded{
		Type: upmoperation.PayloadObservation, Phase: "RECOVERY", ObservedAt: operationContractTime.Add(2 * time.Second).Format(time.RFC3339Nano), ObservedStateDigest: contractDigest("e"), ObservationComplete: true,
		Target: upmoperation.TargetObservation{Name: "k8s-3", Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready", NodeReady: &ready, CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, LibvirtUUID: &libvirtUUID, KubernetesNodeUID: &nodeUID, InternalIP: &internalIP}, RecoveryFencing: &recoveryFencing,
	})
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation-journal-entry.schema.json", recoveryEntry)
	missingRecoveryFencing := asJSONDocument(t, recoveryEntry).(map[string]any)
	delete(missingRecoveryFencing["payload"].(map[string]any), "recoveryFencing")
	assertSchemaRejects(t, "operation-journal-entry.schema.json", missingRecoveryFencing)

	publicationDigest := contractDigest("a")
	publicationEntry, err := upmoperation.NewJournalEntry(value, 1, 2, &entry.EntryDigest, operationContractTime.Add(2*time.Second), upmoperation.ObservationRecorded{
		Type: upmoperation.PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: operationContractTime.Add(2 * time.Second).Format(time.RFC3339Nano), ObservedStateDigest: contractDigest("e"), ObservationComplete: true,
		Target: upmoperation.TargetObservation{Name: "k8s-3", Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready", NodeReady: &ready, CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, LibvirtUUID: &libvirtUUID, KubernetesNodeUID: &nodeUID, InternalIP: &internalIP}, TopologyPublicationDigest: &publicationDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation-journal-entry.schema.json", publicationEntry)
	invalidPublicationDigest := asJSONDocument(t, publicationEntry).(map[string]any)
	invalidPublicationDigest["payload"].(map[string]any)["topologyPublicationDigest"] = "sha256:not-a-digest"
	assertSchemaRejects(t, "operation-journal-entry.schema.json", invalidPublicationDigest)
	wrongPublicationPhase := asJSONDocument(t, publicationEntry).(map[string]any)
	wrongPublicationPhase["payload"].(map[string]any)["phase"] = "PRE_EXECUTION"
	assertSchemaRejects(t, "operation-journal-entry.schema.json", wrongPublicationPhase)

	volumeGroup := "upmvg"
	baselineEntry, err := upmoperation.NewJournalEntry(value, 1, 3, &publicationEntry.EntryDigest, operationContractTime.Add(3*time.Second), upmoperation.ObservationRecorded{
		Type: upmoperation.PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: operationContractTime.Add(3 * time.Second).Format(time.RFC3339Nano), ObservedStateDigest: contractDigest("f"), ObservationComplete: true,
		Target: upmoperation.TargetObservation{
			Name: "k8s-3", Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready",
			NodeReady: &ready, LibvirtUUID: &libvirtUUID, KubernetesNodeUID: &nodeUID, InternalIP: &internalIP,
			GuestBaseline: &upmoperation.GuestBaselineObservation{
				Complete: true, ExpectedTimeZone: "Asia/Shanghai", TimeZone: "Asia/Shanghai", LocalRTC: "no", NTP: true, NTPSynchronized: true,
				ChronydActive: true, ChronydEnabled: true, SwapDisabled: true, FirewalldInactive: true,
				VolumeGroupRequired: true, ExpectedVolumeGroup: &volumeGroup, VolumeGroupReady: true, ObservedVolumeGroups: []string{volumeGroup}, Findings: []string{},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation-journal-entry.schema.json", baselineEntry)
	invalidBaseline := asJSONDocument(t, baselineEntry).(map[string]any)
	invalidBaseline["payload"].(map[string]any)["target"].(map[string]any)["guestBaseline"].(map[string]any)["localRTC"] = "yes"
	assertSchemaRejects(t, "operation-journal-entry.schema.json", invalidBaseline)

	// Cross-field relationships such as expectedTimeZone == timeZone cannot be
	// expressed portably by this JSON Schema version. Keep that limitation
	// explicit: the structural schema accepts the bounded shape, while the Go
	// semantic validator remains the authoritative rejection boundary.
	timeZoneMismatchDocument := cloneJSONDocument(t, asJSONDocument(t, baselineEntry)).(map[string]any)
	timeZoneMismatchDocument["payload"].(map[string]any)["target"].(map[string]any)["guestBaseline"].(map[string]any)["timeZone"] = "UTC"
	if err := validateSchemaDocument(t, "operation-journal-entry.schema.json", timeZoneMismatchDocument); err != nil {
		t.Fatalf("structural Schema unexpectedly rejected bounded dynamic mismatch: %v", err)
	}
	timeZoneMismatch := upmoperation.ObservationRecorded{
		Type: upmoperation.PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: operationContractTime.Add(3 * time.Second).Format(time.RFC3339Nano),
		ObservedStateDigest: contractDigest("f"), ObservationComplete: true,
		Target: upmoperation.TargetObservation{
			Name: "k8s-3", Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready",
			NodeReady: &ready, LibvirtUUID: &libvirtUUID, KubernetesNodeUID: &nodeUID, InternalIP: &internalIP,
			GuestBaseline: &upmoperation.GuestBaselineObservation{
				Complete: true, ExpectedTimeZone: "Asia/Shanghai", TimeZone: "UTC", LocalRTC: "no", NTP: true, NTPSynchronized: true,
				ChronydActive: true, ChronydEnabled: true, SwapDisabled: true, FirewalldInactive: true,
				VolumeGroupRequired: true, ExpectedVolumeGroup: &volumeGroup, VolumeGroupReady: true, ObservedVolumeGroups: []string{volumeGroup}, Findings: []string{},
			},
		},
	}
	if _, err := upmoperation.NewJournalEntry(value, 1, 30, &publicationEntry.EntryDigest, operationContractTime.Add(30*time.Second), timeZoneMismatch); err == nil {
		t.Fatal("Go semantic validator accepted Guest Baseline timezone mismatch")
	}

	storageEntry, err := upmoperation.NewJournalEntry(value, 1, 4, &baselineEntry.EntryDigest, operationContractTime.Add(4*time.Second), upmoperation.ObservationRecorded{
		Type: upmoperation.PayloadObservation, Phase: "STORAGE_PRECONDITION", ObservedAt: operationContractTime.Add(4 * time.Second).Format(time.RFC3339Nano),
		ObservedStateDigest: contractDigest("7"), ObservationComplete: true,
		Target: upmoperation.TargetObservation{
			Name: "k8s-3", Health: "RUNNING_DEGRADED", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "missing",
			NodeReady: &ready, LibvirtUUID: &libvirtUUID,
			StoragePrecondition: &upmoperation.StoragePreconditionObservation{
				Complete: true, ExpectedCount: 1, ExpectedSizeBytes: 214748364800, ExpectedVolumeGroup: "local_vg_dev",
				MatchedStableIDCount: 1, TargetVolumeGroupExists: false,
				Devices: []upmoperation.StorageDeviceObservation{{
					StableID: "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-0", Device: "/dev/sda", SizeBytes: 214748364800,
				}},
				Findings: []string{},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation-journal-entry.schema.json", storageEntry)
	storageDocument := asJSONDocument(t, storageEntry).(map[string]any)
	for _, test := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "storage evidence on another phase", mutate: func(value map[string]any) { value["payload"].(map[string]any)["phase"] = "POST_EXECUTION" }},
		{name: "complete observation with incomplete storage", mutate: func(value map[string]any) {
			value["payload"].(map[string]any)["target"].(map[string]any)["storagePrecondition"].(map[string]any)["complete"] = false
		}},
		{name: "complete storage with incomplete observation", mutate: func(value map[string]any) { value["payload"].(map[string]any)["observationComplete"] = false }},
		{name: "complete storage contains mounted device", mutate: func(value map[string]any) {
			value["payload"].(map[string]any)["target"].(map[string]any)["storagePrecondition"].(map[string]any)["devices"].([]any)[0].(map[string]any)["mounted"] = true
		}},
		{name: "complete storage contains signature", mutate: func(value map[string]any) {
			value["payload"].(map[string]any)["target"].(map[string]any)["storagePrecondition"].(map[string]any)["devices"].([]any)[0].(map[string]any)["hasSignature"] = true
		}},
		{name: "complete storage contains PV", mutate: func(value map[string]any) {
			value["payload"].(map[string]any)["target"].(map[string]any)["storagePrecondition"].(map[string]any)["devices"].([]any)[0].(map[string]any)["existingPV"] = true
		}},
		{name: "complete storage contains VG", mutate: func(value map[string]any) {
			value["payload"].(map[string]any)["target"].(map[string]any)["storagePrecondition"].(map[string]any)["devices"].([]any)[0].(map[string]any)["existingVG"] = "foreign_vg"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := cloneJSONDocument(t, storageDocument).(map[string]any)
			test.mutate(candidate)
			assertSchemaRejects(t, "operation-journal-entry.schema.json", candidate)
		})
	}

	// Complete storage evidence has a Schema-expressible count relationship.
	// Both the public Schema and the Go semantic validator must reject it.
	countMismatchDocument := cloneJSONDocument(t, storageDocument).(map[string]any)
	countMismatchDocument["payload"].(map[string]any)["target"].(map[string]any)["storagePrecondition"].(map[string]any)["matchedStableIdCount"] = float64(0)
	assertSchemaRejects(t, "operation-journal-entry.schema.json", countMismatchDocument)
	countMismatch := upmoperation.ObservationRecorded{
		Type: upmoperation.PayloadObservation, Phase: "STORAGE_PRECONDITION", ObservedAt: operationContractTime.Add(31 * time.Second).Format(time.RFC3339Nano),
		ObservedStateDigest: contractDigest("7"), ObservationComplete: true,
		Target: upmoperation.TargetObservation{
			Name: "k8s-3", Health: "RUNNING_DEGRADED", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "missing",
			NodeReady: &ready, LibvirtUUID: &libvirtUUID,
			StoragePrecondition: &upmoperation.StoragePreconditionObservation{
				Complete: true, ExpectedCount: 1, ExpectedSizeBytes: 214748364800, ExpectedVolumeGroup: "local_vg_dev",
				MatchedStableIDCount: 0, Devices: []upmoperation.StorageDeviceObservation{{StableID: "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-0", Device: "/dev/sda", SizeBytes: 214748364800}}, Findings: []string{},
			},
		},
	}
	if _, err := upmoperation.NewJournalEntry(value, 1, 31, &storageEntry.EntryDigest, operationContractTime.Add(31*time.Second), countMismatch); err == nil {
		t.Fatal("Go semantic validator accepted complete storage count mismatch")
	}

	// Device size equality is another dynamic relationship documented as a Go
	// semantic rule: its bounded shape passes Schema, but Go must reject it.
	sizeMismatchDocument := cloneJSONDocument(t, storageDocument).(map[string]any)
	sizeMismatchDocument["payload"].(map[string]any)["target"].(map[string]any)["storagePrecondition"].(map[string]any)["devices"].([]any)[0].(map[string]any)["sizeBytes"] = float64(1073741824)
	if err := validateSchemaDocument(t, "operation-journal-entry.schema.json", sizeMismatchDocument); err != nil {
		t.Fatalf("structural Schema unexpectedly rejected bounded size mismatch: %v", err)
	}
	sizeMismatch := countMismatch
	sizeMismatch.Target.StoragePrecondition.MatchedStableIDCount = 1
	sizeMismatch.Target.StoragePrecondition.Devices[0].SizeBytes = 1073741824
	if _, err := upmoperation.NewJournalEntry(value, 1, 32, &storageEntry.EntryDigest, operationContractTime.Add(32*time.Second), sizeMismatch); err == nil {
		t.Fatal("Go semantic validator accepted storage device size mismatch")
	}

	inspection, err := upmoperation.BuildInspection(value, nil, operationContractTime.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation-inspection.schema.json", inspection)
	validateDocument(t, "apply-result.schema.json", map[string]any{
		"apiVersion": upmoperation.APIVersion, "kind": "ApplyResult", "requestId": "req-contract-apply",
		"requestedAt": operationContractTime.Add(2 * time.Second).Format(time.RFC3339Nano),
		"disposition": "CREATED", "replayed": false, "operation": inspection,
	})
	cancelledAt := operationContractTime.Add(3 * time.Second)
	cancelledEntry, err := upmoperation.NewJournalEntry(value, 1, 1, nil, cancelledAt, upmoperation.OperationTerminal{Type: upmoperation.PayloadOperationTerminal, Status: "CANCELLED", SideEffectState: "NOT_STARTED", ReasonCode: "OPERATION_CANCELLED", Message: "cancelled before the side-effect boundary", CompletedAt: cancelledAt.Format(time.RFC3339Nano), Evidence: []string{"no step started"}})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := upmoperation.BuildInspection(value, []upmoperation.JournalEntry{cancelledEntry}, cancelledAt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "apply-result.schema.json", map[string]any{
		"apiVersion": upmoperation.APIVersion, "kind": "ApplyResult", "requestId": "req-contract-cancelled",
		"requestedAt": cancelledAt.Add(time.Second).Format(time.RFC3339Nano), "disposition": "REUSED_TERMINAL", "replayed": false, "operation": cancelled,
	})
}

func TestEnvironmentOperationArtifactsConformToSchemas(t *testing.T) {
	base := representativeOperation(t)
	digest := contractDigest("a")
	scope := "cluster.deploy:cluster"
	operationID, err := admission.DeriveOperationID(base.PlanBinding.PlanID, base.ApprovalBinding.ApprovalID, base.EnvironmentBinding.EnvironmentID, upmoperation.ActionClusterDeploy, scope)
	if err != nil {
		t.Fatal(err)
	}
	value, err := upmoperation.NewIntent(upmoperation.Operation{
		OperationID: operationID, CreatedAt: operationContractTime.Format(time.RFC3339Nano), RequestID: "req-environment-operation-contract", CLIVersion: "0.1.0-test",
		PlanBinding: base.PlanBinding, ApprovalBinding: base.ApprovalBinding, ClaimBinding: base.ClaimBinding, EnvironmentBinding: base.EnvironmentBinding,
		Action: upmoperation.ActionClusterDeploy, Scope: scope,
		Target: upmoperation.Target{Kind: "Cluster", Name: "cluster", Role: "cluster", VagrantMachine: "", LibvirtUUID: "", KubernetesNodeName: nil, KubernetesNodeUID: nil, InternalIP: "", InitialHealth: ""},
		Basis:  upmplan.Basis{ConfigDigest: digest, ManagedStateDigest: digest, ObservedStateDigest: digest, InventoryDigest: digest}, Baseline: base.Baseline,
		Fencing: base.Fencing,
		Executor: upmoperation.Executor{EnvironmentBinding: &upmoperation.EnvironmentExecutionBinding{
			VagrantExecutablePathDigest: digest, AnsibleExecutablePathDigest: digest, WorkspaceDigest: digest, RepositoryDigest: digest, EnvironmentPolicy: "CLEAN_ALLOWLIST_ENVIRONMENT_V1",
			ProvisionExecutionTimeoutSec: 3600, CommandExecutionTimeoutSec: 1800, PostconditionTimeoutSec: 600,
		}},
		Workflow: []upmoperation.WorkflowStep{
			{StepID: "environment-01", StepCode: upmoperation.StepCodeClusterProvision, CommandKind: upmoperation.CommandVagrantProvision, Resource: "cluster", RequiredReceipt: upmoperation.ReceiptCommand},
			{StepID: "environment-02", StepCode: upmoperation.StepCodeEnvironmentVerify, CommandKind: upmoperation.CommandEnvironmentVerify, Resource: "cluster", RequiredReceipt: upmoperation.ReceiptCommand},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation.schema.json", value)
	entry, err := upmoperation.NewJournalEntry(value, 1, 1, nil, operationContractTime.Add(time.Second), upmoperation.StepRunning{Type: upmoperation.PayloadStepRunning, StepID: "environment-02", StepCode: upmoperation.StepCodeEnvironmentVerify, StartedAt: operationContractTime.Add(time.Second).Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation-journal-entry.schema.json", entry)
}

func TestNodeAddOperationSchemaAcceptsOnlyExactRiskWorkflowPairs(t *testing.T) {
	current := representativeNodeAddOperation(t)
	validateDocument(t, "operation.schema.json", current)

	historical := current
	historical.RiskLevel = upmoperation.RiskR2
	historical.Workflow = []upmoperation.WorkflowStep{current.Workflow[0], current.Workflow[2], current.Workflow[3], current.Workflow[4]}
	for index := range historical.Workflow {
		historical.Workflow[index].StepID = fmt.Sprintf("environment-%02d", index+1)
	}
	historical.OperationDigest = ""
	var err error
	historical.OperationDigest, err = historical.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	validateDocument(t, "operation.schema.json", historical)

	currentDocument := asJSONDocument(t, current).(map[string]any)
	historicalDocument := asJSONDocument(t, historical).(map[string]any)
	for _, test := range []struct {
		name   string
		base   map[string]any
		mutate func(map[string]any)
	}{
		{name: "five-step R2", base: currentDocument, mutate: func(value map[string]any) { value["riskLevel"] = "R2" }},
		{name: "four-step R3", base: historicalDocument, mutate: func(value map[string]any) { value["riskLevel"] = "R3" }},
		{name: "reordered", base: currentDocument, mutate: func(value map[string]any) {
			workflow := value["workflow"].([]any)
			workflow[1], workflow[2] = workflow[2], workflow[1]
		}},
		{name: "duplicated", base: currentDocument, mutate: func(value map[string]any) {
			workflow := value["workflow"].([]any)
			workflow[2] = workflow[1]
		}},
		{name: "inserted", base: currentDocument, mutate: func(value map[string]any) {
			workflow := value["workflow"].([]any)
			value["workflow"] = append(workflow, workflow[len(workflow)-1])
		}},
		{name: "unknown", base: currentDocument, mutate: func(value map[string]any) {
			value["workflow"].([]any)[1].(map[string]any)["stepCode"] = "UNKNOWN_GUEST_MUTATION"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := cloneJSONDocument(t, test.base).(map[string]any)
			test.mutate(candidate)
			assertSchemaRejects(t, "operation.schema.json", candidate)
		})
	}
}

func TestPhase2b2b1SchemasRejectInvalidCombinations(t *testing.T) {
	t.Run("operation rejects unknown fields and malformed identities", func(t *testing.T) {
		for _, test := range []struct {
			name   string
			mutate func(map[string]any)
		}{
			{"unknown-field", func(value map[string]any) { value["command"] = "vagrant up k8s-3" }},
			{"operation-id-shape", func(value map[string]any) { value["operationId"] = "operation-not-a-hash" }},
			{"operation-digest-shape", func(value map[string]any) { value["operationDigest"] = "sha256:ABCDEF" }},
			{"executor-arguments", func(value map[string]any) {
				value["executor"].(map[string]any)["arguments"] = []any{"up", "k8s-3", "--no-provision", "--provider=libvirt"}
			}},
			{"baseline-incomplete", func(value map[string]any) { value["baseline"].(map[string]any)["sourcesComplete"] = false }},
			{"baseline-missing-machine-digest", func(value map[string]any) {
				delete(value["baseline"].(map[string]any)["vms"].([]any)[0].(map[string]any), "machineDigest")
			}},
		} {
			t.Run(test.name, func(t *testing.T) {
				value := asJSONDocument(t, representativeOperation(t)).(map[string]any)
				test.mutate(value)
				assertSchemaRejects(t, "operation.schema.json", value)
			})
		}
	})

	t.Run("journal rejects unknown fields hash shapes and sequence conditions", func(t *testing.T) {
		operation := representativeOperation(t)
		entry, err := upmoperation.NewJournalEntry(operation, 1, 1, nil, operationContractTime.Add(time.Second), upmoperation.ClaimRecorded{
			Type: upmoperation.PayloadClaimRecorded, ClaimID: operation.ClaimBinding.ClaimID,
			ClaimDigest: operation.ClaimBinding.ClaimDigest, ClaimedAt: operation.ClaimBinding.ClaimedAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			name   string
			mutate func(map[string]any)
		}{
			{"unknown-payload-field", func(value map[string]any) { value["payload"].(map[string]any)["argv"] = []any{"up"} }},
			{"entry-id-shape", func(value map[string]any) { value["entryId"] = "event-short" }},
			{"entry-digest-shape", func(value map[string]any) { value["entryDigest"] = "sha256:not-hex" }},
			{"first-entry-has-previous", func(value map[string]any) { value["previousEntryDigest"] = contractDigest("b") }},
			{"later-entry-misses-previous", func(value map[string]any) { value["sequence"] = float64(2) }},
		} {
			t.Run(test.name, func(t *testing.T) {
				value := asJSONDocument(t, entry).(map[string]any)
				test.mutate(value)
				assertSchemaRejects(t, "operation-journal-entry.schema.json", value)
			})
		}

		t.Run("EXITED requires an exit code", func(t *testing.T) {
			value := representativeCommandCompletedEntry(t)
			value["payload"].(map[string]any)["exitCode"] = nil
			assertSchemaRejects(t, "operation-journal-entry.schema.json", value)
		})
		t.Run("timeout forbids an exit code", func(t *testing.T) {
			value := representativeCommandCompletedEntry(t)
			payload := value["payload"].(map[string]any)
			payload["outcome"] = "TIMED_OUT"
			assertSchemaRejects(t, "operation-journal-entry.schema.json", value)
		})
		t.Run("failed command summary is typed and absent for success", func(t *testing.T) {
			failed := representativeCommandCompletedEntry(t)
			payload := failed["payload"].(map[string]any)
			payload["exitCode"] = float64(17)
			payload["failureSummary"] = map[string]any{
				"code": "COMMAND_EXIT_NONZERO", "message": "unable to connect to libvirt daemon",
			}
			validateDocument(t, "operation-journal-entry.schema.json", failed)

			success := representativeCommandCompletedEntry(t)
			success["payload"].(map[string]any)["failureSummary"] = map[string]any{
				"code": "COMMAND_EXIT_NONZERO", "message": "the fixed command exited with a non-zero status",
			}
			assertSchemaRejects(t, "operation-journal-entry.schema.json", success)
		})
	})

	t.Run("inspection enforces terminal and recovery conditions", func(t *testing.T) {
		created := representativeCreatedInspection(t)
		created["unknown"] = true
		assertSchemaRejects(t, "operation-inspection.schema.json", created)

		terminal := representativeTerminalInspection(t)
		delete(terminal, "terminal")
		assertSchemaRejects(t, "operation-inspection.schema.json", terminal)

		partial := representativeTerminalInspection(t)
		partial["status"] = "PARTIAL"
		partial["recovery"].(map[string]any)["resumeRequired"] = false
		assertSchemaRejects(t, "operation-inspection.schema.json", partial)

		createdReplay := representativeCreatedInspection(t)
		createdReplay["recovery"].(map[string]any)["ordinaryApplyAllowed"] = true
		assertSchemaRejects(t, "operation-inspection.schema.json", createdReplay)

		createdJournal := representativeCreatedInspection(t)
		createdJournal["journal"].(map[string]any)["entryCount"] = float64(1)
		assertSchemaRejects(t, "operation-inspection.schema.json", createdJournal)

		terminalJournal := representativeTerminalInspection(t)
		terminalJournal["journal"].(map[string]any)["lastSequence"] = float64(0)
		assertSchemaRejects(t, "operation-inspection.schema.json", terminalJournal)
	})

	t.Run("apply disposition constrains operation status", func(t *testing.T) {
		created := representativeCreatedInspection(t)
		value := map[string]any{
			"apiVersion": upmoperation.APIVersion, "kind": "ApplyResult", "requestId": "req-contract-apply",
			"requestedAt": operationContractTime.Format(time.RFC3339Nano), "disposition": "REUSED_TERMINAL",
			"replayed": false, "operation": created,
		}
		assertSchemaRejects(t, "apply-result.schema.json", value)

		valid := map[string]any{
			"apiVersion": upmoperation.APIVersion, "kind": "ApplyResult", "requestId": "req-contract-apply",
			"requestedAt": operationContractTime.Format(time.RFC3339Nano), "disposition": "CREATED",
			"replayed": false, "operation": representativeCreatedInspection(t), "unknown": true,
		}
		assertSchemaRejects(t, "apply-result.schema.json", valid)
	})
}

func TestPhase2b2b1ReadyAndClaimedSchemaConditions(t *testing.T) {
	candidate := validRepresentativePlan(t)
	now := time.Date(2026, 7, 17, 0, 10, 0, 0, time.UTC)
	current := upmreadiness.CurrentState{
		EnvironmentID: candidate.EnvironmentID, ConfigDigest: candidate.Basis.ConfigDigest,
		ConfigStatus: upmreadiness.CurrentStateValid, ManagedStateDigest: candidate.Basis.ManagedStateDigest,
		ManagedStateStatus: upmreadiness.CurrentStateValid, ObservedStateDigest: candidate.Basis.ObservedStateDigest,
		ObservedStateStatus: upmreadiness.CurrentStateValid, ObservedStateSafe: true,
	}
	ready := upmreadiness.BuildPreflight(upmreadiness.PreflightInput{
		Plan: candidate, Now: now, Current: current, ApprovalStatus: upmreadiness.ApprovalApproved,
		ExecutorAvailable: true, ConcurrencyAvailable: true, AdmissionStatus: "OPEN",
	})
	validateDocument(t, "preflight-result.schema.json", ready)
	for _, test := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"ready-execution-unavailable", func(value map[string]any) { value["executionAvailable"] = false }},
		{"ready-approval-claimed", func(value map[string]any) { value["approvalStatus"] = "CLAIMED" }},
		{"ready-operation-present", func(value map[string]any) { value["operationStatus"] = "RUNNING" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := asJSONDocument(t, ready).(map[string]any)
			test.mutate(value)
			assertSchemaRejects(t, "preflight-result.schema.json", value)
		})
	}

	approved, claim := representativeApprovalAndClaim(t, candidate, now)
	claimedInspection := app.ApprovalInspection{
		APIVersion: approval.APIVersion, Kind: "ApprovalInspection", CheckedAt: now.Add(time.Minute).Format(time.RFC3339Nano),
		Approval: approved, Status: upmreadiness.ApprovalClaimed, Claim: &claim, ExecutionAvailable: false,
	}
	validateDocument(t, "approval-status.schema.json", claimedInspection)
	for _, test := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"claimed-missing-claim", func(value map[string]any) { delete(value, "claim") }},
		{"claimed-execution-available", func(value map[string]any) { value["executionAvailable"] = true }},
		{"approved-carries-claim", func(value map[string]any) { value["status"] = "APPROVED" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := asJSONDocument(t, claimedInspection).(map[string]any)
			test.mutate(value)
			assertSchemaRejects(t, "approval-status.schema.json", value)
		})
	}

	claimed := upmreadiness.BuildPreflight(upmreadiness.PreflightInput{
		Plan: candidate, Now: now, Current: current, ApprovalStatus: upmreadiness.ApprovalClaimed,
		ExecutorAvailable: true, ConcurrencyAvailable: true, AdmissionStatus: "CLAIMED", OperationStatus: "RUNNING",
	})
	validateDocument(t, "preflight-result.schema.json", claimed)
	missingOperation := asJSONDocument(t, claimed).(map[string]any)
	delete(missingOperation, "operationStatus")
	assertSchemaRejects(t, "preflight-result.schema.json", missingOperation)

	claimedBlocked := asJSONDocument(t, claimed).(map[string]any)
	claimedBlocked["applyDecision"] = "BLOCKED"
	assertSchemaRejects(t, "preflight-result.schema.json", claimedBlocked)

	claimedOpen := asJSONDocument(t, claimed).(map[string]any)
	claimedOpen["admissionStatus"] = "OPEN"
	assertSchemaRejects(t, "preflight-result.schema.json", claimedOpen)

	orphan := upmreadiness.BuildPreflight(upmreadiness.PreflightInput{
		Plan: candidate, Now: now, Current: current, ApprovalStatus: upmreadiness.ApprovalApproved,
		ExecutorAvailable: true, ConcurrencyAvailable: true, AdmissionStatus: "OPEN", OperationStatus: "CREATED",
	})
	validateDocument(t, "preflight-result.schema.json", orphan)
}

func TestCodexSkillEnforcesPhase2b2b1HumanBoundary(t *testing.T) {
	root := repositoryRoot(t)
	skillPath := filepath.Join(root, "upmctl", "skills", "upmctl-environment", "SKILL.md")
	contents, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(contents)
	for _, required := range []string{
		"name: upmctl-environment",
		"capability-gated apply",
		"Never execute or automate either command",
		"Never execute or automate environment adoption",
		"upmctl environment adopt --environment-id ENV_ID --workspace PATH",
		"upmctl approval grant --plan-id PLAN_ID",
		"Do not simulate a TTY",
		"applyDecision=READY",
		"upmctl operation get OPERATION_ID",
		"Do not repeat Apply as recovery",
		"Never call `vagrant`, `virsh`, `ssh`, `kubectl`, `helm`, `ansible-playbook`",
	} {
		if !strings.Contains(text, required) {
			t.Fatalf("Skill is missing required Phase 2b2b1 guardrail %q", required)
		}
	}
	metadata, err := os.ReadFile(filepath.Join(root, "upmctl", "skills", "upmctl-environment", "agents", "openai.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(metadata, []byte("$upmctl-environment")) {
		t.Fatal("Skill UI metadata default prompt does not invoke $upmctl-environment")
	}
}

func TestValidatorEnforcesPhase2bSchemaComposition(t *testing.T) {
	t.Run("plan allOf if then", func(t *testing.T) {
		value := asJSONDocument(t, representativePlan())
		value.(map[string]any)["target"].(map[string]any)["kind"] = "Cluster"
		if err := validateSchemaDocument(t, "plan.schema.json", value); err == nil {
			t.Fatal("validator accepted a VM action with a Cluster target")
		}
	})

	t.Run("external ref", func(t *testing.T) {
		candidate := validRepresentativePlan(t)
		inspection, err := upmreadiness.BuildInspection(candidate, time.Date(2026, 7, 17, 0, 10, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		value := asJSONDocument(t, inspection)
		value.(map[string]any)["plan"].(map[string]any)["kind"] = "NotAPlan"
		if err := validateSchemaDocument(t, "plan-inspection.schema.json", value); err == nil {
			t.Fatal("validator accepted an embedded plan rejected by the external plan.schema.json ref")
		}
	})

	t.Run("local ref allOf and prefixItems", func(t *testing.T) {
		candidate := validRepresentativePlan(t)
		current := upmreadiness.CurrentState{
			EnvironmentID: candidate.EnvironmentID, ConfigDigest: candidate.Basis.ConfigDigest,
			ConfigStatus: upmreadiness.CurrentStateValid, ManagedStateDigest: candidate.Basis.ManagedStateDigest,
			ManagedStateStatus: upmreadiness.CurrentStateValid, ObservedStateDigest: candidate.Basis.ObservedStateDigest,
			ObservedStateStatus: upmreadiness.CurrentStateValid, ObservedStateSafe: true,
		}
		preflight := upmreadiness.BuildPreflight(upmreadiness.PreflightInput{
			Plan: candidate, Now: time.Date(2026, 7, 17, 0, 10, 0, 0, time.UTC), Current: current,
		})
		value := asJSONDocument(t, preflight)
		checks := value.(map[string]any)["checks"].([]any)
		checks[0].(map[string]any)["id"] = upmreadiness.CheckPlanTimeValid
		if err := validateSchemaDocument(t, "preflight-result.schema.json", value); err == nil {
			t.Fatal("validator accepted a check that violates the local-ref prefixItems contract")
		}
	})

	t.Run("items false", func(t *testing.T) {
		schema := map[string]any{
			"type":        "array",
			"prefixItems": []any{map[string]any{"const": "first"}},
			"items":       false,
		}
		if err := validate(schema, []any{"first", "extra"}, "$data"); err == nil {
			t.Fatal("validator accepted an array item forbidden by items:false")
		}
	})

	t.Run("oneOf", func(t *testing.T) {
		schema := map[string]any{
			"oneOf": []any{
				map[string]any{"type": "string"},
				map[string]any{"const": "duplicate-match"},
			},
		}
		if err := validate(schema, "duplicate-match", "$data"); err == nil {
			t.Fatal("validator accepted a value matching more than one oneOf branch")
		}
		if err := validate(schema, float64(1), "$data"); err == nil {
			t.Fatal("validator accepted a value matching no oneOf branch")
		}
	})

	t.Run("date-time format", func(t *testing.T) {
		if err := validate(map[string]any{"type": "string", "format": "date-time"}, "not-a-date", "$data"); err == nil {
			t.Fatal("validator accepted an invalid date-time")
		}
	})
}

func TestPhase2PlanSchemaRejectsExecutableFields(t *testing.T) {
	encoded, err := json.Marshal(representativePlan())
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(encoded, &value); err != nil {
		t.Fatal(err)
	}
	steps := value["steps"].([]any)
	step := steps[0].(map[string]any)
	step["command"] = "vagrant up k8s-3"

	schema := loadJSON(t, filepath.Join(repositoryRoot(t), "upmctl", "specs", "v1", "schemas", "plan.schema.json"))
	encoded, err = json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatal(err)
	}
	if err := validate(schema, document, "$data"); err == nil {
		t.Fatal("plan schema accepted forbidden executable command field")
	}
}

func TestValidatorEnforcesMaximumBounds(t *testing.T) {
	t.Run("maxLength", func(t *testing.T) {
		err := validate(map[string]any{"type": "string", "maxLength": float64(3)}, "four", "$data")
		if err == nil {
			t.Fatal("validator accepted a string longer than maxLength")
		}
	})

	t.Run("maxItems", func(t *testing.T) {
		err := validate(map[string]any{"type": "array", "maxItems": float64(1)}, []any{"one", "two"}, "$data")
		if err == nil {
			t.Fatal("validator accepted an array longer than maxItems")
		}
	})
}

func representativePlan() upmplan.Plan {
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	return upmplan.Plan{
		APIVersion: upmplan.APIVersion, Kind: upmplan.Kind,
		PlanID: "plan-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", PlanDigest: digest,
		EnvironmentID: "env-test", Action: upmplan.ActionVMStart, Disposition: upmplan.DispositionActionRequired,
		CreatedAt: "2026-07-17T00:00:00Z", ExpiresAt: "2026-07-17T00:30:00Z", RiskLevel: "R1",
		Basis:             upmplan.Basis{ConfigDigest: digest, ManagedStateDigest: digest, ObservedStateDigest: digest},
		Target:            upmplan.Target{Kind: "VirtualMachine", Name: "k8s-3"},
		AffectedResources: []string{"vm/k8s-3", "node/k8s-3"}, Preconditions: []string{"MANAGED_ENVIRONMENT_VALID", "TARGET_STOPPED"},
		Blockers: []string{}, RejectionConditions: []string{"TARGET_IDENTITY_INCONSISTENT"}, IrreversibleActions: []string{}, DataImpact: []string{},
		ExpectedDisruption: []string{"target node is unavailable while starting"}, ApprovalScope: "vm.start:k8s-3",
		AcceptanceRefs: []string{"AC-PLAN-001", "AC-PLAN-002"},
		Steps:          []upmplan.Step{{ID: "vm-start-01", Code: "VM_START_NO_PROVISION", Resource: "vm/k8s-3", Postconditions: []string{"libvirt domain is running"}, AcceptanceRefs: []string{"AC-PLAN-002"}}},
	}
}

func validRepresentativePlan(t *testing.T) upmplan.Plan {
	t.Helper()
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	observed := vm.List{
		Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"},
		Machines: []vm.Machine{
			{Name: "k8s-1", Index: 1, Expected: true, Managed: true, Health: "RUNNING_DEGRADED", LibvirtState: "running", Kubernetes: vm.Kubernetes{Present: true, Ready: true}, Sources: map[string]string{"vagrant": "observed", "libvirt": "observed"}},
			{Name: "k8s-3", Index: 3, Expected: true, Managed: true, Health: "STOPPED", LibvirtID: "33333333-3333-4333-8333-333333333333", LibvirtState: "shut off", Identity: vm.Identity{VagrantMachine: "k8s-3", DomainName: "fixture_k8s-3"}, Sources: map[string]string{"vagrant": "observed", "libvirt": "observed"}},
		},
	}
	candidate, err := upmplan.NewVMStart(upmplan.VMStartInput{EnvironmentID: "env-test", ConfigDigest: digest, ManagedStateDigest: digest, ObservedStateDigest: digest, Observed: observed, Node: "k8s-3", Now: time.Date(2026, 7, 17, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	return candidate
}

func representativeNodeAddPlan(t *testing.T) upmplan.Plan {
	t.Helper()
	digest := contractDigest("a")
	candidate, err := upmplan.NewNodeAdd(upmplan.EnvironmentMutationInput{
		EnvironmentID: "env-contract", ConfigDigest: digest, ManagedStateDigest: digest,
		ObservedStateDigest: digest, InventoryDigest: digest, NodeCount: 3, Prefix: "k8s",
		Now: operationContractTime,
	})
	if err != nil {
		t.Fatal(err)
	}
	return candidate
}

var operationContractTime = time.Date(2026, 7, 20, 4, 0, 0, 0, time.UTC)

func contractDigest(character string) string {
	return "sha256:" + strings.Repeat(character, 64)
}

func representativeOperation(t *testing.T) upmoperation.Operation {
	t.Helper()
	planID := "plan-" + strings.Repeat("1", 64)
	approvalID := "approval-" + strings.Repeat("2", 64)
	operationID, err := admission.DeriveOperationID(planID, approvalID, "env-contract", upmoperation.ActionVMStart, "vm.start:k8s-3")
	if err != nil {
		t.Fatal(err)
	}
	digest := contractDigest("a")
	nodeName, nodeUID, internalIP, cordoned := "k8s-3", "node-uid-3", "192.168.200.103", false
	value, err := upmoperation.NewIntent(upmoperation.Operation{
		OperationID: operationID, CreatedAt: operationContractTime.Format(time.RFC3339Nano),
		RequestID: "req-operation-contract", CLIVersion: "0.1.0-test",
		PlanBinding:     upmoperation.PlanBinding{PlanID: planID, PlanDigest: digest},
		ApprovalBinding: upmoperation.ApprovalBinding{ApprovalID: approvalID, ApprovalDigest: digest},
		ClaimBinding: upmoperation.ClaimBinding{
			ClaimID: "claim-" + strings.Repeat("3", 64), ClaimDigest: digest,
			ClaimedAt: operationContractTime.Add(time.Second).Format(time.RFC3339Nano),
		},
		EnvironmentBinding: upmoperation.EnvironmentBinding{
			EnvironmentID: "env-contract", WorkspaceDigest: digest, ManagedEnvironmentDigest: digest,
		},
		Scope: "vm.start:k8s-3",
		Target: upmoperation.Target{
			Name: "k8s-3", VagrantMachine: "k8s-3", LibvirtUUID: "11111111-2222-3333-4444-555555555555", KubernetesNodeName: &nodeName, KubernetesNodeUID: &nodeUID, InternalIP: "192.168.200.103",
		},
		Basis: upmplan.Basis{ConfigDigest: digest, ManagedStateDigest: digest, ObservedStateDigest: digest},
		Baseline: upmoperation.BaselineSnapshot{SourcesComplete: true, SourcesDigest: digest, EnvironmentFindingsDigest: digest, VMs: []upmoperation.BaselineVM{{
			Name: "k8s-3", LibvirtUUID: "11111111-2222-3333-4444-555555555555", Health: "STOPPED", VagrantState: "poweroff", LibvirtState: "shut off",
			KubernetesNodeName: &nodeName, KubernetesNodeUID: &nodeUID, InternalIP: &internalIP, Cordoned: &cordoned,
			DisksDigest: digest, MachineDigest: digest, VMStartStaticDigest: digest, VMLifecycleStaticDigest: digest,
		}}},
		Fencing: upmoperation.Fencing{LockID: "lock-" + strings.Repeat("4", 64), Token: 1},
		Executor: upmoperation.Executor{
			ExecutablePathDigest: digest, Arguments: []string{"up", "k8s-3", "--provider=libvirt", "--no-provision"},
			WorkingDirectoryDigest: digest, ExecutionTimeoutSeconds: 60, PostconditionTimeoutSeconds: 120,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func representativeNodeAddOperation(t *testing.T) upmoperation.Operation {
	t.Helper()
	planID := "plan-" + strings.Repeat("9", 64)
	approvalID := "approval-" + strings.Repeat("a", 64)
	scope := upmoperation.ActionNodeAdd + ":k8s-4"
	operationID, err := admission.DeriveOperationID(planID, approvalID, "env-contract", upmoperation.ActionNodeAdd, scope)
	if err != nil {
		t.Fatal(err)
	}
	digest := contractDigest("a")
	baseline := make([]upmoperation.BaselineVM, 0, 3)
	for index := 1; index <= 3; index++ {
		baseline = append(baseline, upmoperation.BaselineVM{
			Name: fmt.Sprintf("k8s-%d", index), LibvirtUUID: fmt.Sprintf("11111111-2222-4333-8444-%012d", index),
			Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running",
			DisksDigest: digest, MachineDigest: digest, VMStartStaticDigest: digest, VMLifecycleStaticDigest: digest,
		})
	}
	value, err := upmoperation.NewIntent(upmoperation.Operation{
		OperationID: operationID, CreatedAt: operationContractTime.Format(time.RFC3339Nano), RequestID: "req-node-add-contract", CLIVersion: "0.1.0-test",
		PlanBinding: upmoperation.PlanBinding{PlanID: planID, PlanDigest: digest}, ApprovalBinding: upmoperation.ApprovalBinding{ApprovalID: approvalID, ApprovalDigest: digest},
		ClaimBinding:       upmoperation.ClaimBinding{ClaimID: "claim-" + strings.Repeat("b", 64), ClaimDigest: digest, ClaimedAt: operationContractTime.Add(time.Second).Format(time.RFC3339Nano)},
		EnvironmentBinding: upmoperation.EnvironmentBinding{EnvironmentID: "env-contract", WorkspaceDigest: digest, ManagedEnvironmentDigest: digest},
		Action:             upmoperation.ActionNodeAdd, Scope: scope, Target: upmoperation.Target{Name: "k8s-4", VagrantMachine: "k8s-4"},
		Basis:    upmplan.Basis{ConfigDigest: digest, EnvironmentConfigDigest: digest, ManagedStateDigest: digest, ObservedStateDigest: digest, InventoryDigest: digest},
		Baseline: upmoperation.BaselineSnapshot{SourcesComplete: true, SourcesDigest: digest, EnvironmentFindingsDigest: digest, VMs: baseline},
		Fencing:  upmoperation.Fencing{LockID: "lock-" + strings.Repeat("c", 64), Token: 1},
		Executor: upmoperation.Executor{EnvironmentBinding: &upmoperation.EnvironmentExecutionBinding{
			VagrantExecutablePathDigest: digest, AnsibleExecutablePathDigest: digest, WorkspaceDigest: digest, RepositoryDigest: digest,
			EnvironmentPolicy: "CLEAN_ALLOWLIST_ENVIRONMENT_V1", ProvisionExecutionTimeoutSec: 3600, CommandExecutionTimeoutSec: 1800, PostconditionTimeoutSec: 600,
		}},
		Workflow: []upmoperation.WorkflowStep{
			{StepID: "environment-01", StepCode: upmoperation.StepCodeNodeAddVM, CommandKind: upmoperation.CommandVagrantStart, Resource: "k8s-4", RequiredReceipt: upmoperation.ReceiptCommand},
			{StepID: "environment-02", StepCode: upmoperation.StepCodeNodeAddGuestBaseline, CommandKind: upmoperation.CommandVagrantGuestBaseline, Resource: "k8s-4", RequiredReceipt: upmoperation.ReceiptCommand},
			{StepID: "environment-03", StepCode: upmoperation.StepCodeNodeAddFacts, CommandKind: upmoperation.CommandKubesprayFacts, Resource: "k8s-4", RequiredReceipt: upmoperation.ReceiptCommand},
			{StepID: "environment-04", StepCode: upmoperation.StepCodeNodeAddScale, CommandKind: upmoperation.CommandKubesprayScale, Resource: "k8s-4", RequiredReceipt: upmoperation.ReceiptCommand},
			{StepID: "environment-05", StepCode: upmoperation.StepCodeEnvironmentVerify, CommandKind: upmoperation.CommandEnvironmentVerify, Resource: "k8s-4", RequiredReceipt: upmoperation.ReceiptCommand},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func representativeCreatedInspection(t *testing.T) map[string]any {
	t.Helper()
	inspection, err := upmoperation.BuildInspection(representativeOperation(t), nil, operationContractTime.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return asJSONDocument(t, inspection).(map[string]any)
}

func representativeCommandCompletedEntry(t *testing.T) map[string]any {
	t.Helper()
	operation := representativeOperation(t)
	exitCode := 0
	previous := contractDigest("b")
	entry, err := upmoperation.NewJournalEntry(operation, 1, 3, &previous, operationContractTime.Add(3*time.Second), upmoperation.CommandCompleted{
		Type: upmoperation.PayloadCommandCompleted, StepID: "start-worker", Outcome: "EXITED", ExitCode: &exitCode,
		StdoutDigest: contractDigest("c"), StderrDigest: contractDigest("d"), FinishedAt: operationContractTime.Add(3 * time.Second).Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	return asJSONDocument(t, entry).(map[string]any)
}

func representativeTerminalInspection(t *testing.T) map[string]any {
	t.Helper()
	operation := representativeOperation(t)
	payloads := []upmoperation.JournalPayload{
		upmoperation.ClaimRecorded{Type: upmoperation.PayloadClaimRecorded, ClaimID: operation.ClaimBinding.ClaimID, ClaimDigest: operation.ClaimBinding.ClaimDigest, ClaimedAt: operation.ClaimBinding.ClaimedAt},
		upmoperation.StepRunning{Type: upmoperation.PayloadStepRunning, StepID: "start-worker", StepCode: upmoperation.StepCodeVMStartNoProvision, StartedAt: operationContractTime.Add(2 * time.Second).Format(time.RFC3339Nano)},
	}
	exitCode := 0
	ready, healthy := true, true
	libvirtUUID, nodeUID, internalIP := operation.Target.LibvirtUUID, *operation.Target.KubernetesNodeUID, operation.Target.InternalIP
	payloads = append(payloads,
		upmoperation.CommandCompleted{Type: upmoperation.PayloadCommandCompleted, StepID: "start-worker", Outcome: "EXITED", ExitCode: &exitCode, StdoutDigest: contractDigest("c"), StderrDigest: contractDigest("d"), FinishedAt: operationContractTime.Add(3 * time.Second).Format(time.RFC3339Nano)},
		upmoperation.ObservationRecorded{Type: upmoperation.PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: operationContractTime.Add(4 * time.Second).Format(time.RFC3339Nano), ObservedStateDigest: contractDigest("e"), ObservationComplete: true, Target: upmoperation.TargetObservation{Name: "k8s-3", Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready", NodeReady: &ready, CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, LibvirtUUID: &libvirtUUID, KubernetesNodeUID: &nodeUID, InternalIP: &internalIP}},
		upmoperation.OperationTerminal{Type: upmoperation.PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_START_SUCCEEDED", Message: "worker is healthy", CompletedAt: operationContractTime.Add(5 * time.Second).Format(time.RFC3339Nano), Evidence: []string{"target:k8s-3"}},
	)
	entries := make([]upmoperation.JournalEntry, 0, len(payloads))
	var previous *string
	for index, payload := range payloads {
		entry, err := upmoperation.NewJournalEntry(operation, 1, index+1, previous, operationContractTime.Add(time.Duration(index+1)*time.Second), payload)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
		head := entry.EntryDigest
		previous = &head
	}
	inspection, err := upmoperation.BuildInspection(operation, entries, operationContractTime.Add(6*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return asJSONDocument(t, inspection).(map[string]any)
}

func representativeApprovalAndClaim(t *testing.T, candidate upmplan.Plan, approvedAt time.Time) (approval.Approval, admission.PlanClaim) {
	t.Helper()
	approved, err := approval.New(candidate, approval.Actor{
		Subject: "os-user:501", UID: "501", Username: "operator", Hostname: "control-host",
	}, approval.Presence{
		Terminal: "/dev/tty", ChallengeDigest: contractDigest("e"),
	}, "reviewed immutable plan impact", "req-claimed-contract", "0.1.0-test", approvedAt)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := admission.NewPlanClaim(candidate, approved, admission.ActorObservation{
		Subject: "upmctl-apply", UID: "501", Username: "operator", Hostname: "control-host",
		Source: "application-service", AuthMethod: "internal-admission",
	}, admission.AdmissionBasis{
		PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved,
		EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch,
		CheckedAt: approvedAt.Add(30 * time.Second).Format(time.RFC3339Nano),
	}, &admission.LockFencing{LockID: "lock-" + strings.Repeat("f", 64), Token: 7}, approvedAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return approved, claim
}

func assertSchemaRejects(t *testing.T, schemaName string, document any) {
	t.Helper()
	if err := validateSchemaDocument(t, schemaName, document); err == nil {
		t.Fatalf("%s accepted an invalid document: %#v", schemaName, document)
	}
}

func asJSONDocument(t *testing.T, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

func cloneJSONDocument(t *testing.T, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var cloned any
	if err := json.Unmarshal(encoded, &cloned); err != nil {
		t.Fatal(err)
	}
	return cloned
}

func validateSchemaDocument(t *testing.T, schemaName string, document any) error {
	t.Helper()
	schemaPath := filepath.Join(repositoryRoot(t), "upmctl", "specs", "v1", "schemas", schemaName)
	schema := loadJSON(t, schemaPath)
	return newSchemaValidator(filepath.Dir(schemaPath), schema).validate(schema, schema, document, "$data")
}

func validateDocument(t *testing.T, schemaName string, value any) {
	t.Helper()
	schemaPath := filepath.Join(repositoryRoot(t), "upmctl", "specs", "v1", "schemas", schemaName)
	schema := loadJSON(t, schemaPath)
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatal(err)
	}
	validator := newSchemaValidator(filepath.Dir(schemaPath), schema)
	if err := validator.validate(schema, schema, document, "$data"); err != nil {
		t.Fatalf("%s: %v\nJSON: %s", schemaName, err, encoded)
	}
}

func loadJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(contents, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, current, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(current), "..", "..", ".."))
}

type schemaValidator struct {
	schemaDir string
	cache     map[string]map[string]any
}

func newSchemaValidator(schemaDir string, root map[string]any) *schemaValidator {
	validator := &schemaValidator{
		schemaDir: schemaDir,
		cache:     make(map[string]map[string]any),
	}
	if schemaDir != "" {
		validator.cache[filepath.Clean(schemaDir)] = root
	}
	return validator
}

func validate(schema map[string]any, value any, path string) error {
	validator := newSchemaValidator("", schema)
	return validator.validate(schema, schema, value, path)
}

func (validator *schemaValidator) validate(schema, root map[string]any, value any, path string) error {
	if reference, ok := schema["$ref"].(string); ok {
		resolved, resolvedRoot, err := validator.resolveReference(reference, root)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := validator.validateSchema(resolved, resolvedRoot, value, path); err != nil {
			return err
		}
	}

	if branches, ok := schema["allOf"].([]any); ok {
		for index, branch := range branches {
			if err := validator.validateSchema(branch, root, value, path); err != nil {
				return fmt.Errorf("%s allOf[%d]: %w", path, index, err)
			}
		}
	}
	if branches, ok := schema["oneOf"].([]any); ok {
		matches := 0
		var lastErr error
		for _, branch := range branches {
			if err := validator.validateSchema(branch, root, value, path); err == nil {
				matches++
			} else {
				lastErr = err
			}
		}
		if matches != 1 {
			return fmt.Errorf("%s must match exactly one oneOf branch (matched %d; last error: %v)", path, matches, lastErr)
		}
	}
	if condition, ok := schema["if"]; ok {
		if validator.validateSchema(condition, root, value, path) == nil {
			if thenSchema, exists := schema["then"]; exists {
				if err := validator.validateSchema(thenSchema, root, value, path); err != nil {
					return fmt.Errorf("%s then: %w", path, err)
				}
			}
		} else if elseSchema, exists := schema["else"]; exists {
			if err := validator.validateSchema(elseSchema, root, value, path); err != nil {
				return fmt.Errorf("%s else: %w", path, err)
			}
		}
	}

	if constant, ok := schema["const"]; ok && !reflect.DeepEqual(constant, value) {
		return fmt.Errorf("%s does not equal const %v", path, constant)
	}
	if values, ok := schema["enum"].([]any); ok {
		matched := false
		for _, candidate := range values {
			if reflect.DeepEqual(candidate, value) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s value %v is not in enum", path, value)
		}
	}
	if typeName, ok := schema["type"].(string); ok && !matchesType(typeName, value) {
		return fmt.Errorf("%s must be %s", path, typeName)
	}

	if object, ok := value.(map[string]any); ok {
		properties, _ := schema["properties"].(map[string]any)
		if required, ok := schema["required"].([]any); ok {
			for _, item := range required {
				name, ok := item.(string)
				if !ok {
					return fmt.Errorf("%s has non-string required property name", path)
				}
				if _, exists := object[name]; !exists {
					return fmt.Errorf("%s.%s is required", path, name)
				}
			}
		}
		for name, child := range object {
			if childSchema, exists := properties[name]; exists {
				if err := validator.validateSchema(childSchema, root, child, path+"."+name); err != nil {
					return err
				}
				continue
			}
			if additional, exists := schema["additionalProperties"]; exists {
				switch additional := additional.(type) {
				case bool:
					if !additional {
						return fmt.Errorf("%s.%s is not allowed", path, name)
					}
				default:
					if err := validator.validateSchema(additional, root, child, path+"."+name); err != nil {
						return err
					}
				}
			}
		}
	}

	if array, ok := value.([]any); ok {
		if minimum, ok := schema["minItems"].(float64); ok && len(array) < int(minimum) {
			return fmt.Errorf("%s has too few items", path)
		}
		if maximum, ok := schema["maxItems"].(float64); ok && len(array) > int(maximum) {
			return fmt.Errorf("%s has too many items", path)
		}

		prefixLength := 0
		if prefix, ok := schema["prefixItems"].([]any); ok {
			prefixLength = len(prefix)
			limit := len(array)
			if limit > prefixLength {
				limit = prefixLength
			}
			for index := 0; index < limit; index++ {
				if err := validator.validateSchema(prefix[index], root, array[index], fmt.Sprintf("%s[%d]", path, index)); err != nil {
					return err
				}
			}
		}
		if itemSchema, exists := schema["items"]; exists {
			start := 0
			if _, hasPrefix := schema["prefixItems"]; hasPrefix {
				start = prefixLength
			}
			if allowed, ok := itemSchema.(bool); ok && !allowed && len(array) > start {
				return fmt.Errorf("%s[%d] is not allowed", path, start)
			}
			if _, ok := itemSchema.(bool); !ok {
				for index := start; index < len(array); index++ {
					if err := validator.validateSchema(itemSchema, root, array[index], fmt.Sprintf("%s[%d]", path, index)); err != nil {
						return err
					}
				}
			}
		}
	}

	if text, ok := value.(string); ok {
		length := utf8.RuneCountInString(text)
		if minimum, ok := schema["minLength"].(float64); ok && length < int(minimum) {
			return fmt.Errorf("%s is too short", path)
		}
		if maximum, ok := schema["maxLength"].(float64); ok && length > int(maximum) {
			return fmt.Errorf("%s is too long", path)
		}
		if pattern, ok := schema["pattern"].(string); ok {
			compiled, err := regexp.Compile(pattern)
			if err != nil {
				return fmt.Errorf("%s has invalid schema pattern %q: %w", path, pattern, err)
			}
			if !compiled.MatchString(text) {
				return fmt.Errorf("%s does not match %s", path, pattern)
			}
		}
		if format, ok := schema["format"].(string); ok && format == "date-time" {
			if _, err := time.Parse(time.RFC3339Nano, text); err != nil {
				return fmt.Errorf("%s is not a valid date-time: %w", path, err)
			}
		}
	}

	if number, ok := value.(float64); ok {
		if minimum, ok := schema["minimum"].(float64); ok && number < minimum {
			return fmt.Errorf("%s is below minimum", path)
		}
		if maximum, ok := schema["maximum"].(float64); ok && number > maximum {
			return fmt.Errorf("%s is above maximum", path)
		}
	}
	return nil
}

func (validator *schemaValidator) validateSchema(schema any, root map[string]any, value any, path string) error {
	switch schema := schema.(type) {
	case bool:
		if !schema {
			return fmt.Errorf("%s is rejected by false schema", path)
		}
		return nil
	case map[string]any:
		return validator.validate(schema, root, value, path)
	default:
		return fmt.Errorf("%s has invalid schema node %T", path, schema)
	}
}

func (validator *schemaValidator) resolveReference(reference string, root map[string]any) (any, map[string]any, error) {
	filePart, fragment, hasFragment := strings.Cut(reference, "#")
	resolvedRoot := root
	if filePart != "" {
		if validator.schemaDir == "" || filepath.IsAbs(filePart) || filepath.Base(filePart) != filePart {
			return nil, nil, fmt.Errorf("unsupported schema reference %q", reference)
		}
		path := filepath.Join(validator.schemaDir, filePart)
		var ok bool
		resolvedRoot, ok = validator.cache[path]
		if !ok {
			contents, err := os.ReadFile(path)
			if err != nil {
				return nil, nil, fmt.Errorf("read schema reference %q: %w", reference, err)
			}
			if err := json.Unmarshal(contents, &resolvedRoot); err != nil {
				return nil, nil, fmt.Errorf("decode schema reference %q: %w", reference, err)
			}
			validator.cache[path] = resolvedRoot
		}
	}
	if !hasFragment || fragment == "" {
		return resolvedRoot, resolvedRoot, nil
	}
	if !strings.HasPrefix(fragment, "/") {
		return nil, nil, fmt.Errorf("unsupported schema fragment #%s", fragment)
	}
	var current any = resolvedRoot
	for _, token := range strings.Split(strings.TrimPrefix(fragment, "/"), "/") {
		token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		object, ok := current.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("schema reference %q traverses non-object", reference)
		}
		current, ok = object[token]
		if !ok {
			return nil, nil, fmt.Errorf("schema reference %q does not exist", reference)
		}
	}
	return current, resolvedRoot, nil
}

func matchesType(typeName string, value any) bool {
	switch typeName {
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "integer":
		number, ok := value.(float64)
		return ok && number == float64(int64(number))
	case "number":
		_, ok := value.(float64)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	default:
		return false
	}
}
