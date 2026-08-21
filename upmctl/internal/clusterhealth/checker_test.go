package clusterhealth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

type checkerRunner struct {
	results map[string]runner.Result
	seen    []runner.Command
}

func (r *checkerRunner) Run(_ context.Context, command runner.Command) (runner.Result, error) {
	r.seen = append(r.seen, command)
	key := command.Executable + " " + fmt.Sprint(command.Args)
	result, ok := r.results[key]
	if !ok {
		return runner.Result{Started: false, ExitCode: -1}, fmt.Errorf("unexpected command %s", key)
	}
	return result, nil
}

func checkerFixture(t *testing.T) (string, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("canonicalize fixture directory: %v", err)
	}
	kubectl := filepath.Join(dir, "kubectl")
	kubeconfig := filepath.Join(dir, "admin.conf")
	if err := os.WriteFile(kubectl, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	return kubectl, kubeconfig
}

func podListJSON() string {
	return `{"apiVersion":"v1","kind":"PodList","items":[
{"metadata":{"name":"cilium-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-apiserver-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-apiserver"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-controller-manager-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-controller"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-scheduler-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-scheduler"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"cilium-k8s-2","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"k8s-2"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-k8s-2","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-2"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"cilium-k8s-3","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"k8s-3"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-k8s-3","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-3"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}
]}`
}

func endpointJSON() string {
	return `{"apiVersion":"v1","kind":"Endpoints","subsets":[{"addresses":[{"ip":"10.96.0.10"}]}]}`
}

func readyzOutput(etcdLine string) string {
	return "[+]ping ok\n" + etcdLine + "\n[+]informer-sync ok\nreadyz check passed\n"
}

func TestCheckNodeRequiresOnlyBoundReadOnlyKubectlAndReportsHealthy(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	nodePods := `{"apiVersion":"v1","kind":"PodList","items":[
{"metadata":{"name":"cilium-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}
]}`
	checkerRun := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A --field-selector spec.nodeName=k8s-1 -o json]": {Started: true, ExitCode: 0, Stdout: nodePods},
	}}
	result, err := New(checkerRun)
	if err != nil {
		t.Fatal(err)
	}
	checked, checkErr := result.CheckNode(context.Background(), NodeRequest{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-1", CriticalDaemonSets: []string{"cilium", "kube-proxy"}, Timeout: time.Second})
	if checkErr != nil || !checked.Complete || !checked.CNIHealthy || !checked.CriticalDaemonSetsHealthy {
		t.Fatalf("healthy check = %#v err=%v", checked, checkErr)
	}
	if len(checkerRun.seen) != 1 || checkerRun.seen[0].Executable != kubectl || !checkerRun.seen[0].CleanEnv || len(checkerRun.seen[0].Env) != 0 {
		t.Fatalf("command boundary = %#v", checkerRun.seen)
	}
}

func TestCheckNodeReportsNonTerminatingUnhealthyPod(t *testing.T) {
	tests := []struct {
		name       string
		metadata   string
		status     string
		wantHealth bool
	}{
		{name: "failed", metadata: `{"name":"workload","namespace":"default"}`, status: `{"phase":"Failed"}`},
		{name: "unknown", metadata: `{"name":"workload","namespace":"default"}`, status: `{"phase":"Unknown"}`},
		{name: "pending", metadata: `{"name":"workload","namespace":"default"}`, status: `{"phase":"Pending"}`},
		{name: "empty phase", metadata: `{"name":"workload","namespace":"default"}`, status: `{}`},
		{name: "running without ready", metadata: `{"name":"workload","namespace":"default"}`, status: `{"phase":"Running"}`},
		{name: "running ready false", metadata: `{"name":"workload","namespace":"default"}`, status: `{"phase":"Running","conditions":[{"type":"Ready","status":"False"}]}`},
		{name: "succeeded is healthy", metadata: `{"name":"workload","namespace":"default"}`, status: `{"phase":"Succeeded"}`, wantHealth: true},
		{name: "terminating pending is ignored", metadata: `{"name":"workload","namespace":"default","deletionTimestamp":"2026-08-21T00:00:00Z"}`, status: `{"phase":"Pending"}`, wantHealth: true},
		{name: "running static mirror without ready is healthy", metadata: `{"name":"workload","namespace":"default","annotations":{"kubernetes.io/config.mirror":"mirror-workload"}}`, status: `{"phase":"Running"}`, wantHealth: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			kubectl, kubeconfig := checkerFixture(t)
			nodePods := fmt.Sprintf(`{"apiVersion":"v1","kind":"PodList","items":[
{"metadata":{"name":"cilium-k8s-2","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"k8s-2"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-k8s-2","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-2"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":%s,"spec":{"nodeName":"k8s-2"},"status":%s}
]}`, test.metadata, test.status)
			checkerRun := &checkerRunner{results: map[string]runner.Result{
				kubectl + " [--kubeconfig " + kubeconfig + " get pods -A --field-selector spec.nodeName=k8s-2 -o json]": {Started: true, ExitCode: 0, Stdout: nodePods},
			}}
			checker, err := New(checkerRun)
			if err != nil {
				t.Fatal(err)
			}
			result, checkErr := checker.CheckNode(context.Background(), NodeRequest{
				KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-2",
				CriticalDaemonSets: []string{"cilium", "kube-proxy"}, Timeout: time.Second,
			})
			if checkErr != nil {
				t.Fatalf("CheckNode() error = %v", checkErr)
			}
			found := false
			for _, finding := range result.Findings {
				if finding.Code == PodNotHealthy && finding.Resource == "default/workload" {
					found = true
					break
				}
			}
			if test.wantHealth {
				if !result.Complete || !result.NodesHealthy || found {
					t.Fatalf("CheckNode() = %#v, want healthy ignored/special Pod", result)
				}
				return
			}
			if result.Complete || result.NodesHealthy || !found {
				t.Fatalf("CheckNode() = %#v, want PodNotHealthy", result)
			}
		})
	}
}

