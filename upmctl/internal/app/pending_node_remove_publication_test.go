package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/managedenv"
	"github.com/upmio/kubespray-upm/upmctl/internal/noderecovery"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// TestApplyPlanResumesPendingNodeRemovePublicationFromUntrustedWorkspace
// exercises the public Apply entry point rather than the lower publication
// primitive. The fixture is the precise crash boundary after Vagrant destroy:
// inventory and config.rb have been reduced, while the typed config and
// Managed State are still at the old four-node image. That makes context
// discovery intentionally INVALID until the exact immutable publication is
// rolled forward.
func TestApplyPlanResumesPendingNodeRemovePublicationFromUntrustedWorkspace(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)

	before, err := upmcontext.Discover(fixture.workspace, fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if before.Trust != upmcontext.TrustInvalid || before.Managed {
		t.Fatalf("crash boundary trust = %#v, want invalid unmanaged view", before)
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-pending-node-remove-resume", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Operation.OperationID != fixture.operationID || result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "environment-04" {
		t.Fatalf("resumed operation = %#v", result.Operation)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("pending publication replayed an external mutation: %#v", fixture.runner.calls)
	}

	after, err := upmcontext.Discover(fixture.workspace, fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if after.Trust != upmcontext.TrustManagedValid || !after.Managed || after.EnvironmentID != fixture.plan.EnvironmentID {
		t.Fatalf("resumed workspace context = %#v", after)
	}
	state, err := fixture.stateStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, found := state.Machines[fixture.plan.Target.Name]; found || len(state.Machines) != 3 {
		t.Fatalf("resumed Managed State = %#v", state)
	}
	config := upmconfig.ParseFile(filepath.Join(fixture.workspace, "vagrant", "config.rb"))
	if !config.Safe || !config.Valid || !config.Complete || config.Config.NodeCount != 3 {
		t.Fatalf("resumed config.rb = %#v", config)
	}
	inventoryResult, err := inventory.Load(fixture.workspace, lifecycleExpectedNodeNames(config.Config))
	if err != nil || inventoryContainsNode(inventoryResult, fixture.plan.Target.Name) {
		t.Fatalf("resumed generated inventory = %#v, %v", inventoryResult, err)
	}

	claimArtifact, err := admission.NewStore(fixture.workspace).Read(fixture.plan.PlanID)
	if err != nil || claimArtifact.Claim == nil || !reflect.DeepEqual(*claimArtifact.Claim, fixture.claim) {
		t.Fatalf("resume changed or replaced the original Claim: %#v, %v", claimArtifact, err)
	}
	inspection, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	claimEvents := 0
	for _, entry := range inspection.Journal.Entries {
		if _, ok := entry.Payload.(operation.ClaimRecorded); ok {
			claimEvents++
		}
	}
	if claimEvents != 1 {
		t.Fatalf("resume created a second Claim journal event: %d", claimEvents)
	}
	publicationEvidence := ""
	for _, entry := range inspection.Journal.Entries {
		if observed, ok := entry.Payload.(operation.ObservationRecorded); ok && observed.Phase == "POST_EXECUTION" && observed.TopologyPublicationDigest != nil {
			publicationEvidence = *observed.TopologyPublicationDigest
		}
	}
	if publicationEvidence == "" {
		t.Fatalf("resumed journal omitted the topology publication evidence: %#v", inspection.Journal.Entries)
	}
}

// A process can crash after the immutable publication manifest is durable but
// before active.json is created.  All four canonical artifacts are still at
// their before images, so Context discovery remains MANAGED_VALID.  Repeating
// the same already-claimed Apply must recognize PREPARED and roll it forward;
// it must not mistake the valid pre-publication context for unrelated drift.
func TestApplyPlanContinuesPreparedNodeRemovePublicationFromManagedWorkspace(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	configPath := filepath.Join(fixture.workspace, "vagrant", "config.rb")
	reduced, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	before := []byte(strings.Replace(string(reduced), "$num_instances = 3", "$num_instances = 4", 1))
	if string(before) == string(reduced) {
		t.Fatal("fixture config did not contain the reduced node count")
	}
	if err := os.WriteFile(configPath, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.workspace, "inventory", "sample", "vagrant_ansible_inventory"), environmentInventory(4), 0o600); err != nil {
		t.Fatal(err)
	}
	activePath := filepath.Join(fixture.workspace, ".upmctl", "publications", "active.json")
	if err := os.Remove(activePath); err != nil {
		t.Fatal(err)
	}

	beforeContext, err := upmcontext.Discover(fixture.workspace, fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if !beforeContext.Managed || beforeContext.Trust != upmcontext.TrustManagedValid || beforeContext.EnvironmentID != fixture.plan.EnvironmentID {
		t.Fatalf("PREPARED context = %#v, want exact managed-valid before image", beforeContext)
	}
	status, found, err := noderecovery.NewPublicationStore(fixture.workspace).InspectNodeRemove(
		fixture.transactionID, fixture.operationID, fixture.plan.EnvironmentID, fixture.plan.Target.Name,
		noderecovery.Fencing{LockID: fixture.claim.LockFencing.LockID, Token: fixture.claim.LockFencing.Token},
	)
	if err != nil || !found || status.State != noderecovery.PublicationPrepared {
		t.Fatalf("PREPARED publication status = %#v, found=%t, err=%v", status, found, err)
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-node-remove-prepared-resume", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.Operation.OperationID != fixture.operationID {
		t.Fatalf("PREPARED continuation result = %#v", result)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("PREPARED continuation replayed external mutation: %#v", fixture.runner.calls)
	}
}

// A real Vagrant destroy can leave the target UUID in the old Managed State
// until the four-file publication commits. Fresh source observations are
// nevertheless conclusive: Vagrant reports not_created, libvirt inventory
// reports the domain absent, and Kubernetes reports the Node absent. The
// public continuation must consume those independent absence witnesses rather
// than rejecting the aggregate INCONSISTENT/unknown projection caused solely
// by the stale pre-publication UUID.
func TestApplyPlanContinuesPreparedNodeRemovePublicationWithStaleManagedUUID(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	preparePendingNodeRemoveAllBeforeForTest(t, fixture)

	fixture.service.observe = func(_ context.Context, deployment upmcontext.Deployment, _ upmconfig.Config) (vm.List, error) {
		if _, stale := deployment.MachineIDs[fixture.plan.Target.Name]; !stale {
			return environmentHealthyList(fixture.workspace, 3), nil
		}
		return staleManagedUUIDAbsentObservationForTest(t, fixture), nil
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-node-remove-prepared-stale-uuid", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.Operation.OperationID != fixture.operationID {
		t.Fatalf("PREPARED stale-UUID continuation result = %#v", result)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("PREPARED stale-UUID continuation replayed external mutation: %#v", fixture.runner.calls)
	}
}

func TestApplyPlanPreparedNodeRemoveWithStaleManagedUUIDRequiresObservedLibvirtAbsence(t *testing.T) {
	for _, test := range []struct {
		name             string
		libvirtSource    string
		inventoryWitness string
	}{
		{name: "libvirt source unavailable", libvirtSource: "unavailable", inventoryWitness: "absent"},
		{name: "target inventory absence unknown", libvirtSource: "observed", inventoryWitness: "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPendingNodeRemovePublicationFixture(t)
			preparePendingNodeRemoveAllBeforeForTest(t, fixture)
			fixture.service.postconditionTimeout = 0
			fixture.service.observe = func(_ context.Context, deployment upmcontext.Deployment, _ upmconfig.Config) (vm.List, error) {
				if _, stale := deployment.MachineIDs[fixture.plan.Target.Name]; !stale {
					return environmentHealthyList(fixture.workspace, 3), nil
				}
				observed := staleManagedUUIDAbsentObservationForTest(t, fixture)
				observed.Sources.Libvirt = test.libvirtSource
				target, _ := machineByName(&observed, fixture.plan.Target.Name)
				target.Sources["libvirtInventory"] = test.inventoryWitness
				return observed, nil
			}

			_, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
				ApplyRequest{RequestID: "req-node-remove-prepared-missing-libvirt-witness", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
			if appErr == nil || appErr.Code != "UPMCTL_RECOVERY_PUBLICATION_POSTCONDITION_FAILED" {
				t.Fatalf("ApplyPlan() error = %#v, want fail-closed publication postcondition", appErr)
			}
			if len(fixture.runner.calls) != 0 {
				t.Fatalf("rejected continuation replayed external mutation: %#v", fixture.runner.calls)
			}
			if status := pendingNodeRemovePublicationStatusForTest(t, fixture); status.State != noderecovery.PublicationPrepared || !status.AllBefore {
				t.Fatalf("rejected continuation changed publication: %#v", status)
			}
		})
	}
}

// Reconcile publishes inventory first. If the process crashes immediately
// after that replacement, the publication is mixed ACTIVE but Context remains
// MANAGED_VALID because config.rb, typed config, and Managed State still bind
// the before image. The manifest vector, not the coarse trust label, is the
// authority for this narrow continuation.
func TestApplyPlanContinuesInventoryOnlyActiveNodeRemovePublicationFromManagedWorkspace(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	configPath := filepath.Join(fixture.workspace, "vagrant", "config.rb")
	reduced, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	before := []byte(strings.Replace(string(reduced), "$num_instances = 3", "$num_instances = 4", 1))
	if string(before) == string(reduced) {
		t.Fatal("fixture config did not contain the reduced node count")
	}
	if err := os.WriteFile(configPath, before, 0o600); err != nil {
		t.Fatal(err)
	}

	beforeContext, err := upmcontext.Discover(fixture.workspace, fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if !beforeContext.Managed || beforeContext.Trust != upmcontext.TrustManagedValid || beforeContext.EnvironmentID != fixture.plan.EnvironmentID {
		t.Fatalf("inventory-only ACTIVE context = %#v, want managed-valid", beforeContext)
	}
	status, found, err := noderecovery.NewPublicationStore(fixture.workspace).InspectNodeRemove(
		fixture.transactionID, fixture.operationID, fixture.plan.EnvironmentID, fixture.plan.Target.Name,
		noderecovery.Fencing{LockID: fixture.claim.LockFencing.LockID, Token: fixture.claim.LockFencing.Token},
	)
	if err != nil || !found || status.State != noderecovery.PublicationActive || status.AllBefore || status.AllAfter {
		t.Fatalf("inventory-only ACTIVE status = %#v, found=%t, err=%v", status, found, err)
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-node-remove-inventory-active-resume", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.Operation.OperationID != fixture.operationID {
		t.Fatalf("inventory-only ACTIVE continuation result = %#v", result)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("inventory-only ACTIVE continuation replayed external mutation: %#v", fixture.runner.calls)
	}
}

// Reconcile replaces Managed State last. A process can therefore crash after
// all four canonical artifacts reached their after images but before the
// committed marker became durable. active.json still proves the exact local
// transaction. Repeating the same claimed Apply must finish that publication
// and continue the existing Operation without replaying an external mutation.
func TestApplyPlanContinuesActiveAllAfterNodeRemovePublication(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	preparePendingNodeRemoveActiveAllAfterForTest(t, fixture)

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-node-remove-active-all-after", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.Operation.OperationID != fixture.operationID {
		t.Fatalf("ACTIVE all-after continuation result = %#v", result)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("ACTIVE all-after continuation replayed external mutation: %#v", fixture.runner.calls)
	}
	committed := pendingNodeRemovePublicationStatusForTest(t, fixture)
	if committed.State != noderecovery.PublicationCommitted || !committed.AllAfter || !committed.Outcome.Committed {
		t.Fatalf("continued publication status = %#v, want COMMITTED/all-after", committed)
	}
}

// Once config.rb is at the reduced after image, a successful Vagrant status
// no longer lists the destroyed tail at all. The per-machine source is then
// "absent", not "observed" with a not_created state. Combined with observed
// libvirt inventory and Kubernetes API absence, that is the real
// ACTIVE/all-after three-source witness and must not require the old Vagrant
// declaration to reappear.
func TestApplyPlanContinuesActiveAllAfterWhenReducedVagrantConfigOmitsDestroyedTarget(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	preparePendingNodeRemoveActiveAllAfterForTest(t, fixture)
	fixture.service.postconditionTimeout = 0
	fixture.service.observe = func(_ context.Context, _ upmcontext.Deployment, _ upmconfig.Config) (vm.List, error) {
		return reducedConfigTargetAbsentObservationForTest(t, fixture), nil
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-node-remove-active-all-after-vagrant-absent", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.Operation.OperationID != fixture.operationID {
		t.Fatalf("ACTIVE all-after Vagrant-absent continuation result = %#v", result)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("ACTIVE all-after Vagrant-absent continuation replayed external mutation: %#v", fixture.runner.calls)
	}
}

// A successful Vagrant destroy and four-file roll-forward can become visible
// slightly before every read-only source converges on target absence. The
// continuation owns a bounded postcondition window and must use it instead of
// requiring an operator to repeat Apply after one transient observation.
func TestApplyPlanRetriesTransientActiveAllAfterNodeRemoveAbsenceObservation(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	preparePendingNodeRemoveActiveAllAfterForTest(t, fixture)
	fixture.service.postconditionTimeout = 100 * time.Millisecond
	fixture.service.postconditionInterval = time.Millisecond
	observations := 0
	fixture.service.observe = func(_ context.Context, deployment upmcontext.Deployment, _ upmconfig.Config) (vm.List, error) {
		observations++
		if observations == 1 {
			observed := staleManagedUUIDAbsentObservationForTest(t, fixture)
			observed.Sources.Libvirt = "unavailable"
			return observed, nil
		}
		return environmentHealthyList(fixture.workspace, 3), nil
	}

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-node-remove-active-all-after-transient", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.Operation.OperationID != fixture.operationID {
		t.Fatalf("ACTIVE all-after transient continuation result = %#v", result)
	}
	if observations < 2 {
		t.Fatalf("absence observations = %d, want a bounded retry after the transient witness", observations)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("ACTIVE all-after transient continuation replayed external mutation: %#v", fixture.runner.calls)
	}
}

