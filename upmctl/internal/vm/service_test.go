package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

type fakeRunner struct {
	commands []runner.Command
	results  map[string]runner.Result
	errors   map[string]error
}

type contextBlockingRunner struct{}

func (contextBlockingRunner) Run(ctx context.Context, _ runner.Command) (runner.Result, error) {
	<-ctx.Done()
	return runner.Result{Started: true, ExitCode: -1}, ctx.Err()
}

func (f *fakeRunner) Run(_ context.Context, command runner.Command) (runner.Result, error) {
	f.commands = append(f.commands, command)
	key := command.Executable + " " + fmt.Sprint(command.Args)
	return f.results[key], f.errors[key]
}

func TestRunSSHObservationHasFixedTimeout(t *testing.T) {
	started := time.Now()
	_, err, timedOut := (&Service{runner: contextBlockingRunner{}, sshObservationTimeout: 5 * time.Millisecond}).runSSHObservation(context.Background(), runner.Command{Executable: "vagrant"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runSSHObservation() error = %v, want deadline exceeded", err)
	}
	if !timedOut {
		t.Fatal("runSSHObservation() timedOut = false, want true")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("runSSHObservation() took %s, fixed deadline was not enforced", elapsed)
	}
}

func TestRunKubernetesObservationHasFixedTimeout(t *testing.T) {
	started := time.Now()
	_, err, timedOut := (&Service{runner: contextBlockingRunner{}, kubernetesObservationTimeout: 5 * time.Millisecond}).runKubernetesObservation(context.Background(), runner.Command{Executable: "kubectl"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runKubernetesObservation() error = %v, want deadline exceeded", err)
	}
	if !timedOut {
		t.Fatal("runKubernetesObservation() timedOut = false, want true")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("runKubernetesObservation() took %s, fixed deadline was not enforced", elapsed)
	}
}

func TestVirshCommandPinsStableLocale(t *testing.T) {
	command := NewService(&fakeRunner{}).virshCommand("domstate", "fixture-uuid")
	want := []string{"LANG=C", "LC_ALL=C"}
	if !reflect.DeepEqual(command.Env, want) {
		t.Fatalf("virsh command environment = %#v, want %#v", command.Env, want)
	}
}

func TestNormalizeLibvirtStateRejectsLocalizedOrUnknownOutput(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		wantState string
		wantValid bool
	}{
		{name: "running", raw: "running\n", wantState: "running", wantValid: true},
		{name: "shut off", raw: "shut off\n", wantState: "shut off", wantValid: true},
		{name: "localized", raw: "运行\n", wantState: "unknown", wantValid: false},
		{name: "unexpected", raw: "future state\n", wantState: "unknown", wantValid: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state, valid := normalizeLibvirtState(test.raw)
			if state != test.wantState || valid != test.wantValid {
				t.Fatalf("normalizeLibvirtState(%q) = (%q, %t), want (%q, %t)", test.raw, state, valid, test.wantState, test.wantValid)
			}
		})
	}
}

