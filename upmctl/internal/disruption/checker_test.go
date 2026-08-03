package disruption

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/testkit"
)

func TestCheckUsesClosedReadOnlyQueriesAndProducesStableSafeSnapshot(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := safeResponses("k8s-3")
	script := scriptedQueries(kubectl, kubeconfig, responses)
	checker, err := New(script)
	if err != nil {
		t.Fatal(err)
	}

	got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	script.AssertDone(t)
	if !got.Safe || !got.Snapshot.Complete || len(got.Findings) != 0 {
		t.Fatalf("unexpected result: %#v", got)
	}
	if got.Snapshot.TargetNode.Name != "k8s-3" || got.Snapshot.TargetNode.UID != "node-3" || got.Snapshot.TargetNode.BootID != "boot-before-3" || !got.Snapshot.TargetNode.Ready {
		t.Fatalf("unexpected node snapshot: %#v", got.Snapshot.TargetNode)
	}
	if got.Digest == "" || !strings.HasPrefix(got.Digest, "sha256:") {
		t.Fatalf("invalid digest %q", got.Digest)
	}

	secondScript := scriptedQueries(kubectl, kubeconfig, responses)
	second, _ := New(secondScript)
	again, err := second.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	secondScript.AssertDone(t)
	if again.Digest != got.Digest {
		t.Fatalf("digest is not stable: %q != %q", again.Digest, got.Digest)
	}
	if err := ValidateResult(got); err != nil {
		t.Fatalf("ValidateResult() = %v", err)
	}
}

func TestValidateResultRejectsDigestAndOrderingTampering(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	checker, err := New(scriptedQueries(kubectl, kubeconfig, safeResponses("k8s-3")))
	if err != nil {
		t.Fatal(err)
	}
	result, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	result.Digest = "sha256:" + strings.Repeat("f", 64)
	if !errors.Is(ValidateResult(result), ErrInvalidResult) {
		t.Fatalf("ValidateResult(digest tamper) = %v", ValidateResult(result))
	}

	checker, _ = New(scriptedQueries(kubectl, kubeconfig, safeResponses("k8s-3")))
	result, err = checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	result.Findings = []Finding{{Code: "B", Severity: "BLOCKER", Resource: "z", Message: "b"}, {Code: "A", Severity: "BLOCKER", Resource: "a", Message: "a"}}
	result.Safe = false
	if !errors.Is(ValidateResult(result), ErrInvalidResult) {
		t.Fatalf("ValidateResult(order tamper) = %v", ValidateResult(result))
	}
}

func TestCheckReportsMissingBootIDWithoutInventingIt(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := safeResponses("k8s-3")
	responses[0] = list("NodeList", "v1", `{"metadata":{"name":"k8s-3","uid":"node-3","labels":{"node-role.kubernetes.io/worker":""}},"spec":{"unschedulable":false},"status":{"conditions":[{"type":"Ready","status":"True"}],"nodeInfo":{}}}`)
	checker, _ := New(scriptedQueries(kubectl, kubeconfig, responses))

	got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Snapshot.TargetNode.BootID != "" {
		t.Fatalf("invented bootID %q", got.Snapshot.TargetNode.BootID)
	}
	assertFindingCodes(t, got.Findings, FindingNodeBootIDMissing)
	if !got.Safe {
		t.Fatalf("bootID absence is observable for stop preflight and should be gated by a future restart caller: %#v", got)
	}
}

func TestCheckAcceptsKubectlGenericListEnvelope(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := safeResponses("k8s-3")
	for index, response := range responses {
		responses[index] = strings.Replace(response, `"kind":"`+closedQueries[index].kind+`"`, `"kind":"List"`, 1)
	}
	checker, err := New(scriptedQueries(kubectl, kubeconfig, responses))
	if err != nil {
		t.Fatal(err)
	}
	result, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatalf("Check(generic List) error = %v", err)
	}
	if !result.Safe || result.Snapshot.TargetNode.Name != "k8s-3" {
		t.Fatalf("generic List response was not safely decoded: %#v", result)
	}
	checkerRunner := checker.runner.(*testkit.ScriptedRunner)
	checkerRunner.AssertDone(t)
}