func TestCheckNodeRequiresConfiguredStaticMirrorPods(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	nodePods := `{"apiVersion":"v1","kind":"PodList","items":[
{"metadata":{"name":"cilium-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}
]}`
	checkerRun := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A --field-selector spec.nodeName=k8s-1 -o json]": {Started: true, ExitCode: 0, Stdout: nodePods},
	}}
	checker, err := New(checkerRun)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckNode(context.Background(), NodeRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-1",
		CriticalDaemonSets: []string{"cilium", "kube-proxy"},
		RequiredStaticPods: []string{"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler"},
		Timeout:            time.Second,
	})
	if checkErr != nil {
		t.Fatalf("CheckNode() error = %v", checkErr)
	}
	if result.Complete || result.NodesHealthy {
		t.Fatalf("CheckNode() = %#v, want missing static Pods to block", result)
	}
	missing := map[string]bool{}
	for _, finding := range result.Findings {
		if finding.Code == StaticPodMissing {
			missing[finding.Resource] = true
		}
	}
	for _, name := range []string{"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler"} {
		if !missing[name] {
			t.Fatalf("missing %s finding: %#v", name, result.Findings)
		}
	}
}

func TestCheckNodeReportsUnhealthyRequiredStaticMirrorPod(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	nodePods := `{"apiVersion":"v1","kind":"PodList","items":[
{"metadata":{"name":"cilium-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"etcd-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-etcd"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-apiserver-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-apiserver"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Pending"}},
{"metadata":{"name":"kube-controller-manager-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-controller"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-scheduler-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-scheduler"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}}
]}`
	checkerRun := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A --field-selector spec.nodeName=k8s-1 -o json]": {Started: true, ExitCode: 0, Stdout: nodePods},
	}}
	checker, err := New(checkerRun)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckNode(context.Background(), NodeRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-1",
		CriticalDaemonSets: []string{"cilium", "kube-proxy"},
		RequiredStaticPods: []string{"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler"},
		Timeout:            time.Second,
	})
	if checkErr != nil {
		t.Fatalf("CheckNode() error = %v", checkErr)
	}
	for _, finding := range result.Findings {
		if finding.Code == StaticPodNotReady && finding.Resource == "kube-apiserver" {
			return
		}
	}
	t.Fatalf("StaticPodNotReady finding missing: %#v", result.Findings)
}