func TestApplyPlanActiveAllAfterNodeRemoveAbsenceTimeoutFailsClosed(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	preparePendingNodeRemoveActiveAllAfterForTest(t, fixture)
	fixture.service.postconditionTimeout = 5 * time.Millisecond
	fixture.service.postconditionInterval = time.Millisecond
	observations := 0
	fixture.service.observe = func(_ context.Context, deployment upmcontext.Deployment, _ upmconfig.Config) (vm.List, error) {
		observations++
		observed := staleManagedUUIDAbsentObservationForTest(t, fixture)
		observed.Sources.Libvirt = "unavailable"
		return observed, nil
	}

	_, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-node-remove-active-all-after-timeout", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr == nil || appErr.Code != "UPMCTL_RECOVERY_PUBLICATION_POSTCONDITION_FAILED" {
		t.Fatalf("ApplyPlan() error = %#v, want fail-closed absence timeout", appErr)
	}
	if observations < 2 {
		t.Fatalf("absence observations = %d, want bounded retries before failure", observations)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("timed-out ACTIVE all-after continuation replayed external mutation: %#v", fixture.runner.calls)
	}
	status := pendingNodeRemovePublicationStatusForTest(t, fixture)
	if status.State != noderecovery.PublicationActive || !status.AllAfter || status.Outcome.Committed {
		t.Fatalf("timed-out publication status = %#v, want unchanged ACTIVE/all-after", status)
	}
}

func TestApplyPlanPendingNodeRemovePublicationFailsClosedWhenBindingIsNotExact(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *pendingNodeRemovePublicationFixture)
	}{
		{
			name: "managed state names a different environment",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				state, err := fixture.stateStore.Read()
				if err != nil {
					t.Fatal(err)
				}
				drifted := cloneManagedState(state)
				drifted.EnvironmentID = "env-pending-other"
				if _, err := fixture.stateStore.Replace(state, drifted); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "prior operation is no longer running",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				if _, _, err := fixture.operationStore.Append(fixture.operationID, 1, fixture.nextJournalAt,
					operation.OperationTerminal{Type: operation.PayloadOperationTerminal, Status: "PARTIAL", SideEffectState: "STARTED", ReasonCode: "STATE_PUBLICATION_FAILED", Message: "test fixture stopped after durable destroy receipt", CompletedAt: fixture.nextJournalAt.UTC().Format(time.RFC3339Nano)}); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPendingNodeRemovePublicationFixture(t)
			test.mutate(t, fixture)

			result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
				ApplyRequest{RequestID: "req-pending-node-remove-reject", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
			if appErr == nil || appErr.Code != "UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID" {
				t.Fatalf("ApplyPlan() result=%#v error=%#v, want exact-binding rejection", result, appErr)
			}
			if len(fixture.runner.calls) != 0 {
				t.Fatalf("rejected pending publication invoked external mutation: %#v", fixture.runner.calls)
			}
			stillInvalid, err := upmcontext.Discover(fixture.workspace, fixture.workspace)
			if err != nil {
				t.Fatal(err)
			}
			if stillInvalid.Trust != upmcontext.TrustInvalid {
				t.Fatalf("rejected pending publication changed trust state: %#v", stillInvalid)
			}
		})
	}
}