func TestBootIDParticipatesInSnapshotDigestAndIsBounded(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	beforeResponses := safeResponses("k8s-3")
	beforeChecker, _ := New(scriptedQueries(kubectl, kubeconfig, beforeResponses))
	before, err := beforeChecker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}

	afterResponses := safeResponses("k8s-3")
	afterResponses[0] = strings.Replace(afterResponses[0], "boot-before-3", "boot-after-3", 1)
	afterChecker, _ := New(scriptedQueries(kubectl, kubeconfig, afterResponses))
	after, err := afterChecker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if before.Digest == after.Digest || after.Snapshot.TargetNode.BootID != "boot-after-3" {
		t.Fatalf("bootID change was not bound: before=%#v after=%#v", before, after)
	}

	oversized := safeResponses("k8s-3")
	oversized[0] = strings.Replace(oversized[0], "boot-before-3", strings.Repeat("b", 257), 1)
	oversizedChecker, _ := New(scriptedQueries(kubectl, kubeconfig, oversized))
	blocked, err := oversizedChecker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if !errors.Is(err, ErrInvalidResponse) || blocked.Safe || blocked.Snapshot.Complete {
		t.Fatalf("oversized bootID did not fail closed: result=%#v err=%v", blocked, err)
	}
}

func TestCheckBlocksStaticBareHostPathAndEmptyDirPods(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := safeResponses("k8s-3")
	responses[1] = list("PodList", "v1", `
      {"metadata":{"name":"static-api","namespace":"kube-system","uid":"p1","annotations":{"kubernetes.io/config.mirror":"x"}},"spec":{"nodeName":"k8s-3","containers":[{"name":"api"}],"volumes":[]},"status":{"phase":"Running"}},
      {"metadata":{"name":"bare","namespace":"default","uid":"p2"},"spec":{"nodeName":"k8s-3","containers":[{"name":"app"}],"volumes":[]},"status":{"phase":"Running"}},
      {"metadata":{"name":"host","namespace":"default","uid":"p3","ownerReferences":[{"kind":"ReplicaSet","name":"host-rs","controller":true}]},"spec":{"nodeName":"k8s-3","containers":[{"name":"app"}],"volumes":[{"name":"host","hostPath":{"path":"/data"}}]},"status":{"phase":"Running"}},
      {"metadata":{"name":"scratch","namespace":"default","uid":"p4","ownerReferences":[{"kind":"Job","name":"scratch-job","controller":true}]},"spec":{"nodeName":"k8s-3","containers":[{"name":"job"}],"volumes":[{"name":"scratch","emptyDir":{}}]},"status":{"phase":"Running"}}`)
	checker, _ := New(scriptedQueries(kubectl, kubeconfig, responses))

	got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Safe {
		t.Fatal("unsafe pods were reported safe")
	}
	assertFindingCodes(t, got.Findings,
		FindingStaticPod,
		FindingBarePod,
		FindingHostPath,
		FindingEmptyDir,
		FindingSchedulingUnproven,
	)
	if len(got.Snapshot.TargetPods) != 4 {
		t.Fatalf("target pod count = %d", len(got.Snapshot.TargetPods))
	}
}

func TestCheckAllowsOnlyKnownKubesprayInfrastructureHostPathPods(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := safeResponses("k8s-3")
	responses[1] = list("PodList", "v1", `
      {"metadata":{"name":"cilium-abc","namespace":"kube-system","uid":"p1","ownerReferences":[{"kind":"DaemonSet","name":"cilium","controller":true}]},"spec":{"nodeName":"k8s-3","volumes":[{"name":"run","hostPath":{"path":"/var/run/cilium"}},{"name":"tmp","emptyDir":{}}]},"status":{"phase":"Running"}},
      {"metadata":{"name":"cilium-envoy-abc","namespace":"kube-system","uid":"p2","ownerReferences":[{"kind":"DaemonSet","name":"cilium-envoy","controller":true}]},"spec":{"nodeName":"k8s-3","volumes":[{"name":"sock","hostPath":{"path":"/var/run/cilium/envoy/sockets"}}]},"status":{"phase":"Running"}},
      {"metadata":{"name":"nginx-proxy-k8s-3","namespace":"kube-system","uid":"p3","ownerReferences":[{"kind":"Node","name":"k8s-3","controller":true}]},"spec":{"nodeName":"k8s-3","volumes":[{"name":"nginx","hostPath":{"path":"/etc/nginx"}}]},"status":{"phase":"Running"}}`)
	checker, _ := New(scriptedQueries(kubectl, kubeconfig, responses))

	got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Safe || len(got.Findings) != 0 {
		t.Fatalf("known Kubespray infrastructure was blocked: %#v", got)
	}
}