func TestCheckNodeAcceptsHealthyRequiredStaticMirrorPodsWithoutReadyCondition(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	nodePods := `{"apiVersion":"v1","kind":"PodList","items":[
{"metadata":{"name":"cilium-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"etcd-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-etcd"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-apiserver-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-apiserver"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-controller-manager-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-controller"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-scheduler-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-scheduler"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}}
]}`
	checkerRun := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A --field-selector spec.nodeName=k8s-1 -o json]": {Started: true, ExitCode: 0, Stdout: nodePods},
	}}
	checker, err := New(checkerRun)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckNode(context.Background(), NodeRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-1",
		CriticalDaemonSets: []string{"cilium", "kube-proxy"},
		RequiredStaticPods: []string{"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler"},
		Timeout:            time.Second,
	})
	if checkErr != nil || !result.Complete || !result.NodesHealthy {
		t.Fatalf("healthy static mirror Pods = %#v err=%v", result, checkErr)
	}
}

func TestCheckNodeRequiresEtcdReadyzWhenRequested(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	nodePods := `{"apiVersion":"v1","kind":"PodList","items":[
{"metadata":{"name":"cilium-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"cilium"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-proxy-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}},
{"metadata":{"name":"kube-apiserver-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-apiserver"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-controller-manager-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-controller"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
{"metadata":{"name":"kube-scheduler-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-scheduler"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}}
]}`
	checkerRun := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A --field-selector spec.nodeName=k8s-1 -o json]": {Started: true, ExitCode: 0, Stdout: nodePods},
		kubectl + " [--kubeconfig " + kubeconfig + " get --raw=/readyz?verbose]":                                {Started: true, ExitCode: 0, Stdout: readyzOutput("[-]etcd failed: reason withheld")},
	}}
	checker, err := New(checkerRun)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckNode(context.Background(), NodeRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-1",
		CriticalDaemonSets: []string{"cilium", "kube-proxy"},
		RequiredStaticPods: RequiredM1StaticPodsForNode("k8s-1"),
		RequireEtcdReadyz:  true,
		Timeout:            time.Second,
	})
	if checkErr != nil {
		t.Fatalf("CheckNode() error = %v", checkErr)
	}
	if result.Complete || result.NodesHealthy {
		t.Fatalf("CheckNode() = %#v, want unhealthy etcd readyz to block", result)
	}
	for _, finding := range result.Findings {
		if finding.Code == EtcdUnavailable && finding.Resource == "etcd" {
			return
		}
	}
	t.Fatalf("etcd readiness finding missing: %#v", result.Findings)
}

func TestCheckClusterReportsMissingCNIAndDNS(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	pods := `{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"kube-proxy-k8s-1","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet","name":"kube-proxy"}]},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}]}`
	checkerRun := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A -o json]":                           {Started: true, ExitCode: 0, Stdout: pods},
		kubectl + " [--kubeconfig " + kubeconfig + " get --raw=/readyz?verbose]":                     {Started: true, ExitCode: 0, Stdout: readyzOutput("[+]etcd ok")},
		kubectl + " [--kubeconfig " + kubeconfig + " get endpoints kube-dns -n kube-system -o json]": {Started: true, ExitCode: 0, Stdout: `{"subsets":[]}`},
	}}
	checker, _ := New(checkerRun)
	result, err := checker.CheckCluster(context.Background(), ClusterRequest{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium", "kube-proxy"}, Timeout: time.Second})
	if err != nil || result.Complete || result.CNIHealthy || result.DNSHealthy {
		t.Fatalf("unhealthy check = %#v err=%v", result, err)
	}
	want := []string{CNIPodMissing, DaemonSetMissing, DNSUnavailable}
	for _, code := range want {
		found := false
		for _, finding := range result.Findings {
			if finding.Code == code {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("finding %s missing: %#v", code, result.Findings)
		}
	}
}

func TestCheckClusterFallsBackToCorednsServiceName(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	runnerFixture := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A -o json]":                           {Started: true, ExitCode: 0, Stdout: podListJSON()},
		kubectl + " [--kubeconfig " + kubeconfig + " get --raw=/readyz?verbose]":                     {Started: true, ExitCode: 0, Stdout: readyzOutput("[+]etcd ok")},
		kubectl + " [--kubeconfig " + kubeconfig + " get endpoints kube-dns -n kube-system -o json]": {Started: true, ExitCode: 1},
		kubectl + " [--kubeconfig " + kubeconfig + " get endpoints coredns -n kube-system -o json]":  {Started: true, ExitCode: 0, Stdout: endpointJSON()},
	}}
	checker, err := New(runnerFixture)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckCluster(context.Background(), ClusterRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig,
		Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium", "kube-proxy"}, Timeout: time.Second,
	})
	if checkErr != nil || !result.Complete || !result.NodesHealthy || !result.DNSHealthy {
		t.Fatalf("coredns fallback = %#v err=%v", result, checkErr)
	}
	if len(runnerFixture.seen) != 4 || runnerFixture.seen[3].Args[4] != "coredns" {
		t.Fatalf("DNS fallback commands = %#v", runnerFixture.seen)
	}
}