func TestApplyPlanUntrustedNodeRemoveWithoutExactActivePublicationUsesOrdinaryTrustRejection(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	manifest := filepath.Join(fixture.workspace, ".upmctl", "publications", fixture.transactionID, "manifest.json")
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}

	before, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(9*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	lockTokensBefore := pendingNodeRemoveLockTokens(t, fixture.workspace, fixture.plan.EnvironmentID)
	_, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-pending-without-manifest", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr == nil || appErr.Code != "UPMCTL_WORKSPACE_UNTRUSTED" {
		t.Fatalf("ApplyPlan() error = %#v, want ordinary untrusted rejection", appErr)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("untrusted workspace without a manifest invoked mutation: %#v", fixture.runner.calls)
	}
	after, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Journal, before.Journal) {
		t.Fatalf("untrusted workspace without a manifest changed the old operation: before=%#v after=%#v", before.Journal, after.Journal)
	}
	if lockTokensAfter := pendingNodeRemoveLockTokens(t, fixture.workspace, fixture.plan.EnvironmentID); !reflect.DeepEqual(lockTokensAfter, lockTokensBefore) {
		t.Fatalf("untrusted workspace without a manifest acquired a new environment lock: before=%#v after=%#v", lockTokensBefore, lockTokensAfter)
	}
}

// TestApplyPlanPendingNodeRemovePublicationRejectsEveryMutableBinding uses
// the public Apply boundary at the partial-publication crash point. Each
// fixture mutation is deliberately persisted as a syntactically valid
// artifact wherever possible, so the assertion proves the recovery protocol
// compares bindings instead of merely rejecting malformed JSON. An invalid
// active manifest is equally fail-closed and must not even acquire a new lock
// token while diagnosing it.
func TestApplyPlanPendingNodeRemovePublicationRejectsEveryMutableBinding(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *pendingNodeRemovePublicationFixture)
	}{
		{
			name: "manifest integrity",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				mutatePendingNodeRemoveManifestForTest(t, fixture, false, func(manifest *pendingNodeRemoveManifestForTest) {
					manifest.Digest = "sha256:" + strings.Repeat("0", 64)
				})
			},
		},
		{
			name: "Vagrantfile outside publication vector",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				path := filepath.Join(fixture.workspace, "Vagrantfile")
				contents, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(contents, []byte("\n# unrelated drift\n")...), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "kubeconfig outside publication vector",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				path := filepath.Join(fixture.workspace, "inventory", "sample", "artifacts", "admin.conf")
				contents, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(contents, []byte("# unrelated drift\n")...), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "plan binding in operation",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				rewritePendingNodeRemoveOperationAndJournalForTest(t, fixture, func(intent *operation.Operation) {
					intent.PlanBinding.PlanDigest = "sha256:" + strings.Repeat("a", 64)
				})
			},
		},
		{
			name: "approval binding in operation",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				rewritePendingNodeRemoveOperationAndJournalForTest(t, fixture, func(intent *operation.Operation) {
					intent.ApprovalBinding.ApprovalDigest = "sha256:" + strings.Repeat("b", 64)
				})
			},
		},
		{
			name: "claim binding in operation",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				approved, err := approval.NewStore(fixture.workspace).ReadByPlan(fixture.plan.PlanID)
				if err != nil {
					t.Fatal(err)
				}
				claimer := fixture.claim.Claimer
				claimer.Username = "recovery-auditor"
				replacement, err := admission.NewPlanClaim(fixture.plan, approved, claimer, fixture.claim.AdmissionBasis, fixture.claim.LockFencing, fixture.now.Add(3*time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				replacePendingNodeRemoveClaimForTest(t, fixture, replacement)
			},
		},
		{
			name: "operation binding in manifest",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				mutatePendingNodeRemoveManifestForTest(t, fixture, true, func(manifest *pendingNodeRemoveManifestForTest) {
					manifest.OperationID = "operation-" + strings.Repeat("c", 64)
				})
			},
		},
		{
			name: "target binding in manifest",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				mutatePendingNodeRemoveManifestForTest(t, fixture, true, func(manifest *pendingNodeRemoveManifestForTest) {
					manifest.Target = "k8s-3"
				})
			},
		},
		{
			name: "original fencing binding in manifest",
			mutate: func(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
				mutatePendingNodeRemoveManifestForTest(t, fixture, true, func(manifest *pendingNodeRemoveManifestForTest) {
					manifest.LockID = "lock-" + strings.Repeat("d", 64)
				})
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPendingNodeRemovePublicationFixture(t)
			test.mutate(t, fixture)
			assertPendingNodeRemovePublicationRejectedWithoutMutation(t, fixture, "req-pending-node-remove-binding-reject")
		})
	}
}

// Once the destroy POST checkpoint durably records the effective publication
// fence, later suffix recovery may acquire an environment lease but must not
// advance the publication's fence merely to append read-only verification
// evidence. Advancing it would make the historical destroy observation no
// longer bind the committed four-file vector.
func TestApplyPlanCommittedNodeRemovePublicationDoesNotAdvancePublishedFencingAfterDestroyPost(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	publication, fencing := commitPendingNodeRemovePublicationForTest(t, fixture)
	appendCommittedNodeRemoveDestroyCheckpoint(t, fixture, publication, fencing, fixture.nextJournalAt)

	before := pendingNodeRemovePublicationStatusForTest(t, fixture)
	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-committed-node-remove-preserve-fence", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(2*time.Hour)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.Operation.OperationID != fixture.operationID {
		t.Fatalf("ApplyPlan() result = %#v", result)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("committed suffix replayed an external mutation: %#v", fixture.runner.calls)
	}
	afterStatus := pendingNodeRemovePublicationStatusForTest(t, fixture)
	if afterStatus.Outcome.EffectiveFencing != before.Outcome.EffectiveFencing {
		t.Fatalf("publication fencing changed after a durable destroy POST: before=%#v after=%#v", before.Outcome.EffectiveFencing, afterStatus.Outcome.EffectiveFencing)
	}
	after, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	progress, eligible := deriveNodeRemovePublicationProgress(after)
	if !eligible || progress.destroyPost == nil || progress.destroyPost.PublicationFencing == nil {
		t.Fatalf("completed suffix lost durable destroy publication evidence: %#v", after)
	}
	if progress.destroyPost.PublicationFencing.LockID != fencing.LockID || progress.destroyPost.PublicationFencing.Token != fencing.Token {
		t.Fatalf("destroy publication fence = %#v, want %#v", progress.destroyPost.PublicationFencing, fencing)
	}
	destroyPosts := 0
	for _, entry := range after.Journal.Entries {
		if observed, ok := entry.Payload.(operation.ObservationRecorded); ok && observed.Phase == "POST_EXECUTION" && observed.TopologyPublicationDigest != nil {
			destroyPosts++
		}
	}
	if destroyPosts != 1 {
		t.Fatalf("destroy publication POST observations = %d, want exactly 1", destroyPosts)
	}
}