func TestCheckBlocksLocalStorageNodeAffinityAndAttachment(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := safeResponses("k8s-3")
	responses[1] = list("PodList", "v1", `{"metadata":{"name":"db","namespace":"data","uid":"pod-db","labels":{"app":"db"},"ownerReferences":[{"kind":"StatefulSet","name":"db","controller":true}]},"spec":{"nodeName":"k8s-3","containers":[{"name":"db"}],"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"db-data"}}]},"status":{"phase":"Running"}}`)
	responses[4] = list("PersistentVolumeClaimList", "v1", `{"metadata":{"name":"db-data","namespace":"data","uid":"pvc-db"},"spec":{"volumeName":"pv-db","storageClassName":"local-lvm"},"status":{"phase":"Bound"}}`)
	responses[3] = list("PersistentVolumeList", "v1", `{"metadata":{"name":"pv-db","uid":"pv-uid"},"spec":{"storageClassName":"local-lvm","local":{"path":"/var/openebs/db"},"nodeAffinity":{"required":{"nodeSelectorTerms":[{"matchExpressions":[{"key":"kubernetes.io/hostname","operator":"In","values":["k8s-3"]}]}]}}},"status":{"phase":"Bound"}}`)
	responses[5] = list("StorageClassList", "storage.k8s.io/v1", `{"metadata":{"name":"local-lvm","uid":"sc-local"},"provisioner":"local.csi.openebs.io","volumeBindingMode":"WaitForFirstConsumer"}`)
	responses[6] = list("VolumeAttachmentList", "storage.k8s.io/v1", `{"metadata":{"name":"va-db","uid":"va-uid"},"spec":{"nodeName":"k8s-3","source":{"persistentVolumeName":"pv-db"}},"status":{"attached":true}}`)
	checker, _ := New(scriptedQueries(kubectl, kubeconfig, responses))

	got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Safe {
		t.Fatal("local storage was reported safe")
	}
	assertFindingCodes(t, got.Findings,
		FindingLocalPersistentVolume,
		FindingPersistentVolumeNodeAffinity,
		FindingLocalStorageClass,
		FindingVolumeAttachment,
		FindingSchedulingUnproven,
	)
	if len(got.Snapshot.PersistentVolumes) != 1 || got.Snapshot.PersistentVolumes[0].Name != "pv-db" {
		t.Fatalf("unexpected persistent volume snapshot: %#v", got.Snapshot.PersistentVolumes)
	}
}

func TestCheckBlocksPDBWithNoAllowedDisruptions(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := safeResponses("k8s-3")
	responses[1] = list("PodList", "v1", `{"metadata":{"name":"api","namespace":"default","uid":"pod-api","labels":{"app":"api"},"ownerReferences":[{"kind":"ReplicaSet","name":"api-rs","controller":true}]},"spec":{"nodeName":"k8s-3","containers":[{"name":"api"}],"volumes":[]},"status":{"phase":"Running"}}`)
	responses[2] = list("PodDisruptionBudgetList", "policy/v1", `{"metadata":{"name":"api-pdb","namespace":"default","uid":"pdb-api","generation":2},"spec":{"selector":{"matchLabels":{"app":"api"}}},"status":{"observedGeneration":2,"disruptionsAllowed":0,"currentHealthy":1,"desiredHealthy":1,"expectedPods":1}}`)
	checker, _ := New(scriptedQueries(kubectl, kubeconfig, responses))

	got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Safe {
		t.Fatal("PDB-blocked workload was reported safe")
	}
	assertFindingCodes(t, got.Findings, FindingPDBDisruptionDenied, FindingSchedulingUnproven)
}

func TestCheckFailsClosedWhenSchedulingCannotBeSimulated(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := safeResponses("k8s-3")
	responses[1] = list("PodList", "v1", `{"metadata":{"name":"api","namespace":"default","uid":"pod-api","labels":{"app":"api"},"ownerReferences":[{"kind":"ReplicaSet","name":"api-rs","controller":true}]},"spec":{"nodeName":"k8s-3","nodeSelector":{"pool":"workers"},"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchExpressions":[{"key":"zone","operator":"In","values":["a"]}]}]}}},"containers":[{"name":"api","resources":{"requests":{"cpu":"1","memory":"1Gi"}}}],"volumes":[]},"status":{"phase":"Running"}}`)
	checker, _ := New(scriptedQueries(kubectl, kubeconfig, responses))

	got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Safe {
		t.Fatal("unproven scheduling was reported safe")
	}
	assertFindingCodes(t, got.Findings, FindingPodSchedulingConstraints, FindingSchedulingUnproven)
}