func TestDecodeEtcdReadyz(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		healthy bool
		wantErr bool
	}{
		{name: "healthy", output: readyzOutput("[+]etcd ok"), healthy: true},
		{name: "unhealthy", output: readyzOutput("[-]etcd failed: reason withheld")},
		{name: "missing etcd check", output: "[+]ping ok\nreadyz check passed\n", wantErr: true},
		{name: "invalid bytes", output: "[+]etcd ok\x00\n", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			healthy, err := decodeEtcdReadyz(test.output)
			if healthy != test.healthy || (err != nil) != test.wantErr {
				t.Fatalf("decodeEtcdReadyz() healthy=%v err=%v", healthy, err)
			}
		})
	}
}

func TestCheckClusterAcceptsRunningStaticMirrorPodsWithoutReadyCondition(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	pods := strings.TrimSuffix(podListJSON(), "]}") + `,
{"metadata":{"name":"nginx-proxy-k8s-2","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-nginx-2"}},"spec":{"nodeName":"k8s-2"},"status":{"phase":"Running"}},
{"metadata":{"name":"nginx-proxy-k8s-3","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-nginx-3"}},"spec":{"nodeName":"k8s-3"},"status":{"phase":"Running"}}
]}`
	runnerFixture := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A -o json]":                           {Started: true, ExitCode: 0, Stdout: pods},
		kubectl + " [--kubeconfig " + kubeconfig + " get --raw=/readyz?verbose]":                     {Started: true, ExitCode: 0, Stdout: readyzOutput("[+]etcd ok")},
		kubectl + " [--kubeconfig " + kubeconfig + " get endpoints kube-dns -n kube-system -o json]": {Started: true, ExitCode: 0, Stdout: endpointJSON()},
	}}
	checker, err := New(runnerFixture)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckCluster(context.Background(), ClusterRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig,
		Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium", "kube-proxy"}, Timeout: time.Second,
	})
	if checkErr != nil || !result.Complete || !result.NodesHealthy {
		t.Fatalf("static mirror pods without Ready condition = %#v err=%v", result, checkErr)
	}
	for _, finding := range result.Findings {
		if finding.Code == PodNotHealthy {
			t.Fatalf("static mirror pod was reported unhealthy: %#v", result.Findings)
		}
	}
}

func TestCheckClusterAcceptsHostEtcdWithoutMirrorPod(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	runnerFixture := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A -o json]":                           {Started: true, ExitCode: 0, Stdout: podListJSON()},
		kubectl + " [--kubeconfig " + kubeconfig + " get --raw=/readyz?verbose]":                     {Started: true, ExitCode: 0, Stdout: readyzOutput("[+]etcd ok")},
		kubectl + " [--kubeconfig " + kubeconfig + " get endpoints kube-dns -n kube-system -o json]": {Started: true, ExitCode: 0, Stdout: endpointJSON()},
	}}
	checker, err := New(runnerFixture)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckCluster(context.Background(), ClusterRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig,
		Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium", "kube-proxy"}, Timeout: time.Second,
	})
	if checkErr != nil {
		t.Fatalf("CheckCluster() error = %v", checkErr)
	}
	if !result.Complete || !result.NodesHealthy {
		t.Fatalf("CheckCluster() = %#v, want host etcd without mirror Pod to pass", result)
	}
	for _, finding := range result.Findings {
		if finding.Code == StaticPodMissing && finding.Resource == "etcd" {
			t.Fatalf("host etcd was incorrectly required as a mirror Pod: %#v", result.Findings)
		}
	}
}