func TestServiceListAggregatesVagrantLibvirtAndKubernetes(t *testing.T) {
	workspace := t.TempDir()
	mustWriteID(t, workspace, "k8s-1", "11111111-1111-4111-8111-111111111111")
	mustWriteID(t, workspace, "k8s-2", "22222222-2222-4222-8222-222222222222")
	kubeconfig := filepath.Join(workspace, "inventory", "sample", "artifacts", "admin.conf")
	if err := os.MkdirAll(filepath.Dir(kubeconfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := &fakeRunner{results: map[string]runner.Result{
		"vagrant [status --machine-readable]": {
			Stdout: "1,k8s-2,state,poweroff\n2,k8s-1,state,running\n",
		},
		"virsh [--connect qemu:///system list --all --name]":                                         {Stdout: "fixture_k8s-1\nfixture_k8s-2\nfixture_k8s-3\nfixture_k8s-9\n"},
		"virsh [--connect qemu:///system domuuid fixture_k8s-1]":                                     {Stdout: "11111111-1111-4111-8111-111111111111\n"},
		"virsh [--connect qemu:///system domuuid fixture_k8s-2]":                                     {Stdout: "22222222-2222-4222-8222-222222222222\n"},
		"virsh [--connect qemu:///system domuuid fixture_k8s-3]":                                     {Stdout: "33333333-3333-4333-8333-333333333333\n"},
		"virsh [--connect qemu:///system domstate 11111111-1111-4111-8111-111111111111]":             {Stdout: "running\n"},
		"virsh [--connect qemu:///system domstate 22222222-2222-4222-8222-222222222222]":             {Stdout: "shut off\n"},
		"virsh [--connect qemu:///system domstate 33333333-3333-4333-8333-333333333333]":             {Stdout: "shut off\n"},
		"virsh [--connect qemu:///system dominfo 11111111-1111-4111-8111-111111111111]":              {Stdout: "Name: k8s-1-domain\nCPU(s): 4\nMax memory: 4194304 KiB\n"},
		"virsh [--connect qemu:///system dominfo 22222222-2222-4222-8222-222222222222]":              {Stdout: "Name: k8s-2-domain\nCPU(s): 4\nMax memory: 4194304 KiB\n"},
		"virsh [--connect qemu:///system dominfo 33333333-3333-4333-8333-333333333333]":              {Stdout: "Name: k8s-3-domain\nCPU(s): 6\nMax memory: 8388608 KiB\n"},
		"virsh [--connect qemu:///system domblklist 11111111-1111-4111-8111-111111111111 --details]": {Stdout: "Type Device Target Source\n------------------------------------------------\nfile disk vda /var/lib/libvirt/images/k8s-1.img\n"},
		"virsh [--connect qemu:///system domblklist 22222222-2222-4222-8222-222222222222 --details]": {Stdout: "Type Device Target Source\n------------------------------------------------\nfile disk vda /var/lib/libvirt/images/k8s-2.img\nfile disk vdb /data/k8s-2-1.img\n"},
		"vagrant [ssh-config k8s-1]":  {Stdout: "HostName 192.168.200.101\nPort 22\n"},
		"vagrant [ssh-config k8s-2]":  {Stdout: "HostName 192.168.200.102\nPort 22\n"},
		"vagrant [ssh k8s-1 -c true]": {Started: true, ExitCode: 0},
		"vagrant [ssh k8s-2 -c true]": {Started: true, ExitCode: 255},
		"kubectl [--kubeconfig " + kubeconfig + " get nodes -o json]": {
			Started: true, ExitCode: 0,
			Stdout: `{"items":[{"metadata":{"name":"k8s-1","uid":"node-uid-1"},"spec":{"unschedulable":false},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.200.101"}],"nodeInfo":{"bootID":"boot-k8s-1"}}},{"metadata":{"name":"k8s-9","uid":"extra-node"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`,
		},
	}, errors: map[string]error{"vagrant [ssh k8s-2 -c true]": errors.New("ssh unavailable")}}

	list, err := NewService(fake).List(context.Background(), upmcontext.Deployment{
		Workspace:  workspace,
		Kubeconfig: kubeconfig,
		Managed:    true,
		MachineIDs: map[string]string{
			"k8s-1": "11111111-1111-4111-8111-111111111111",
			"k8s-2": "22222222-2222-4222-8222-222222222222",
		},
	}, upmconfig.Config{
		Prefix:            "k8s",
		NodeCount:         2,
		ControlPlaneCount: 1,
		EtcdCount:         1,
		UPMCount:          1,
		Resources: upmconfig.ResourceProfile{
			ControlPlaneCPU: 4, ControlPlaneMiB: 4096,
			UPMCPU: 4, UPMMemoryMiB: 4096,
			WorkerCPU: 6, WorkerMemoryMiB: 8192,
		},
	})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(list.Machines) != 3 {
		t.Fatalf("machine count = %d, want 3", len(list.Machines))
	}
	if list.Machines[0].Name != "k8s-1" || list.Machines[0].Health != "RUNNING_HEALTHY" {
		t.Fatalf("k8s-1 = %#v", list.Machines[0])
	}
	if list.Machines[0].Identity.DomainName != "k8s-1-domain" || list.Machines[0].Identity.KubernetesNodeUID != "node-uid-1" || list.Machines[0].Network.InternalIP != "192.168.200.101" || list.Machines[0].Network.SSHState != "reachable" || list.Machines[0].Kubernetes.BootID != "boot-k8s-1" {
		t.Fatalf("k8s-1 inspection fields = %#v", list.Machines[0])
	}
	if list.Machines[1].Name != "k8s-2" || list.Machines[1].Health != "STOPPED" {
		t.Fatalf("k8s-2 = %#v", list.Machines[1])
	}
	if len(list.Machines[1].Resources.ObservedDisks) != 2 {
		t.Fatalf("k8s-2 disks = %#v", list.Machines[1].Resources.ObservedDisks)
	}
	if list.Machines[2].Name != "k8s-3" || list.Machines[2].Health != "ORPHANED" {
		t.Fatalf("k8s-3 = %#v", list.Machines[2])
	}
	if !containsFindingCode(list.Findings, "UNEXPECTED_KUBERNETES_NODE") || !containsFindingCode(list.Findings, "UNEXPECTED_LIBVIRT_DOMAIN") {
		t.Fatalf("list findings = %#v", list.Findings)
	}
	wantFirst := runner.Command{Executable: "vagrant", Args: []string{"status", "--machine-readable"}, Dir: workspace}
	if !reflect.DeepEqual(fake.commands[0], wantFirst) {
		t.Fatalf("first command = %#v, want %#v", fake.commands[0], wantFirst)
	}
}

func TestServiceListBindsAllLibvirtObservationsToSystemURI(t *testing.T) {
	const uuid = "11111111-1111-4111-8111-111111111111"
	workspace := t.TempDir()
	mustWriteID(t, workspace, "k8s-1", uuid)
	kubeconfig := filepath.Join(workspace, "inventory", "sample", "artifacts", "admin.conf")
	if err := os.MkdirAll(filepath.Dir(kubeconfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Model the production non-root host exactly: the caller's default
	// qemu:///session connection has no managed domains, while Vagrant's fixed
	// qemu:///system connection contains the live machine.
	fake := &fakeRunner{results: map[string]runner.Result{
		"vagrant [status --machine-readable]":                                {Started: true, ExitCode: 0, Stdout: "1,k8s-1,state,running\n"},
		"virsh [list --all --name]":                                          {Started: true, ExitCode: 0, Stdout: ""},
		"virsh [--connect qemu:///system list --all --name]":                 {Started: true, ExitCode: 0, Stdout: "fixture_k8s-1\n"},
		"virsh [--connect qemu:///system domuuid fixture_k8s-1]":             {Started: true, ExitCode: 0, Stdout: uuid + "\n"},
		"virsh [--connect qemu:///system domstate " + uuid + "]":             {Started: true, ExitCode: 0, Stdout: "running\n"},
		"virsh [--connect qemu:///system dominfo " + uuid + "]":              {Started: true, ExitCode: 0, Stdout: "Name: fixture_k8s-1\nCPU(s): 4\nMax memory: 4194304 KiB\n"},
		"virsh [--connect qemu:///system domblklist " + uuid + " --details]": {Started: true, ExitCode: 0, Stdout: "Type Device Target Source\n"},
		"vagrant [ssh-config k8s-1]":                                         {Started: true, ExitCode: 0, Stdout: "HostName 192.168.200.101\nPort 22\n"},
		"vagrant [ssh k8s-1 -c true]":                                        {Started: true, ExitCode: 0},
		"kubectl [--kubeconfig " + kubeconfig + " get nodes -o json]": {
			Started: true, ExitCode: 0,
			Stdout: `{"items":[{"metadata":{"name":"k8s-1","uid":"node-uid-1"},"spec":{"unschedulable":false},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.200.101"}],"nodeInfo":{"bootID":"boot-k8s-1"}}}]}`,
		},
	}, errors: map[string]error{
		"virsh [domstate " + uuid + "]": errors.New("domain not found in qemu:///session"),
	}}

	list, err := NewService(fake).List(context.Background(), upmcontext.Deployment{
		Workspace: workspace, Kubeconfig: kubeconfig, Managed: true,
		MachineIDs: map[string]string{"k8s-1": uuid},
	}, upmconfig.Config{Prefix: "k8s", NodeCount: 1, ControlPlaneCount: 1, EtcdCount: 1})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	machine, found := machineByName(list, "k8s-1")
	if !found || machine.Health != "RUNNING_HEALTHY" || machine.Sources["libvirt"] != "observed" {
		t.Fatalf("system libvirt machine=%#v found=%t listSources=%#v", machine, found, list.Sources)
	}
	if containsFindingCode(machine.Findings, "LIBVIRT_DOMAIN_STATE_UNAVAILABLE") {
		t.Fatalf("system libvirt observation reported session-only failure: %#v", machine.Findings)
	}
	for _, command := range fake.commands {
		if command.Executable == "virsh" && (len(command.Args) < 3 || command.Args[0] != "--connect" || command.Args[1] != "qemu:///system") {
			t.Fatalf("virsh command did not bind Vagrant's system URI: %#v", command)
		}
	}
}

func TestReadLibvirtInventoryRecognizesOnlyKnownLegacyKubesprayDomainForm(t *testing.T) {
	const legacyUUID = "11111111-1111-4111-8111-111111111111"
	const separatedUUID = "22222222-2222-4222-8222-222222222222"
	fake := &fakeRunner{results: map[string]runner.Result{
		"virsh [--connect qemu:///system list --all --name]": {
			Stdout: "kubesprayk8s-1\nfixture_k8s-2\nunrelatedk8s-3\n",
		},
		"virsh [--connect qemu:///system domuuid kubesprayk8s-1]": {Stdout: legacyUUID + "\n"},
		"virsh [--connect qemu:///system domuuid fixture_k8s-2]":  {Stdout: separatedUUID + "\n"},
	}}

	domains, findings, available, err := NewService(fake).readLibvirtInventory(context.Background())
	if err != nil || !available {
		t.Fatalf("readLibvirtInventory() err=%v available=%t", err, available)
	}
	if len(findings) != 0 {
		t.Fatalf("readLibvirtInventory() findings=%#v, want none", findings)
	}
	if got := domains["k8s-1"]; got != (domainObservation{Name: "kubesprayk8s-1", UUID: legacyUUID}) {
		t.Fatalf("legacy kubespray domain = %#v", got)
	}
	if got := domains["k8s-2"]; got != (domainObservation{Name: "fixture_k8s-2", UUID: separatedUUID}) {
		t.Fatalf("separator-form domain = %#v", got)
	}
	if _, found := domains["k8s-3"]; found {
		t.Fatalf("unknown direct-prefix domain was incorrectly claimed: %#v", domains)
	}
	for _, command := range fake.commands {
		if reflect.DeepEqual(command.Args, []string{"domuuid", "unrelatedk8s-3"}) {
			t.Fatalf("unrelated direct-prefix domain triggered a libvirt identity lookup: %#v", fake.commands)
		}
	}
}

func TestServiceListStoppedMachineUsesFixedSSHUnavailableWitness(t *testing.T) {
	const uuid = "33333333-3333-4333-8333-333333333333"
	for _, test := range []struct {
		name                        string
		vagrantState, libvirtState  string
		probeResult                 runner.Result
		probeErr                    error
		wantSSHState, wantSSHSource string
		wantHealth, wantFinding     string
	}{
		{
			name:         "expected unavailable after poweroff",
			vagrantState: "poweroff", libvirtState: "shut off",
			probeResult: runner.Result{Started: true, ExitCode: 255}, probeErr: errors.New("ssh unavailable"),
			wantSSHState: "unavailable", wantSSHSource: "unavailable", wantHealth: "STOPPED", wantFinding: "SSH_PROBE_FAILED",
		},
		{
			name:         "unexpected success is inconsistent",
			vagrantState: "stopped", libvirtState: "shut off",
			probeResult:  runner.Result{Started: true, ExitCode: 0},
			wantSSHState: "reachable", wantSSHSource: "observed", wantHealth: "INCONSISTENT", wantFinding: "SSH_PROBE_UNEXPECTED_SUCCESS",
		},
		{
			name:         "indeterminate probe is bounded by stopped power evidence",
			vagrantState: "shut off", libvirtState: "shut off",
			probeResult: runner.Result{Started: false, ExitCode: -1}, probeErr: errors.New("vagrant ssh did not start"),
			wantSSHState: "unavailable", wantSSHSource: "unavailable", wantHealth: "STOPPED", wantFinding: "SSH_PROBE_INFERRED_UNAVAILABLE",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			mustWriteID(t, workspace, "k8s-3", uuid)
			kubeconfig := filepath.Join(workspace, "inventory", "sample", "artifacts", "admin.conf")
			if err := os.MkdirAll(filepath.Dir(kubeconfig), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o644); err != nil {
				t.Fatal(err)
			}

			probeKey := "vagrant [ssh k8s-3 -c true]"
			fake := &fakeRunner{results: map[string]runner.Result{
				"vagrant [status --machine-readable]":                                {Stdout: "1,k8s-3,state," + test.vagrantState + "\n"},
				"virsh [--connect qemu:///system list --all --name]":                 {Stdout: "fixture_k8s-3\n"},
				"virsh [--connect qemu:///system domuuid fixture_k8s-3]":             {Stdout: uuid + "\n"},
				"virsh [--connect qemu:///system domstate " + uuid + "]":             {Stdout: test.libvirtState + "\n"},
				"virsh [--connect qemu:///system dominfo " + uuid + "]":              {Stdout: "Name: fixture_k8s-3\nCPU(s): 4\nMax memory: 4194304 KiB\n"},
				"virsh [--connect qemu:///system domblklist " + uuid + " --details]": {Stdout: "Type Device Target Source\n"},
				"vagrant [ssh-config k8s-3]":                                         {Stdout: "HostName 192.168.200.103\nPort 22\n"},
				probeKey:                                                             test.probeResult,
				"kubectl [--kubeconfig " + kubeconfig + " get nodes -o json]":        {Stdout: `{"items":[{"metadata":{"name":"k8s-3","uid":"node-uid-3"},"spec":{"unschedulable":true},"status":{"conditions":[{"type":"Ready","status":"False"}],"addresses":[{"type":"InternalIP","address":"192.168.200.103"}]}}]}`},
			}, errors: map[string]error{probeKey: test.probeErr}}

			list, err := NewService(fake).List(context.Background(), upmcontext.Deployment{
				Workspace: workspace, Kubeconfig: kubeconfig, Managed: true,
				MachineIDs: map[string]string{"k8s-3": uuid},
			}, upmconfig.Config{Prefix: "k8s", NodeCount: 3, ControlPlaneCount: 1, EtcdCount: 1, UPMCount: 1})
			if err != nil {
				t.Fatalf("List() error = %v", err)
			}
			machine, found := machineByName(list, "k8s-3")
			if !found {
				t.Fatalf("k8s-3 missing from %#v", list.Machines)
			}
			if machine.Network.SSHState != test.wantSSHState || machine.Sources["ssh"] != test.wantSSHSource || machine.Health != test.wantHealth {
				t.Fatalf("stopped machine = %#v", machine)
			}
			if !containsFindingCode(machine.Findings, test.wantFinding) {
				t.Fatalf("findings = %#v, want %s", machine.Findings, test.wantFinding)
			}
			assertFixedSSHProbe(t, fake.commands, workspace, "k8s-3")
		})
	}
}

func TestServiceListCanonicalizesVagrantStoppedAliases(t *testing.T) {
	const uuid = "33333333-3333-4333-8333-333333333333"
	workspace := t.TempDir()
	mustWriteID(t, workspace, "k8s-3", uuid)
	kubeconfig := filepath.Join(workspace, "inventory", "sample", "artifacts", "admin.conf")
	if err := os.MkdirAll(filepath.Dir(kubeconfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRunner{results: map[string]runner.Result{
		"vagrant [status --machine-readable]":                                {Stdout: "1,k8s-3,state,shutoff\n"},
		"virsh [--connect qemu:///system list --all --name]":                 {Stdout: "fixture_k8s-3\n"},
		"virsh [--connect qemu:///system domuuid fixture_k8s-3]":             {Stdout: uuid + "\n"},
		"virsh [--connect qemu:///system domstate " + uuid + "]":             {Stdout: "shut off\n"},
		"virsh [--connect qemu:///system dominfo " + uuid + "]":              {Stdout: "Name: fixture_k8s-3\nCPU(s): 4\nMax memory: 4194304 KiB\n"},
		"virsh [--connect qemu:///system domblklist " + uuid + " --details]": {Stdout: "Type Device Target Source\n"},
		"vagrant [ssh-config k8s-3]":                                         {},
		"vagrant [ssh k8s-3 -c true]":                                        {Started: false, ExitCode: -1},
		"kubectl [--kubeconfig " + kubeconfig + " get nodes -o json]":        {Started: true, ExitCode: 1, Stderr: "api unavailable"},
	}, errors: map[string]error{
		"vagrant [ssh-config k8s-3]":                                  errors.New("vagrant ssh-config unavailable for stopped VM"),
		"vagrant [ssh k8s-3 -c true]":                                 errors.New("vagrant ssh did not start"),
		"kubectl [--kubeconfig " + kubeconfig + " get nodes -o json]": errors.New("api unavailable"),
	}}

	list, err := NewService(fake).List(context.Background(), upmcontext.Deployment{
		Workspace: workspace, Kubeconfig: kubeconfig, Managed: true, MachineIDs: map[string]string{"k8s-3": uuid},
	}, upmconfig.Config{Prefix: "k8s", NodeCount: 3, ControlPlaneCount: 1, EtcdCount: 1, UPMCount: 1})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	machine, found := machineByName(list, "k8s-3")
	if !found {
		t.Fatalf("k8s-3 missing from %#v", list.Machines)
	}
	if machine.VagrantState != "poweroff" || machine.Power.Vagrant != "poweroff" || machine.Health != "STOPPED" || machine.Network.SSHState != "unavailable" {
		t.Fatalf("canonical stopped observation = %#v commands=%#v", machine, fake.commands)
	}
	if !containsFindingCode(machine.Findings, "SSH_PROBE_INFERRED_UNAVAILABLE") {
		t.Fatalf("canonical stopped findings = %#v", machine.Findings)
	}
}

func TestServiceListSerializesConcurrentVagrantObservation(t *testing.T) {
	const uuid = "33333333-3333-4333-8333-333333333333"
	workspace := t.TempDir()
	mustWriteID(t, workspace, "k8s-3", uuid)
	kubeconfig := filepath.Join(workspace, "inventory", "sample", "artifacts", "admin.conf")
	if err := os.MkdirAll(filepath.Dir(kubeconfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}

	fixture := &exclusiveVagrantRunner{results: map[string]runner.Result{
		"vagrant [status --machine-readable]":                                {Started: true, ExitCode: 0, Stdout: "1,k8s-3,state,running\n"},
		"virsh [--connect qemu:///system list --all --name]":                 {Started: true, ExitCode: 0, Stdout: "fixture_k8s-3\n"},
		"virsh [--connect qemu:///system domuuid fixture_k8s-3]":             {Started: true, ExitCode: 0, Stdout: uuid + "\n"},
		"virsh [--connect qemu:///system domstate " + uuid + "]":             {Started: true, ExitCode: 0, Stdout: "running\n"},
		"virsh [--connect qemu:///system dominfo " + uuid + "]":              {Started: true, ExitCode: 0, Stdout: "Name: fixture_k8s-3\nCPU(s): 4\nMax memory: 4194304 KiB\n"},
		"virsh [--connect qemu:///system domblklist " + uuid + " --details]": {Started: true, ExitCode: 0, Stdout: "Type Device Target Source\n"},
		"vagrant [ssh-config k8s-3]":                                         {Started: true, ExitCode: 0, Stdout: "HostName 192.168.200.103\nPort 22\n"},
		"vagrant [ssh k8s-3 -c true]":                                        {Started: true, ExitCode: 0},
		"kubectl [--kubeconfig " + kubeconfig + " get nodes -o json]":        {Started: true, ExitCode: 0, Stdout: `{"items":[{"metadata":{"name":"k8s-3","uid":"node-uid-3"},"spec":{"unschedulable":false},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.200.103"}],"nodeInfo":{"bootID":"boot-k8s-3"}}}]}`},
	}}
	service := NewService(fixture)
	deployment := upmcontext.Deployment{Workspace: workspace, Kubeconfig: kubeconfig, Managed: true, MachineIDs: map[string]string{"k8s-3": uuid}}
	config := upmconfig.Config{Prefix: "k8s", NodeCount: 3, ControlPlaneCount: 1, EtcdCount: 1, UPMCount: 1}

	start := make(chan struct{})
	type outcome struct {
		list List
		err  error
	}
	results := make(chan outcome, 2)
	for range 2 {
		go func() {
			<-start
			list, err := service.List(context.Background(), deployment, config)
			results <- outcome{list: list, err: err}
		}()
	}
	close(start)
	for range 2 {
		result := <-results
		if result.err != nil {
			t.Fatalf("concurrent List() error = %v", result.err)
		}
		machine, found := machineByName(result.list, "k8s-3")
		if !found || machine.Health != "RUNNING_HEALTHY" {
			t.Fatalf("concurrent List() machine=%#v found=%t", machine, found)
		}
	}
	if fixture.overlapped() {
		t.Fatal("concurrent VM observations reached Vagrant at the same time")
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".upmctl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only Vagrant serialization created workspace control state: %v", err)
	}
}

func TestSanitizeBootIDRejectsInvalidValues(t *testing.T) {
	for _, value := range []string{"", " \t", "good-boot-id", "bad\x00boot", string(make([]byte, 257))} {
		got := sanitizeBootID(value)
		if value == "good-boot-id" && got != value {
			t.Fatalf("sanitizeBootID(%q) = %q", value, got)
		}
		if value != "good-boot-id" && got != "" {
			t.Fatalf("sanitizeBootID(%q) = %q, want empty", value, got)
		}
	}
}

func TestDeriveHealthDetectsCrossSourceDrift(t *testing.T) {
	tests := []struct {
		name    string
		machine Machine
		want    string
	}{
		{
			name: "poweroff domain still running",
			machine: Machine{
				Expected:        true,
				VagrantState:    "poweroff",
				LibvirtState:    "running",
				KubernetesState: "not-ready",
			},
			want: "INCONSISTENT",
		},
		{
			name: "poweroff without libvirt evidence is unknown",
			machine: Machine{
				Expected:        true,
				VagrantState:    "poweroff",
				LibvirtState:    "unknown",
				KubernetesState: "not-ready",
			},
			want: "UNKNOWN",
		},
		{
			name: "metadata only orphan",
			machine: Machine{
				VagrantState:    "unknown",
				LibvirtID:       "11111111-1111-4111-8111-111111111111",
				LibvirtState:    "shut off",
				KubernetesState: "unknown",
			},
			want: "ORPHANED",
		},
		{
			name: "saved is unsupported",
			machine: Machine{
				Expected:        true,
				VagrantState:    "saved",
				LibvirtState:    "paused",
				KubernetesState: "unknown",
			},
			want: "INCONSISTENT",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := deriveHealth(test.machine, true, true); got != test.want {
				t.Fatalf("deriveHealth() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestKubernetesAPIReachableWithZeroNodes(t *testing.T) {
	fake := &fakeRunner{results: map[string]runner.Result{
		"kubectl [--kubeconfig /tmp/admin.conf get nodes -o json]": {Started: true, ExitCode: 0, Stdout: `{"items":[]}`},
	}, errors: map[string]error{}}
	states, finding, available, err := NewService(fake).readKubernetesNodes(context.Background(), upmcontext.Deployment{Kubeconfig: "/tmp/admin.conf"})
	if err != nil || !available || finding != nil || len(states) != 0 {
		t.Fatalf("states=%#v finding=%#v available=%t err=%v", states, finding, available, err)
	}
}

func TestKubernetesObservationTimeoutIsUnavailableNotParentCancellation(t *testing.T) {
	service := &Service{
		runner:                       contextBlockingRunner{},
		kubectlExecutable:            "kubectl",
		kubernetesObservationTimeout: 5 * time.Millisecond,
	}
	states, finding, available, err := service.readKubernetesNodes(context.Background(), upmcontext.Deployment{Kubeconfig: "/tmp/admin.conf"})
	if err != nil {
		t.Fatalf("readKubernetesNodes() error = %v, want ordinary unavailable observation", err)
	}
	if available || len(states) != 0 || finding == nil || finding.Code != "KUBERNETES_API_TIMEOUT" {
		t.Fatalf("states=%#v finding=%#v available=%t", states, finding, available)
	}

	parent, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _, err = service.readKubernetesNodes(parent, upmcontext.Deployment{Kubeconfig: "/tmp/admin.conf"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("parent-cancelled readKubernetesNodes() error = %v, want context canceled", err)
	}
}

func TestMarkDuplicateUUIDsMakesBothMachinesInconsistent(t *testing.T) {
	list := List{Machines: []Machine{
		{Name: "k8s-1", LibvirtID: "11111111-1111-4111-8111-111111111111", Health: "RUNNING_HEALTHY", Consistency: "consistent"},
		{Name: "k8s-2", LibvirtID: "11111111-1111-4111-8111-111111111111", Health: "STOPPED", Consistency: "consistent"},
	}}
	markDuplicateUUIDs(&list)
	for _, machine := range list.Machines {
		if machine.Health != "INCONSISTENT" || machine.Consistency != "inconsistent" {
			t.Fatalf("machine = %#v", machine)
		}
	}
}

func TestParseVagrantStatusRequiresMachineStates(t *testing.T) {
	_, err := parseVagrantStatus("1,,ui,hello\n")
	if err == nil {
		t.Fatal("parseVagrantStatus() error = nil, want error")
	}
}

func TestListMetadataMachinesIgnoresEmptyDestroyedProviderDirectory(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".vagrant", "machines", "k8s-6", "libvirt"), 0o755); err != nil {
		t.Fatal(err)
	}
	names, findings := listMetadataMachines(workspace)
	if len(names) != 0 {
		t.Fatalf("empty provider metadata names = %#v, want none", names)
	}
	if len(findings) != 0 {
		t.Fatalf("empty provider metadata findings = %#v, want none", findings)
	}
}

func TestListMetadataMachinesRetainsNonEmptyProviderDirectory(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, ".vagrant", "machines", "k8s-6", "libvirt")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "id"), []byte("not-a-uuid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	names, findings := listMetadataMachines(workspace)
	if len(names) != 1 || names[0] != "k8s-6" {
		t.Fatalf("non-empty provider metadata names = %#v, want [k8s-6]", names)
	}
	if len(findings) != 0 {
		t.Fatalf("non-empty provider metadata findings = %#v, want none", findings)
	}
}

func TestServiceListDoesNotTreatDestroyedVagrantPlaceholderAsMissingIdentity(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".vagrant", "machines", "k8s-3", "libvirt"), 0o755); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRunner{results: map[string]runner.Result{
		"vagrant [status --machine-readable]":                {Stdout: "1,k8s-3,state,not_created\n"},
		"virsh [--connect qemu:///system list --all --name]": {Stdout: ""},
	}}

	list, err := NewService(fake).List(context.Background(), upmcontext.Deployment{
		Workspace: workspace, Managed: true,
	}, upmconfig.Config{Prefix: "k8s", NodeCount: 3, ControlPlaneCount: 1, EtcdCount: 1, UPMCount: 1})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	machine, found := machineByName(list, "k8s-3")
	if !found {
		t.Fatalf("k8s-3 missing from %#v", list.Machines)
	}
	if machine.VagrantState != "not_created" || machine.Identity.LibvirtUUID != "" || machine.Sources["libvirtInventory"] != "absent" {
		t.Fatalf("destroyed placeholder observation = %#v", machine)
	}
	if containsFindingCode(machine.Findings, "VAGRANT_METADATA_ID_MISSING") {
		t.Fatalf("destroyed placeholder falsely reported missing metadata: %#v", machine.Findings)
	}
}

func mustWriteID(t *testing.T, workspace, name, id string) {
	t.Helper()
	path := filepath.Join(workspace, ".vagrant", "machines", name, "libvirt", "id")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(id+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func containsFindingCode(findings []Finding, code string) bool {
	for _, finding := range findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}

func machineByName(list List, name string) (Machine, bool) {
	for _, machine := range list.Machines {
		if machine.Name == name {
			return machine, true
		}
	}
	return Machine{}, false
}

func assertFixedSSHProbe(t *testing.T, commands []runner.Command, workspace, node string) {
	t.Helper()
	want := runner.Command{Executable: "vagrant", Args: []string{"ssh", node, "-c", "true"}, Dir: workspace}
	var probes []runner.Command
	for _, command := range commands {
		if command.Executable == "vagrant" && len(command.Args) > 0 && command.Args[0] == "ssh" {
			probes = append(probes, command)
		}
	}
	if len(probes) != 1 || !reflect.DeepEqual(probes[0], want) {
		t.Fatalf("ssh probes = %#v, want exactly %#v", probes, want)
	}
}

// exclusiveVagrantRunner intentionally fails if two Vagrant invocations
// overlap. It models the vagrant-libvirt status race seen on the real test
// host while allowing unrelated libvirt/kubectl reads to proceed normally.
type exclusiveVagrantRunner struct {
	mu              sync.Mutex
	activeVagrant   bool
	vagrantOverlaps bool
	results         map[string]runner.Result
}

func (r *exclusiveVagrantRunner) Run(_ context.Context, command runner.Command) (runner.Result, error) {
	key := command.Executable + " " + fmt.Sprint(command.Args)
	if command.Executable == "vagrant" {
		r.mu.Lock()
		if r.activeVagrant {
			r.vagrantOverlaps = true
			r.mu.Unlock()
			return runner.Result{Started: true, ExitCode: 1}, errors.New("simulated Vagrant concurrent access failure")
		}
		r.activeVagrant = true
		r.mu.Unlock()
		// Long enough for the second concurrent List to contend before this
		// invocation completes when workspace serialization is absent.
		time.Sleep(40 * time.Millisecond)
		defer func() {
			r.mu.Lock()
			r.activeVagrant = false
			r.mu.Unlock()
		}()
	}
	return r.results[key], nil
}

func (r *exclusiveVagrantRunner) overlapped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.vagrantOverlaps
}