func TestCheckProvesSimpleReschedulingWithCapacity(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := schedulingProofResponses("k8s-3")
	responses[1] = list("PodList", "v1", `
      {"metadata":{"name":"api","namespace":"default","uid":"pod-api","labels":{"app":"api"},"ownerReferences":[{"kind":"ReplicaSet","name":"api-rs","controller":true}]},"spec":{"nodeName":"k8s-3","containers":[{"name":"api","resources":{"requests":{"cpu":"100m","memory":"64Mi"}}}],"volumes":[]},"status":{"phase":"Running"}}`)
	checker, _ := New(scriptedQueries(kubectl, kubeconfig, responses))

	got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Safe || !got.Snapshot.Complete {
		t.Fatalf("simple movable workload was not proven safe: %#v", got)
	}
	assertFindingCodes(t, got.Findings)
}

func TestCheckKeepsNodeSelectorWithoutMatchingCapacityTargetBlocked(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	responses := schedulingProofResponses("k8s-3")
	responses[1] = list("PodList", "v1", `
      {"metadata":{"name":"api","namespace":"default","uid":"pod-api","labels":{"app":"api"},"ownerReferences":[{"kind":"ReplicaSet","name":"api-rs","controller":true}]},"spec":{"nodeName":"k8s-3","nodeSelector":{"pool":"missing"},"containers":[{"name":"api","resources":{"requests":{"cpu":"100m","memory":"64Mi"}}}],"volumes":[]},"status":{"phase":"Running"}}`)
	checker, _ := New(scriptedQueries(kubectl, kubeconfig, responses))

	got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Safe {
		t.Fatalf("selector with no matching alternate node was reported safe: %#v", got)
	}
	assertFindingCodes(t, got.Findings, FindingPodSchedulingConstraints, FindingSchedulingUnproven)
}

func TestCheckFailsClosedOnIncompleteOrInvalidData(t *testing.T) {
	t.Run("query failure", func(t *testing.T) {
		kubectl, kubeconfig := fixturePaths(t)
		command := expectedCommands(kubectl, kubeconfig)[0]
		script := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 1}, errors.New("denied"))))
		checker, _ := New(script)
		got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
		if !errors.Is(err, ErrQueryFailed) || got.Safe || got.Snapshot.Complete {
			t.Fatalf("got result=%#v err=%v", got, err)
		}
		assertFindingCodes(t, got.Findings, FindingQueryFailed)
		script.AssertDone(t)
	})

	t.Run("truncated output", func(t *testing.T) {
		kubectl, kubeconfig := fixturePaths(t)
		command := expectedCommands(kubectl, kubeconfig)[0]
		script := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0, Stdout: `{}`, StdoutTruncated: true}, nil)))
		checker, _ := New(script)
		got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
		if !errors.Is(err, ErrOutputLimitExceeded) || got.Safe {
			t.Fatalf("got result=%#v err=%v", got, err)
		}
		assertFindingCodes(t, got.Findings, FindingOutputLimitExceeded)
	})

	t.Run("duplicate key", func(t *testing.T) {
		kubectl, kubeconfig := fixturePaths(t)
		command := expectedCommands(kubectl, kubeconfig)[0]
		bad := `{"apiVersion":"v1","kind":"NodeList","items":[],"items":[]}`
		script := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0, Stdout: bad}, nil)))
		checker, _ := New(script)
		got, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig, "k8s-3"))
		if !errors.Is(err, ErrInvalidResponse) || got.Safe {
			t.Fatalf("got result=%#v err=%v", got, err)
		}
		assertFindingCodes(t, got.Findings, FindingInvalidResponse)
	})
}

func TestCheckValidatesRequestBeforeRunningCommands(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	checker, _ := New(testkit.NewScriptedRunner())
	tests := []struct {
		name string
		edit func(*Request)
		want error
	}{
		{name: "relative kubectl", edit: func(r *Request) { r.KubectlExecutable = "kubectl" }, want: ErrInvalidKubectlPath},
		{name: "missing kubeconfig", edit: func(r *Request) { r.Kubeconfig = filepath.Join(t.TempDir(), "missing") }, want: ErrInvalidKubeconfigPath},
		{name: "invalid node", edit: func(r *Request) { r.Node = "k8s-3;delete" }, want: ErrInvalidNode},
		{name: "invalid timeout", edit: func(r *Request) { r.Timeout = 0 }, want: ErrInvalidTimeout},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := validRequest(kubectl, kubeconfig, "k8s-3")
			test.edit(&request)
			got, err := checker.Check(context.Background(), request)
			if !errors.Is(err, test.want) || got.Safe {
				t.Fatalf("got result=%#v err=%v, want %v", got, err, test.want)
			}
		})
	}
}