func TestCheckClusterRejectsUnhealthyEtcdReadyz(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	runnerFixture := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A -o json]":                           {Started: true, ExitCode: 0, Stdout: podListJSON()},
		kubectl + " [--kubeconfig " + kubeconfig + " get --raw=/readyz?verbose]":                     {Started: true, ExitCode: 0, Stdout: readyzOutput("[-]etcd failed: reason withheld")},
		kubectl + " [--kubeconfig " + kubeconfig + " get endpoints kube-dns -n kube-system -o json]": {Started: true, ExitCode: 0, Stdout: endpointJSON()},
	}}
	checker, err := New(runnerFixture)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckCluster(context.Background(), ClusterRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig,
		Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium", "kube-proxy"}, Timeout: time.Second,
	})
	if checkErr != nil {
		t.Fatalf("CheckCluster() error = %v", checkErr)
	}
	if result.Complete || result.NodesHealthy {
		t.Fatalf("CheckCluster() = %#v, want unhealthy etcd readyz to block", result)
	}
	for _, finding := range result.Findings {
		if finding.Code == EtcdUnavailable && finding.Resource == "etcd" {
			return
		}
	}
	t.Fatalf("etcd readiness finding missing: %#v", result.Findings)
}

func TestCheckClusterRequiresControlPlaneStaticMirrorPods(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	missingAPIServer := `{"metadata":{"name":"kube-apiserver-k8s-1","namespace":"kube-system","annotations":{"kubernetes.io/config.mirror":"mirror-apiserver"}},"spec":{"nodeName":"k8s-1"},"status":{"phase":"Running"}},
`
	pods := strings.Replace(podListJSON(), missingAPIServer, "", 1)
	runnerFixture := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A -o json]":                           {Started: true, ExitCode: 0, Stdout: pods},
		kubectl + " [--kubeconfig " + kubeconfig + " get --raw=/readyz?verbose]":                     {Started: true, ExitCode: 0, Stdout: readyzOutput("[+]etcd ok")},
		kubectl + " [--kubeconfig " + kubeconfig + " get endpoints kube-dns -n kube-system -o json]": {Started: true, ExitCode: 0, Stdout: endpointJSON()},
	}}
	checker, err := New(runnerFixture)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckCluster(context.Background(), ClusterRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig,
		Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium", "kube-proxy"}, Timeout: time.Second,
	})
	if checkErr != nil {
		t.Fatalf("CheckCluster() error = %v", checkErr)
	}
	if result.Complete || result.NodesHealthy {
		t.Fatalf("CheckCluster() = %#v, want missing kube-apiserver mirror Pod to block", result)
	}
	for _, finding := range result.Findings {
		if finding.Code == StaticPodMissing && finding.Resource == "kube-apiserver" {
			return
		}
	}
	t.Fatalf("missing kube-apiserver finding: %#v", result.Findings)
}

func TestCheckClusterRejectsOrdinaryRunningPodWithoutReadyCondition(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	pods := strings.TrimSuffix(podListJSON(), "]}") + `,
{"metadata":{"name":"ordinary-workload","namespace":"default"},"spec":{"nodeName":"k8s-2"},"status":{"phase":"Running"}}
]}`
	runnerFixture := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A -o json]":                           {Started: true, ExitCode: 0, Stdout: pods},
		kubectl + " [--kubeconfig " + kubeconfig + " get --raw=/readyz?verbose]":                     {Started: true, ExitCode: 0, Stdout: readyzOutput("[+]etcd ok")},
		kubectl + " [--kubeconfig " + kubeconfig + " get endpoints kube-dns -n kube-system -o json]": {Started: true, ExitCode: 0, Stdout: endpointJSON()},
	}}
	checker, err := New(runnerFixture)
	if err != nil {
		t.Fatal(err)
	}
	result, checkErr := checker.CheckCluster(context.Background(), ClusterRequest{
		KubectlExecutable: kubectl, Kubeconfig: kubeconfig,
		Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium", "kube-proxy"}, Timeout: time.Second,
	})
	if checkErr != nil || result.Complete || result.NodesHealthy {
		t.Fatalf("ordinary running pod without Ready condition = %#v err=%v", result, checkErr)
	}
	found := false
	for _, finding := range result.Findings {
		if finding.Code == PodNotHealthy && finding.Resource == "default/ordinary-workload" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("ordinary unhealthy pod finding missing: %#v", result.Findings)
	}
}