func TestApplyPlanCommittedNodeRemovePublicationRejectsStagedBlobDriftWithoutMutation(t *testing.T) {
	for _, active := range []bool{false, true} {
		name := "COMMITTED"
		if active {
			name = "COMMITTED_ACTIVE"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newPendingNodeRemovePublicationFixture(t)
			publication, _ := commitPendingNodeRemovePublicationForTest(t, fixture)
			if active {
				marker, err := json.Marshal(map[string]string{
					"transactionId":  fixture.transactionID,
					"manifestDigest": publication.ManifestDigest,
				})
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(fixture.workspace, ".upmctl", "publications", "active.json")
				if err := os.WriteFile(path, append(marker, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			raw, err := os.ReadFile(pendingNodeRemoveManifestPath(fixture))
			if err != nil {
				t.Fatal(err)
			}
			var manifest pendingNodeRemoveManifestForTest
			if err := json.Unmarshal(raw, &manifest); err != nil {
				t.Fatal(err)
			}
			if len(manifest.Artifacts) == 0 {
				t.Fatal("publication manifest has no staged artifacts")
			}
			blobPath := filepath.Join(fixture.workspace, ".upmctl", "publications", fixture.transactionID, manifest.Artifacts[0].Blob)
			if err := os.WriteFile(blobPath, []byte("forged committed staged inventory\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			assertPendingNodeRemovePublicationRejectedWithoutMutation(t, fixture, "req-committed-node-remove-staged-drift-"+strings.ToLower(name))
		})
	}
}

// A non-zero durable verify receipt is not a retryable success. It must close
// the exact claimed operation as PARTIAL with RECOVERY_VERIFY_FAILED, never
// synthesize a healthy postcondition or SUCCEEDED terminal record.
func TestApplyPlanCommittedNodeRemovePublicationFailedVerifyReceiptNeverSucceeds(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	publication, fencing := commitPendingNodeRemovePublicationForTest(t, fixture)
	nextAt := appendCommittedNodeRemoveDestroyCheckpoint(t, fixture, publication, fencing, fixture.nextJournalAt)
	appendCommittedNodeRemoveFailedVerifyReceipt(t, fixture, nextAt)

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-committed-node-remove-failed-verify", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(2*time.Hour)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() = %#v", appErr)
	}
	if result.Operation.Status == "SUCCEEDED" {
		t.Fatalf("failed verify receipt produced SUCCEEDED: %#v", result)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("failed verify suffix replayed an external mutation: %#v", fixture.runner.calls)
	}
	after, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if after.Terminal == nil || after.Status != "PARTIAL" || after.Terminal.ReasonCode != "RECOVERY_VERIFY_FAILED" {
		t.Fatalf("failed verify terminal = %#v, want PARTIAL/RECOVERY_VERIFY_FAILED", after.Terminal)
	}
	for _, entry := range after.Journal.Entries {
		if terminal, ok := entry.Payload.(operation.OperationTerminal); ok && terminal.Status == "SUCCEEDED" {
			t.Fatalf("failed verify journal contains a SUCCEEDED terminal: %#v", after.Journal.Entries)
		}
	}
}

// A committed four-file publication may appear after the first ManagedValid
// probe found no manifest but while this Apply is waiting for the Environment
// lock. The signal context fires only from envlock.Acquire, so this test
// publishes at that precise boundary rather than relying on scheduler sleeps.
// The same public Apply must re-prove the publication under its lease, append
// the recovery suffix, and never replay a Vagrant/Kubespray mutation.
func TestApplyPlanContinuesPublicationCommittedWhileWaitingForEnvironmentLock(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	restorePendingNodeRemoveManagedPrePublicationForTest(t, fixture)
	if status, found, err := noderecovery.NewPublicationStore(fixture.workspace).InspectNodeRemove(fixture.transactionID, fixture.operationID, fixture.plan.EnvironmentID, fixture.plan.Target.Name,
		noderecovery.Fencing{LockID: fixture.claim.LockFencing.LockID, Token: fixture.claim.LockFencing.Token}); err != nil || found || status.State != "" {
		t.Fatalf("pre-race publication probe = %#v, found=%t, err=%v; want no manifest", status, found, err)
	}

	holder, err := envlock.Acquire(context.Background(), fixture.workspace, fixture.plan.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			_ = holder.Release()
		}
	}()

	raceContext := &pendingNodeRemoveAcquireSignalContext{Context: context.Background(), acquired: make(chan struct{})}
	type applyOutcome struct {
		result ApplyResult
		err    *Error
	}
	completed := make(chan applyOutcome, 1)
	go func() {
		result, appErr := fixture.service.ApplyPlan(raceContext, fixture.workspace, fixture.workspace, fixture.plan.PlanID,
			ApplyRequest{RequestID: "req-node-remove-lock-race", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
		completed <- applyOutcome{result: result, err: appErr}
	}()

	select {
	case <-raceContext.acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("ApplyPlan did not reach environment lock acquisition")
	}
	publication := commitPendingNodeRemovePublicationFromManagedPreStateForTest(t, fixture)
	if !publication.Committed {
		t.Fatalf("race publication did not commit: %#v", publication)
	}
	if err := holder.Release(); err != nil {
		t.Fatal(err)
	}
	released = true

	select {
	case outcome := <-completed:
		if outcome.err != nil {
			t.Fatalf("ApplyPlan() = %#v", outcome.err)
		}
		if outcome.result.Operation.Status != "SUCCEEDED" || outcome.result.Operation.Operation.OperationID != fixture.operationID {
			t.Fatalf("race continuation result = %#v", outcome.result)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ApplyPlan did not finish after the Environment lock was released")
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("lock-race continuation replayed an external mutation: %#v", fixture.runner.calls)
	}
	after, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != "SUCCEEDED" || pendingNodeRemoveClaimEventCount(after) != 1 {
		t.Fatalf("lock-race journal = %#v, want one retained Claim and a successful suffix", after)
	}
}

func TestApplyPlanNodeRemoveConfigDriftAtLockBoundaryIssuesNoFencingToken(t *testing.T) {
	fixture := newPendingNodeRemovePublicationFixture(t)
	restorePendingNodeRemoveManagedPrePublicationForTest(t, fixture)
	lockTokensBefore := pendingNodeRemoveLockTokens(t, fixture.workspace, fixture.plan.EnvironmentID)

	tracingContext := &pendingNodeRemoveMutationContext{
		Context: context.Background(),
		mutate: func() {
			setTestEnvironmentConfigNodeCount(t, fixture.workspace, 3)
		},
	}
	_, appErr := fixture.service.ApplyPlan(tracingContext, fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: "req-node-remove-lock-boundary-drift", CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr == nil || appErr.Code != "UPMCTL_ENVIRONMENT_CONFIG_MISMATCH" {
		t.Fatalf("ApplyPlan() error = %#v, want typed config drift", appErr)
	}
	if !tracingContext.mutated {
		t.Fatal("test did not mutate typed config at the lock boundary")
	}
	if lockTokensAfter := pendingNodeRemoveLockTokens(t, fixture.workspace, fixture.plan.EnvironmentID); !reflect.DeepEqual(lockTokensAfter, lockTokensBefore) {
		t.Fatalf("config drift issued a fencing token: before=%v after=%v", lockTokensBefore, lockTokensAfter)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("config drift invoked external mutation: %#v", fixture.runner.calls)
	}
}

// TestApplyPlanContinuesCommittedNodeRemovePublicationAcrossJournalSuffixCheckpoints
// models crashes after state.json was safely published. At every checkpoint
// the workspace is MANAGED_VALID, but the immutable Plan still carries the
// pre-removal typed EnvironmentConfig digest. Only the exact committed
// publication plus its claimed node.remove Operation may bridge that digest
// transition; ordinary Apply admission must not reject it as generic config
// drift or replay one of the already completed external commands.
func TestApplyPlanContinuesCommittedNodeRemovePublicationAcrossJournalSuffixCheckpoints(t *testing.T) {
	for _, test := range []struct {
		name       string
		checkpoint string
		wantNew    int
	}{
		{name: "destroy completed before verify starts", checkpoint: "destroy-completed", wantNew: 5},
		{name: "verify running before receipt", checkpoint: "verify-running", wantNew: 4},
		{name: "verify receipt before postcondition", checkpoint: "verify-receipt", wantNew: 3},
		{name: "verify postcondition before completion", checkpoint: "verify-post", wantNew: 2},
		{name: "verify completed before terminal", checkpoint: "verify-completed", wantNew: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPendingNodeRemovePublicationFixture(t)
			publication, fencing := commitPendingNodeRemovePublicationForTest(t, fixture)

			managed, err := upmcontext.Discover(fixture.workspace, fixture.workspace)
			if err != nil {
				t.Fatal(err)
			}
			if managed.Trust != upmcontext.TrustManagedValid || !managed.Managed || managed.EnvironmentID != fixture.plan.EnvironmentID {
				t.Fatalf("committed publication context = %#v", managed)
			}
			typed, typedErr := loadEnvironmentConfigBinding(managed)
			if typedErr != nil {
				t.Fatal(typedErr)
			}
			if typed.Digest == fixture.plan.Basis.EnvironmentConfigDigest {
				t.Fatalf("fixture did not retain the Plan's pre-publication typed digest: plan=%q current=%q", fixture.plan.Basis.EnvironmentConfigDigest, typed.Digest)
			}

			nextAt := appendCommittedNodeRemoveDestroyCheckpoint(t, fixture, publication, fencing, fixture.nextJournalAt)
			appendCommittedNodeRemoveVerifyCheckpoint(t, fixture, test.checkpoint, nextAt)
			before, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(9*time.Minute))
			if err != nil {
				t.Fatal(err)
			}

			// Claim publication already consumed this Plan and Approval. A crash
			// can outlive their planning TTLs, so the only admissible continuation
			// remains bound to the existing Claim rather than requesting a new one.
			result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
				ApplyRequest{RequestID: "req-committed-node-remove-" + test.checkpoint, CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(2*time.Hour)))
			if appErr != nil {
				t.Fatalf("ApplyPlan() at %s = %#v", test.checkpoint, appErr)
			}
			if result.Operation.Operation.OperationID != fixture.operationID || result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "environment-04" {
				t.Fatalf("completed suffix result at %s = %#v", test.checkpoint, result.Operation)
			}
			if len(fixture.runner.calls) != 0 {
				t.Fatalf("committed suffix at %s replayed an external mutation: %#v", test.checkpoint, fixture.runner.calls)
			}
			after, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(11*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if got, want := len(after.Journal.Entries), len(before.Journal.Entries)+test.wantNew; got != want {
				t.Fatalf("journal suffix at %s appended %d entries, want exactly %d: %#v", test.checkpoint, got-len(before.Journal.Entries), test.wantNew, after.Journal.Entries)
			}
			claimEvents := 0
			for _, entry := range after.Journal.Entries {
				if _, ok := entry.Payload.(operation.ClaimRecorded); ok {
					claimEvents++
				}
			}
			if claimEvents != 1 {
				t.Fatalf("committed suffix at %s created a second Claim event: %d", test.checkpoint, claimEvents)
			}
		})
	}
}

type pendingNodeRemovePublicationFixture struct {
	workspace      string
	now            time.Time
	plan           upmplan.Plan
	claim          admission.PlanClaim
	operationID    string
	operationStore *operation.Store
	stateStore     *managedenv.Store
	transactionID  string
	service        *Service
	runner         *environmentApplyRunner
	nextJournalAt  time.Time
}

func newPendingNodeRemovePublicationFixture(t *testing.T) *pendingNodeRemovePublicationFixture {
	t.Helper()
	workspace, _ := managedLifecyclePlanWorkspace(t)
	canonicalizeEnvironmentFixtureState(t, workspace)
	configPath := filepath.Join(workspace, "vagrant", "config.rb")
	configBefore, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	configAfter := []byte(strings.Replace(string(configBefore), "$num_instances = 3", "$num_instances = 4", 1))
	if string(configBefore) == string(configAfter) {
		t.Fatal("fixture config did not expand to four nodes")
	}
	if err := os.WriteFile(configPath, configAfter, 0o600); err != nil {
		t.Fatal(err)
	}
	typedDigest := setTestEnvironmentConfigNodeCount(t, workspace, 4)
	config := upmconfig.ParseFile(configPath)
	if !config.Safe || !config.Valid || !config.Complete || config.Config.NodeCount != 4 {
		t.Fatalf("expanded fixture config = %#v", config)
	}

	stateStore := managedenv.NewStore(workspace)
	state, err := stateStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	observedBefore := environmentHealthyList(workspace, 4)
	expandedState := cloneManagedState(state)
	expandedState.Machines["k8s-4"] = observedBefore.Machines[3].Identity.LibvirtUUID
	expandedState.Files["vagrant/config.rb"] = config.Digest
	if _, err := stateStore.Replace(state, expandedState); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory"), environmentInventory(4), 0o600); err != nil {
		t.Fatal(err)
	}

	deployment, err := upmcontext.Discover(workspace, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Trust != upmcontext.TrustManagedValid || !deployment.Managed {
		t.Fatalf("expanded fixture context = %#v", deployment)
	}
	expectedNodes := lifecycleExpectedNodeNames(config.Config)
	inventoryBefore, err := inventory.Load(workspace, expectedNodes)
	if err != nil {
		t.Fatal(err)
	}
	observedDigest, err := upmplan.ObservedDigest(observedBefore)
	if err != nil {
		t.Fatal(err)
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	plan, err := upmplan.NewNodeRemove(upmplan.EnvironmentMutationInput{
		EnvironmentID: deployment.EnvironmentID, ConfigDigest: config.Digest, ManagedStateDigest: managedDigest,
		ObservedStateDigest: observedDigest, InventoryDigest: inventoryBefore.SemanticDigest, Observed: observedBefore,
		NodeCount: config.Config.NodeCount, Prefix: config.Config.Prefix, Node: "k8s-4", Now: now, TTL: upmplan.DefaultTTL,
	})
	if err != nil {
		t.Fatal(err)
	}
	bindTestPlanEnvironmentConfig(t, workspace, &plan)
	if plan.Basis.EnvironmentConfigDigest != typedDigest {
		t.Fatalf("typed Plan binding = %q, want %q", plan.Basis.EnvironmentConfigDigest, typedDigest)
	}
	if _, err := upmplan.NewStore(workspace).Save(plan); err != nil {
		t.Fatal(err)
	}
	approved := grantTestApproval(t, workspace, plan, "req-pending-node-remove-approval")

	run := &environmentApplyRunner{}
	service := New(run)
	service.vagrantExecutable = lifecycleVagrantExecutable(t)
	service.kubectlExecutable = lifecycleKubectlExecutable(t)
	service.ansibleExecutable = pendingNodeRemoveExecutable(t, "ansible-playbook")
	service.mutationEnv = func() (vmstart.Environment, error) {
		t.Fatal("pending publication resume must not request a mutation environment")
		return nil, nil
	}
	service.observe = func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error) {
		return environmentHealthyList(workspace, 3), nil
	}
	service.environmentVerify = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.List) postconditionEvidence {
		healthy := true
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: true}
	}

	lease, err := envlock.Acquire(context.Background(), workspace, deployment.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	claimAt := now.Add(2 * time.Minute)
	claim, err := admission.NewPlanClaim(plan, approved, admission.ActorObservation{
		Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host", Source: "application-service", AuthMethod: "internal-admission",
	}, admission.AdmissionBasis{
		PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved,
		EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch,
		CheckedAt: claimAt.Format(time.RFC3339Nano),
	}, &admission.LockFencing{LockID: lease.LockID, Token: lease.Token}, claimAt)
	if err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	runtime := environmentRuntime{Deployment: deployment, Config: config.Config, Observed: observedBefore, Digest: observedDigest, Inventory: inventoryBefore}
	intent, err := service.buildEnvironmentOperationIntent(deployment, plan, approved, claim, runtime,
		ApplyRequest{RequestID: "req-pending-node-remove", CLIVersion: "0.1.0-test"}, lease, claimAt)
	if err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	opStore := operation.NewStore(workspace)
	if _, err := opStore.Save(intent); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	if _, err := admission.NewStore(workspace).Save(admission.ClaimArtifact(claim)); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	if _, _, err := opStore.Append(intent.OperationID, 1, claimAt, operation.ClaimRecorded{
		Type: operation.PayloadClaimRecorded, ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt,
	}); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	preAt := claimAt.Add(time.Second)
	if _, _, err := opStore.Append(intent.OperationID, 1, preAt, environmentObservationPayload("PRE_EXECUTION", runtime, plan.Target.Name, true, preAt)); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	drained := cloneVMList(observedBefore)
	drainedTarget, found := machineByName(&drained, plan.Target.Name)
	if !found {
		_ = lease.Release()
		t.Fatal("expanded fixture target is missing")
	}
	drainedTarget.Kubernetes.Unschedulable = true
	drainedDigest, err := upmplan.ObservedDigest(drained)
	if err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	drainedRuntime := runtime
	drainedRuntime.Observed, drainedRuntime.Digest = drained, drainedDigest
	nextAt := appendCompletedPendingEnvironmentStep(t, opStore, intent, 0, drainedRuntime, claimAt.Add(2*time.Second))

	removedNode := cloneVMList(drained)
	removedTarget, found := machineByName(&removedNode, plan.Target.Name)
	if !found {
		_ = lease.Release()
		t.Fatal("drained fixture target is missing")
	}
	removedTarget.Kubernetes = vm.Kubernetes{State: "missing"}
	removedTarget.KubernetesState = "missing"
	removedTarget.Identity.KubernetesNode = ""
	removedTarget.Identity.KubernetesNodeUID = ""
	removedDigest, err := upmplan.ObservedDigest(removedNode)
	if err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	removedRuntime := runtime
	removedRuntime.Observed, removedRuntime.Digest = removedNode, removedDigest
	nextAt = appendCompletedPendingEnvironmentStep(t, opStore, intent, 1, removedRuntime, nextAt)

	vmStep := intent.Workflow[2]
	if _, _, err := opStore.Append(intent.OperationID, 1, nextAt, operation.StepRunning{
		Type: operation.PayloadStepRunning, StepID: vmStep.StepID, StepCode: vmStep.StepCode, StartedAt: nextAt.UTC().Format(time.RFC3339Nano),
	}); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	exitCode := 0
	if _, _, err := opStore.Append(intent.OperationID, 1, nextAt.Add(time.Second), operation.CommandCompleted{
		Type: operation.PayloadCommandCompleted, StepID: vmStep.StepID, Outcome: "EXITED", ExitCode: &exitCode,
		StdoutDigest: digest(nil), StderrDigest: digest(nil), FinishedAt: nextAt.Add(time.Second).UTC().Format(time.RFC3339Nano),
	}); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	nextAt = nextAt.Add(2 * time.Second)

	preparedInventory, err := inventory.PrepareRemoveNode(inventory.RemoveNodeInput{
		Workspace: workspace, ExpectedNodes: expectedNodes, Target: plan.Target.Name, ExpectedSemanticDigest: inventoryBefore.SemanticDigest,
	})
	if err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	legacy, err := prepareEnvironmentNodeCount(deployment, plan, 3)
	if err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	typed, err := prepareEnvironmentConfigNodeCount(deployment, plan, 3)
	if err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	currentState, err := stateStore.Read()
	if err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	nextState := cloneManagedState(currentState)
	delete(nextState.Machines, plan.Target.Name)
	nextState.Files["vagrant/config.rb"] = legacy.UpdatedDigest
	nextState.Status = "ACTIVE"
	preparedState, err := stateStore.PrepareReplace(currentState, nextState)
	if err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	transactionID := "recovery-publication-" + strings.TrimPrefix(intent.OperationID, "operation-")
	publications := noderecovery.NewPublicationStore(workspace)
	if _, err := publications.Prepare(noderecovery.Publication{
		TransactionID: transactionID, OperationID: intent.OperationID, EnvironmentID: plan.EnvironmentID, Target: plan.Target.Name, LockID: lease.LockID, FencingToken: lease.Token,
		Artifacts: []noderecovery.ArtifactTransition{
			{Kind: "inventory", Path: preparedInventory.Path, Mode: preparedInventory.Mode, Before: preparedInventory.BeforeBytes, After: preparedInventory.AfterBytes},
			{Kind: "legacy-config", Path: legacy.Path, Mode: legacy.Mode, Before: legacy.Before, After: legacy.After},
			{Kind: "typed-config", Path: typed.File.Path, Mode: typed.File.Mode, Before: typed.File.Before, After: typed.File.After},
			{Kind: "managed-state", Path: preparedState.Path, Mode: preparedState.Mode, Before: preparedState.Before, After: preparedState.After},
		},
	}); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	// The simulated process crash occurs after the first two canonical file
	// replacements. The state binding still names the old config digest, so
	// ordinary Apply must not treat this workspace as managed-valid.
	if err := os.WriteFile(preparedInventory.Path, preparedInventory.AfterBytes, preparedInventory.Mode); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy.Path, legacy.After, legacy.Mode); err != nil {
		_ = lease.Release()
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}

	return &pendingNodeRemovePublicationFixture{
		workspace: workspace, now: now, plan: plan, claim: claim, operationID: intent.OperationID,
		operationStore: opStore, stateStore: stateStore, transactionID: transactionID,
		service: service, runner: run, nextJournalAt: nextAt,
	}
}

func appendCompletedPendingEnvironmentStep(t *testing.T, store *operation.Store, intent operation.Operation, stepIndex int, runtime environmentRuntime, at time.Time) time.Time {
	t.Helper()
	step := intent.Workflow[stepIndex]
	if _, _, err := store.Append(intent.OperationID, 1, at, operation.StepRunning{
		Type: operation.PayloadStepRunning, StepID: step.StepID, StepCode: step.StepCode, StartedAt: at.UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	exitCode := 0
	receiptAt := at.Add(time.Second)
	receipt, _, err := store.Append(intent.OperationID, 1, receiptAt, operation.CommandCompleted{
		Type: operation.PayloadCommandCompleted, StepID: step.StepID, Outcome: "EXITED", ExitCode: &exitCode,
		StdoutDigest: digest(nil), StderrDigest: digest(nil), FinishedAt: receiptAt.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	postAt := receiptAt.Add(time.Second)
	post := environmentObservationPayload("POST_EXECUTION", runtime, step.Resource, true, postAt)
	if _, _, err := store.Append(intent.OperationID, 1, postAt, post); err != nil {
		t.Fatal(err)
	}
	completedAt := postAt.Add(time.Second)
	if _, _, err := store.Append(intent.OperationID, 1, completedAt, operation.StepCompleted{
		Type: operation.PayloadStepCompleted, StepID: step.StepID, ObservationDigest: post.ObservedStateDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: completedAt.UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	return completedAt.Add(time.Second)
}

func commitPendingNodeRemovePublicationForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture) (noderecovery.PublicationOutcome, operation.Fencing) {
	t.Helper()
	lease, err := envlock.Acquire(context.Background(), fixture.workspace, fixture.plan.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
	}()
	publication, found, err := noderecovery.NewPublicationStore(fixture.workspace).Resume(fixture.transactionID, fixture.operationID, fixture.plan.EnvironmentID, fixture.plan.Target.Name, lease.Token)
	if err != nil || !found || !publication.Committed || publication.ManifestDigest == "" {
		t.Fatalf("commit pending publication = %#v, found=%t, err=%v", publication, found, err)
	}
	return publication, operation.Fencing{LockID: lease.LockID, Token: lease.Token}
}

func appendCommittedNodeRemoveDestroyCheckpoint(t *testing.T, fixture *pendingNodeRemovePublicationFixture, publication noderecovery.PublicationOutcome, fencing operation.Fencing, at time.Time) time.Time {
	t.Helper()
	_, runtime, appErr := fixture.service.nodeRemovePublicationFinalRuntime(context.Background(), fixture.workspace, fixture.plan)
	if appErr != nil {
		t.Fatal(appErr)
	}
	inspection, err := fixture.operationStore.Inspect(fixture.operationID, at)
	if err != nil {
		t.Fatal(err)
	}
	progress, eligible := deriveNodeRemovePublicationProgress(inspection)
	if !eligible || !succeededNodeRemoveDestroyReceipt(progress.destroyReceipt, progress.destroyStep) || progress.destroyCompleted {
		t.Fatalf("fixture does not end at an uncompleted destroy receipt: %#v", inspection)
	}
	post := environmentObservationPayload("POST_EXECUTION", runtime, progress.destroyStep.Resource, true, at)
	post.TopologyPublicationDigest = &publication.ManifestDigest
	post.PublicationFencing = &fencing
	if _, _, err := fixture.operationStore.Append(fixture.operationID, 1, at, post); err != nil {
		t.Fatal(err)
	}
	completedAt := at.Add(time.Second)
	if _, _, err := fixture.operationStore.Append(fixture.operationID, 1, completedAt, operation.StepCompleted{
		Type: operation.PayloadStepCompleted, StepID: progress.destroyStep.StepID, ObservationDigest: post.ObservedStateDigest, ReceiptDigest: progress.destroyReceipt.EntryDigest, CompletedAt: completedAt.UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	return completedAt.Add(time.Second)
}

func appendCommittedNodeRemoveVerifyCheckpoint(t *testing.T, fixture *pendingNodeRemovePublicationFixture, checkpoint string, at time.Time) {
	t.Helper()
	if checkpoint == "destroy-completed" {
		return
	}
	inspection, err := fixture.operationStore.Inspect(fixture.operationID, at)
	if err != nil {
		t.Fatal(err)
	}
	progress, eligible := deriveNodeRemovePublicationProgress(inspection)
	if !eligible || !progress.destroyCompleted || progress.verifyRunning || progress.verifyReceipt != nil || progress.verifyPost != nil || progress.verifyCompleted {
		t.Fatalf("fixture does not start at the verify boundary: %#v", inspection)
	}
	if _, _, err := fixture.operationStore.Append(fixture.operationID, 1, at, operation.StepRunning{
		Type: operation.PayloadStepRunning, StepID: progress.verifyStep.StepID, StepCode: progress.verifyStep.StepCode, StartedAt: at.UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	if checkpoint == "verify-running" {
		return
	}

	receiptAt := at.Add(time.Second)
	exitCode := 0
	receipt, _, err := fixture.operationStore.Append(fixture.operationID, 1, receiptAt, operation.CommandCompleted{
		Type: operation.PayloadCommandCompleted, StepID: progress.verifyStep.StepID, Outcome: "EXITED", ExitCode: &exitCode,
		StdoutDigest: digest(nil), StderrDigest: digest(nil), FinishedAt: receiptAt.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint == "verify-receipt" {
		return
	}

	localCandidate, runtime, appErr := fixture.service.nodeRemovePublicationFinalRuntime(context.Background(), fixture.workspace, fixture.plan)
	if appErr != nil {
		t.Fatal(appErr)
	}
	verification := fixture.service.environmentVerificationEvidence(context.Background(), localCandidate, inspection.Operation, progress.verifyStep, runtime)
	if !verification.Complete {
		t.Fatalf("fixture final verification is not healthy: %#v", verification)
	}
	postAt := receiptAt.Add(time.Second)
	post := environmentObservationPayloadWithHealth("POST_EXECUTION", runtime, progress.verifyStep.Resource, true, verification.CNIHealthy, verification.CriticalDaemonSetsHealthy, postAt)
	if _, _, err := fixture.operationStore.Append(fixture.operationID, 1, postAt, post); err != nil {
		t.Fatal(err)
	}
	if checkpoint == "verify-post" {
		return
	}
	if checkpoint != "verify-completed" {
		t.Fatalf("unsupported committed verify checkpoint %q", checkpoint)
	}
	completedAt := postAt.Add(time.Second)
	if _, _, err := fixture.operationStore.Append(fixture.operationID, 1, completedAt, operation.StepCompleted{
		Type: operation.PayloadStepCompleted, StepID: progress.verifyStep.StepID, ObservationDigest: post.ObservedStateDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: completedAt.UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
}

func pendingNodeRemoveExecutable(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(canonical)
}

func pendingNodeRemoveLockTokens(t *testing.T, workspace, environmentID string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(workspace, ".upmctl", "locks", environmentID, "fencing"))
	if err != nil {
		t.Fatal(err)
	}
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entry.Name())
	}
	return result
}

// pendingNodeRemoveManifestForTest deliberately mirrors noderecovery's
// private wire contract. The publication digest is a SHA-256 of this compact
// struct JSON with manifestDigest empty (not the generic canonical-JSON
// digest), so semantic binding tests must preserve this exact field order.
type pendingNodeRemoveManifestForTest struct {
	SchemaVersion int                                        `json:"schemaVersion"`
	TransactionID string                                     `json:"transactionId"`
	OperationID   string                                     `json:"operationId"`
	EnvironmentID string                                     `json:"environmentId"`
	Target        string                                     `json:"target"`
	LockID        string                                     `json:"lockId"`
	FencingToken  uint64                                     `json:"fencingToken"`
	Artifacts     []pendingNodeRemoveManifestArtifactForTest `json:"artifacts"`
	Digest        string                                     `json:"manifestDigest"`
}

type pendingNodeRemoveManifestArtifactForTest struct {
	Kind         string `json:"kind"`
	RelativePath string `json:"relativePath"`
	Mode         uint32 `json:"mode"`
	BeforeDigest string `json:"beforeDigest"`
	AfterDigest  string `json:"afterDigest"`
	Blob         string `json:"blob"`
}

func pendingNodeRemoveManifestPath(fixture *pendingNodeRemovePublicationFixture) string {
	return filepath.Join(fixture.workspace, ".upmctl", "publications", fixture.transactionID, "manifest.json")
}

func mutatePendingNodeRemoveManifestForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture, reseal bool, mutate func(*pendingNodeRemoveManifestForTest)) {
	t.Helper()
	path := pendingNodeRemoveManifestPath(fixture)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var manifest pendingNodeRemoveManifestForTest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	mutate(&manifest)
	if reseal {
		manifest.Digest = ""
		sealed, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(sealed)
		manifest.Digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	written, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(written, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func replacePendingNodeRemoveClaimForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture, claim admission.PlanClaim) {
	t.Helper()
	path := filepath.Join(fixture.workspace, ".upmctl", "admissions", fixture.plan.PlanID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := admission.NewStore(fixture.workspace).Save(admission.ClaimArtifact(claim)); err != nil {
		t.Fatal(err)
	}
}

// rewritePendingNodeRemoveOperationAndJournalForTest constructs a fully
// integrity-valid alternative Operation header and journal chain. It lets the
// public Apply seam reject a semantic Plan/Approval binding mismatch instead
// of merely discovering a damaged fixture artifact.
func rewritePendingNodeRemoveOperationAndJournalForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture, mutate func(*operation.Operation)) {
	t.Helper()
	inspection, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(9*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	intent := inspection.Operation
	mutate(&intent)
	intent, err = operation.NewIntent(intent)
	if err != nil {
		t.Fatal(err)
	}

	rewritten := make([]operation.JournalEntry, 0, len(inspection.Journal.Entries))
	entryDigests := make(map[string]string, len(inspection.Journal.Entries))
	var previous *string
	for _, entry := range inspection.Journal.Entries {
		payload := entry.Payload
		if completed, ok := payload.(operation.StepCompleted); ok {
			receiptDigest, found := entryDigests[completed.ReceiptDigest]
			if !found {
				t.Fatalf("StepCompleted references an unreconstructed receipt %q", completed.ReceiptDigest)
			}
			completed.ReceiptDigest = receiptDigest
			payload = completed
		}
		recordedAt, err := time.Parse(time.RFC3339Nano, entry.RecordedAt)
		if err != nil {
			t.Fatal(err)
		}
		next, err := operation.NewJournalEntry(intent, entry.Attempt, entry.Sequence, previous, recordedAt, payload)
		if err != nil {
			t.Fatal(err)
		}
		entryDigests[entry.EntryDigest] = next.EntryDigest
		previousDigest := next.EntryDigest
		previous = &previousDigest
		rewritten = append(rewritten, next)
	}

	operationPath := filepath.Join(fixture.workspace, ".upmctl", "operations", "by-id", fixture.operationID, "operation.json")
	contents, err := json.MarshalIndent(intent, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(operationPath, append(contents, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	journalDir := filepath.Join(fixture.workspace, ".upmctl", "operations", "by-id", fixture.operationID, "journal")
	for _, entry := range rewritten {
		contents, err := json.MarshalIndent(entry, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(journalDir, fmt.Sprintf("%08d.json", entry.Sequence)), append(contents, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(9*time.Minute)); err != nil {
		t.Fatalf("rewritten Operation/journal is not internally valid: %v", err)
	}
}

func assertPendingNodeRemovePublicationRejectedWithoutMutation(t *testing.T, fixture *pendingNodeRemovePublicationFixture, requestID string) {
	t.Helper()
	before, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(9*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	artifactBefore, err := admission.NewStore(fixture.workspace).Read(fixture.plan.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	lockTokensBefore := pendingNodeRemoveLockTokens(t, fixture.workspace, fixture.plan.EnvironmentID)
	claimEventsBefore := pendingNodeRemoveClaimEventCount(before)
	publicationsBefore := snapshotPendingNodeRemovePublications(t, fixture.workspace)

	result, appErr := fixture.service.ApplyPlan(context.Background(), fixture.workspace, fixture.workspace, fixture.plan.PlanID,
		ApplyRequest{RequestID: requestID, CLIVersion: "0.1.0-test"}, fixedClock(fixture.now.Add(10*time.Minute)))
	if appErr == nil || appErr.Code != "UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID" {
		t.Fatalf("ApplyPlan() result=%#v error=%#v, want fail-closed publication rejection", result, appErr)
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("rejected publication invoked an external mutation: %#v", fixture.runner.calls)
	}
	after, err := fixture.operationStore.Inspect(fixture.operationID, fixture.now.Add(11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Journal, before.Journal) {
		t.Fatalf("rejected publication changed the existing journal: before=%#v after=%#v", before.Journal, after.Journal)
	}
	if got := pendingNodeRemoveClaimEventCount(after); got != claimEventsBefore {
		t.Fatalf("rejected publication changed ClaimRecorded count: got=%d want=%d", got, claimEventsBefore)
	}
	artifactAfter, err := admission.NewStore(fixture.workspace).Read(fixture.plan.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(artifactAfter, artifactBefore) {
		t.Fatalf("rejected publication changed the Claim artifact: before=%#v after=%#v", artifactBefore, artifactAfter)
	}
	if lockTokensAfter := pendingNodeRemoveLockTokens(t, fixture.workspace, fixture.plan.EnvironmentID); !reflect.DeepEqual(lockTokensAfter, lockTokensBefore) {
		t.Fatalf("rejected publication acquired a new environment lock: before=%#v after=%#v", lockTokensBefore, lockTokensAfter)
	}
	if publicationsAfter := snapshotPendingNodeRemovePublications(t, fixture.workspace); !reflect.DeepEqual(publicationsAfter, publicationsBefore) {
		t.Fatalf("rejected publication changed publication state: before=%#v after=%#v", publicationsBefore, publicationsAfter)
	}
}

func snapshotPendingNodeRemovePublications(t *testing.T, workspace string) map[string]string {
	t.Helper()
	root := filepath.Join(workspace, ".upmctl", "publications")
	snapshot := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			snapshot[filepath.ToSlash(relative)] = info.Mode().String()
			return nil
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(contents)
		snapshot[filepath.ToSlash(relative)] = fmt.Sprintf("%s:%x", info.Mode().String(), sum)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func pendingNodeRemoveClaimEventCount(inspection operation.Inspection) int {
	count := 0
	for _, entry := range inspection.Journal.Entries {
		if _, ok := entry.Payload.(operation.ClaimRecorded); ok {
			count++
		}
	}
	return count
}

func pendingNodeRemovePublicationStatusForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture) noderecovery.PublicationStatus {
	t.Helper()
	if fixture.claim.LockFencing == nil {
		t.Fatal("fixture Claim lacks original fencing")
	}
	status, found, err := noderecovery.NewPublicationStore(fixture.workspace).InspectNodeRemove(fixture.transactionID, fixture.operationID, fixture.plan.EnvironmentID, fixture.plan.Target.Name,
		noderecovery.Fencing{LockID: fixture.claim.LockFencing.LockID, Token: fixture.claim.LockFencing.Token})
	if err != nil || !found {
		t.Fatalf("InspectNodeRemove() = %#v, found=%t, err=%v", status, found, err)
	}
	return status
}

func preparePendingNodeRemoveActiveAllAfterForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
	t.Helper()
	raw, err := os.ReadFile(pendingNodeRemoveManifestPath(fixture))
	if err != nil {
		t.Fatal(err)
	}
	var manifest pendingNodeRemoveManifestForTest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	for _, artifact := range manifest.Artifacts {
		staged, err := os.ReadFile(filepath.Join(fixture.workspace, ".upmctl", "publications", fixture.transactionID, artifact.Blob))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fixture.workspace, filepath.FromSlash(artifact.RelativePath)), staged, os.FileMode(artifact.Mode)); err != nil {
			t.Fatal(err)
		}
	}
	committedPath := filepath.Join(fixture.workspace, ".upmctl", "publications", fixture.transactionID, "committed")
	if _, err := os.Stat(committedPath); !os.IsNotExist(err) {
		t.Fatalf("ACTIVE all-after fixture unexpectedly has a committed marker: %v", err)
	}
	status := pendingNodeRemovePublicationStatusForTest(t, fixture)
	if status.State != noderecovery.PublicationActive || !status.AllAfter || status.Outcome.Committed {
		t.Fatalf("publication status = %#v, want ACTIVE/all-after/uncommitted", status)
	}
}

func preparePendingNodeRemoveAllBeforeForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
	t.Helper()
	configPath := filepath.Join(fixture.workspace, "vagrant", "config.rb")
	reduced, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	before := []byte(strings.Replace(string(reduced), "$num_instances = 3", "$num_instances = 4", 1))
	if string(before) == string(reduced) {
		t.Fatal("fixture config did not contain the reduced node count")
	}
	if err := os.WriteFile(configPath, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.workspace, "inventory", "sample", "vagrant_ansible_inventory"), environmentInventory(4), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(fixture.workspace, ".upmctl", "publications", "active.json")); err != nil {
		t.Fatal(err)
	}
	status := pendingNodeRemovePublicationStatusForTest(t, fixture)
	if status.State != noderecovery.PublicationPrepared || !status.AllBefore {
		t.Fatalf("publication status = %#v, want PREPARED/all-before", status)
	}
}

func staleManagedUUIDAbsentObservationForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture) vm.List {
	t.Helper()
	observed := environmentHealthyList(fixture.workspace, 4)
	target, found := machineByName(&observed, fixture.plan.Target.Name)
	if !found {
		t.Fatal("stale Managed State target is missing from observation")
	}
	target.Health = "INCONSISTENT"
	target.Consistency = "inconsistent"
	target.VagrantState = "not_created"
	target.LibvirtState = "unknown"
	target.Network = vm.Network{Addresses: []string{}, SSHState: "not-applicable"}
	target.Kubernetes = vm.Kubernetes{State: "missing"}
	target.KubernetesState = "missing"
	target.Identity.KubernetesNode = ""
	target.Identity.KubernetesNodeUID = ""
	target.Identity.VagrantLibvirtUUID = ""
	target.Identity.InventoryLibvirtUUID = ""
	if target.Sources == nil {
		target.Sources = map[string]string{}
	}
	target.Sources["vagrant"] = "observed"
	target.Sources["libvirt"] = "unknown"
	target.Sources["libvirtInventory"] = "absent"
	target.Sources["kubernetes"] = "absent"
	return observed
}

func reducedConfigTargetAbsentObservationForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture) vm.List {
	t.Helper()
	observed := staleManagedUUIDAbsentObservationForTest(t, fixture)
	target, found := machineByName(&observed, fixture.plan.Target.Name)
	if !found {
		t.Fatal("reduced-config target is missing from observation")
	}
	target.VagrantState = "unknown"
	target.Power.Vagrant = "unknown"
	target.Sources["vagrant"] = "absent"
	target.Sources["libvirt"] = "absent"
	return observed
}

func appendCommittedNodeRemoveFailedVerifyReceipt(t *testing.T, fixture *pendingNodeRemovePublicationFixture, at time.Time) {
	t.Helper()
	inspection, err := fixture.operationStore.Inspect(fixture.operationID, at)
	if err != nil {
		t.Fatal(err)
	}
	progress, eligible := deriveNodeRemovePublicationProgress(inspection)
	if !eligible || !progress.destroyCompleted || progress.verifyRunning || progress.verifyReceipt != nil {
		t.Fatalf("fixture does not start at the final verify boundary: %#v", inspection)
	}
	if _, _, err := fixture.operationStore.Append(fixture.operationID, 1, at, operation.StepRunning{
		Type: operation.PayloadStepRunning, StepID: progress.verifyStep.StepID, StepCode: progress.verifyStep.StepCode, StartedAt: at.UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	exitCode := 23
	if _, _, err := fixture.operationStore.Append(fixture.operationID, 1, at.Add(time.Second), operation.CommandCompleted{
		Type: operation.PayloadCommandCompleted, StepID: progress.verifyStep.StepID, Outcome: "EXITED", ExitCode: &exitCode,
		StdoutDigest: digest(nil), StderrDigest: digest(nil), FinishedAt: at.Add(time.Second).UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
}

type pendingNodeRemoveAcquireSignalContext struct {
	context.Context
	acquired chan struct{}
	once     sync.Once
}

type pendingNodeRemoveMutationContext struct {
	context.Context
	once    sync.Once
	mutate  func()
	mutated bool
}

func (c *pendingNodeRemoveMutationContext) Err() error {
	c.once.Do(func() {
		c.mutate()
		c.mutated = true
	})
	return c.Context.Err()
}

// Err is first called by envlock.Acquire before it opens or waits on the
// flock. No node.remove continuation path consults the caller context before
// its lock-free manifest probe, making this a deterministic publication race
// boundary instead of a best-effort sleep.
func (c *pendingNodeRemoveAcquireSignalContext) Err() error {
	c.once.Do(func() { close(c.acquired) })
	return c.Context.Err()
}

func restorePendingNodeRemoveManagedPrePublicationForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture) {
	t.Helper()
	configPath := filepath.Join(fixture.workspace, "vagrant", "config.rb")
	legacyAfter, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyBefore := []byte(strings.Replace(string(legacyAfter), "$num_instances = 3", "$num_instances = 4", 1))
	if string(legacyAfter) == string(legacyBefore) {
		t.Fatal("fixture legacy config did not contain the reduced node count")
	}
	if err := os.WriteFile(configPath, legacyBefore, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.workspace, "inventory", "sample", "vagrant_ansible_inventory"), environmentInventory(4), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(fixture.workspace, ".upmctl", "publications", fixture.transactionID)); err != nil {
		t.Fatal(err)
	}
	managed, err := upmcontext.Discover(fixture.workspace, fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if managed.Trust != upmcontext.TrustManagedValid || !managed.Managed || managed.EnvironmentID != fixture.plan.EnvironmentID {
		t.Fatalf("pre-publication workspace context = %#v", managed)
	}
	typed, appErr := loadEnvironmentConfigBinding(managed)
	if appErr != nil {
		t.Fatal(appErr)
	}
	if typed.Digest != fixture.plan.Basis.EnvironmentConfigDigest {
		t.Fatalf("pre-publication typed digest = %q, want Plan digest %q", typed.Digest, fixture.plan.Basis.EnvironmentConfigDigest)
	}
}

func commitPendingNodeRemovePublicationFromManagedPreStateForTest(t *testing.T, fixture *pendingNodeRemovePublicationFixture) noderecovery.PublicationOutcome {
	t.Helper()
	if fixture.claim.LockFencing == nil {
		t.Fatal("fixture Claim lacks original publication fencing")
	}
	deployment, err := upmcontext.Discover(fixture.workspace, fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Trust != upmcontext.TrustManagedValid || deployment.EnvironmentID != fixture.plan.EnvironmentID {
		t.Fatalf("publication source context = %#v", deployment)
	}
	config := upmconfig.ParseFile(filepath.Join(fixture.workspace, "vagrant", "config.rb"))
	if !config.Safe || !config.Valid || !config.Complete || config.Config.NodeCount != 4 {
		t.Fatalf("publication source config = %#v", config)
	}
	expectedNodes := lifecycleExpectedNodeNames(config.Config)
	inventoryBefore, err := inventory.Load(fixture.workspace, expectedNodes)
	if err != nil {
		t.Fatal(err)
	}
	preparedInventory, err := inventory.PrepareRemoveNode(inventory.RemoveNodeInput{
		Workspace: fixture.workspace, ExpectedNodes: expectedNodes, Target: fixture.plan.Target.Name, ExpectedSemanticDigest: inventoryBefore.SemanticDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := prepareEnvironmentNodeCount(deployment, fixture.plan, 3)
	if err != nil {
		t.Fatal(err)
	}
	typed, err := prepareEnvironmentConfigNodeCount(deployment, fixture.plan, 3)
	if err != nil {
		t.Fatal(err)
	}
	currentState, err := fixture.stateStore.Read()
	if err != nil {
		t.Fatal(err)
	}
	nextState := cloneManagedState(currentState)
	delete(nextState.Machines, fixture.plan.Target.Name)
	nextState.Files["vagrant/config.rb"] = legacy.UpdatedDigest
	nextState.Status = "ACTIVE"
	preparedState, err := fixture.stateStore.PrepareReplace(currentState, nextState)
	if err != nil {
		t.Fatal(err)
	}
	publication, err := noderecovery.NewPublicationStore(fixture.workspace).PrepareAndReconcileInitialNodeRemove(noderecovery.Publication{
		TransactionID: fixture.transactionID, OperationID: fixture.operationID, EnvironmentID: fixture.plan.EnvironmentID, Target: fixture.plan.Target.Name,
		LockID: fixture.claim.LockFencing.LockID, FencingToken: fixture.claim.LockFencing.Token,
		Artifacts: []noderecovery.ArtifactTransition{
			{Kind: "inventory", Path: preparedInventory.Path, Mode: preparedInventory.Mode, Before: preparedInventory.BeforeBytes, After: preparedInventory.AfterBytes},
			{Kind: "legacy-config", Path: legacy.Path, Mode: legacy.Mode, Before: legacy.Before, After: legacy.After},
			{Kind: "typed-config", Path: typed.File.Path, Mode: typed.File.Mode, Before: typed.File.Before, After: typed.File.After},
			{Kind: "managed-state", Path: preparedState.Path, Mode: preparedState.Mode, Before: preparedState.Before, After: preparedState.After},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return publication
}