func safeResponses(node string) []string {
	return []string{
		list("NodeList", "v1", `{"metadata":{"name":"`+node+`","uid":"node-3","labels":{"node-role.kubernetes.io/worker":""}},"spec":{"unschedulable":false},"status":{"conditions":[{"type":"Ready","status":"True"}],"nodeInfo":{"bootID":"boot-before-3"}}}`),
		list("PodList", "v1", ""),
		list("PodDisruptionBudgetList", "policy/v1", ""),
		list("PersistentVolumeList", "v1", ""),
		list("PersistentVolumeClaimList", "v1", ""),
		list("StorageClassList", "storage.k8s.io/v1", ""),
		list("VolumeAttachmentList", "storage.k8s.io/v1", ""),
	}
}

func schedulingProofResponses(node string) []string {
	return []string{
		list("NodeList", "v1", `
      {"metadata":{"name":"k8s-3","uid":"node-3","labels":{"node-role.kubernetes.io/worker":"","kubernetes.io/os":"linux","kubernetes.io/hostname":"k8s-3"}},"spec":{"unschedulable":false,"taints":[]},"status":{"conditions":[{"type":"Ready","status":"True"}],"nodeInfo":{"bootID":"boot-before-3"},"allocatable":{"cpu":"5400m","memory":"7Gi","ephemeral-storage":"50Gi","pods":"110"}}},
      {"metadata":{"name":"k8s-4","uid":"node-4","labels":{"node-role.kubernetes.io/worker":"","kubernetes.io/os":"linux","kubernetes.io/hostname":"k8s-4"}},"spec":{"unschedulable":false,"taints":[]},"status":{"conditions":[{"type":"Ready","status":"True"}],"nodeInfo":{"bootID":"boot-before-4"},"allocatable":{"cpu":"5400m","memory":"7Gi","ephemeral-storage":"50Gi","pods":"110"}}}`),
		list("PodList", "v1", ""),
		list("PodDisruptionBudgetList", "policy/v1", ""),
		list("PersistentVolumeList", "v1", ""),
		list("PersistentVolumeClaimList", "v1", ""),
		list("StorageClassList", "storage.k8s.io/v1", ""),
		list("VolumeAttachmentList", "storage.k8s.io/v1", ""),
	}
}

func list(kind, apiVersion, items string) string {
	return `{"apiVersion":"` + apiVersion + `","kind":"` + kind + `","items":[` + items + `]}`
}

func fixturePaths(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	kubectl := filepath.Join(canonical, "kubectl")
	if err := os.WriteFile(kubectl, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	kubeconfig := filepath.Join(canonical, "admin.conf")
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	return kubectl, kubeconfig
}

func validRequest(kubectl, kubeconfig, node string) Request {
	return Request{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: node, Timeout: time.Minute}
}

func scriptedQueries(kubectl, kubeconfig string, responses []string) *testkit.ScriptedRunner {
	commands := expectedCommands(kubectl, kubeconfig)
	expectations := make([]testkit.CommandExpectation, 0, len(commands))
	for i, command := range commands {
		expectations = append(expectations, testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0, Stdout: responses[i]}, nil)))
	}
	return testkit.NewScriptedRunner(expectations...)
}

func expectedCommands(kubectl, kubeconfig string) []runner.Command {
	resources := []struct {
		name  string
		allNS bool
	}{
		{name: "nodes"},
		{name: "pods", allNS: true},
		{name: "poddisruptionbudgets.policy", allNS: true},
		{name: "persistentvolumes"},
		{name: "persistentvolumeclaims", allNS: true},
		{name: "storageclasses.storage.k8s.io"},
		{name: "volumeattachments.storage.k8s.io"},
	}
	commands := make([]runner.Command, 0, len(resources))
	for _, resource := range resources {
		args := []string{"--kubeconfig", kubeconfig, "get", resource.name}
		if resource.allNS {
			args = append(args, "--all-namespaces")
		}
		args = append(args, "-o", "json")
		commands = append(commands, runner.Command{
			Executable: kubectl,
			Args:       args,
			Env:        []string{}, CleanEnv: true,
			RequireAbsoluteExecutable: true,
			MaxOutputBytes:            MaxOutputBytes,
		})
	}
	return commands
}

func assertFindingCodes(t *testing.T, findings []Finding, want ...string) {
	t.Helper()
	seen := make(map[string]bool, len(findings))
	for _, finding := range findings {
		seen[finding.Code] = true
	}
	for _, code := range want {
		if !seen[code] {
			t.Errorf("missing finding %s in %#v", code, findings)
		}
	}
}