func TestCheckClusterFailsClosedOnCommandFailureAndOutputLimit(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	checkerRun := &checkerRunner{results: map[string]runner.Result{
		kubectl + " [--kubeconfig " + kubeconfig + " get pods -A -o json]": {Started: true, ExitCode: 1},
	}}
	checker, _ := New(checkerRun)
	result, err := checker.CheckCluster(context.Background(), ClusterRequest{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium"}, Timeout: time.Second})
	if !errors.Is(err, ErrQueryFailed) || result.Complete || len(result.Findings) != 1 || result.Findings[0].Code != PodQueryFailed {
		t.Fatalf("query failure = %#v err=%v", result, err)
	}
	checkerRun.results[kubectl+" [--kubeconfig "+kubeconfig+" get pods -A -o json]"] = runner.Result{Started: true, ExitCode: 0, StdoutTruncated: true}
	result, err = checker.CheckCluster(context.Background(), ClusterRequest{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium"}, Timeout: time.Second})
	if !errors.Is(err, ErrOutputLimitExceeded) || len(result.Findings) != 1 || result.Findings[0].Code != PodQueryFailed {
		t.Fatalf("output limit = %#v err=%v", result, err)
	}
	checkerRun.results[kubectl+" [--kubeconfig "+kubeconfig+" get pods -A -o json]"] = runner.Result{Started: true, ExitCode: 0, Stdout: podListJSON()}
	checkerRun.results[kubectl+" [--kubeconfig "+kubeconfig+" get --raw=/readyz?verbose]"] = runner.Result{Started: true, ExitCode: 1}
	result, err = checker.CheckCluster(context.Background(), ClusterRequest{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Nodes: []string{"k8s-1", "k8s-2", "k8s-3"}, CriticalDaemonSets: []string{"cilium"}, Timeout: time.Second})
	if !errors.Is(err, ErrQueryFailed) || len(result.Findings) != 1 || result.Findings[0].Code != EtcdQueryFailed {
		t.Fatalf("etcd query failure = %#v err=%v", result, err)
	}
}

func TestCheckerRejectsUnsafeArguments(t *testing.T) {
	kubectl, kubeconfig := checkerFixture(t)
	checker, _ := New(&checkerRunner{})
	if _, err := checker.CheckNode(context.Background(), NodeRequest{KubectlExecutable: "kubectl", Kubeconfig: kubeconfig, Node: "k8s-1", CriticalDaemonSets: []string{"cilium"}, Timeout: time.Second}); !errors.Is(err, ErrInvalidKubectlPath) {
		t.Fatalf("relative kubectl err=%v", err)
	}
	if _, err := checker.CheckNode(context.Background(), NodeRequest{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-9", CriticalDaemonSets: []string{"cilium"}, Timeout: time.Second}); !errors.Is(err, ErrInvalidNode) {
		t.Fatalf("invalid node err=%v", err)
	}
	if _, err := checker.CheckNode(context.Background(), NodeRequest{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-1", CriticalDaemonSets: []string{"cilium"}, Timeout: 0}); !errors.Is(err, ErrInvalidTimeout) {
		t.Fatalf("invalid timeout err=%v", err)
	}
	if _, err := checker.CheckNode(context.Background(), NodeRequest{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-1", CriticalDaemonSets: []string{"cilium"}, RequiredStaticPods: []string{"coredns"}, Timeout: time.Second}); err == nil || !strings.Contains(err.Error(), "unsupported static Pod") {
		t.Fatalf("unsupported static Pod err=%v", err)
	}
	if _, err := checker.CheckNode(context.Background(), NodeRequest{KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Node: "k8s-1", CriticalDaemonSets: []string{"cilium"}, RequiredStaticPods: []string{"etcd", "etcd"}, Timeout: time.Second}); err == nil || !strings.Contains(err.Error(), "duplicate static Pod") {
		t.Fatalf("duplicate static Pod err=%v", err)
	}
}
