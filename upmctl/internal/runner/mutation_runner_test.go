package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type recordingRunner struct {
	calls    int
	command  Command
	result   Result
	runError error
}

func (r *recordingRunner) Run(_ context.Context, command Command) (Result, error) {
	r.calls++
	r.command = command
	return r.result, r.runError
}

func TestMutationRunnerForcesSafetyPolicy(t *testing.T) {
	delegate := &recordingRunner{result: Result{Started: true}}
	workspace := canonicalTempDir(t)
	safe := NewMutationRunner(delegate, "HOME", "USER")

	result, err := safe.Run(context.Background(), Command{
		Executable: "/usr/bin/vagrant",
		Args:       []string{"up", "k8s-3", "--provider=libvirt", "--no-provision"},
		Dir:        workspace,
		Env:        []string{"HOME=/var/lib/upmctl", "USER=upmctl"},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !result.Started || delegate.calls != 1 {
		t.Fatalf("result=%+v calls=%d, want one delegated call", result, delegate.calls)
	}
	if !delegate.command.CleanEnv || !delegate.command.RequireAbsoluteExecutable {
		t.Fatalf("delegated command = %+v, required safety flags were not forced", delegate.command)
	}
	if delegate.command.MaxOutputBytes != DefaultMutationMaxOutputBytes {
		t.Fatalf("MaxOutputBytes = %d, want %d", delegate.command.MaxOutputBytes, DefaultMutationMaxOutputBytes)
	}
}

func TestMutationRunnerAllowsOnlyTrustedFixedPath(t *testing.T) {
	workspace := canonicalTempDir(t)
	delegate := &recordingRunner{result: Result{Started: true}}
	safe := NewMutationRunner(delegate, "PATH")
	_, err := safe.Run(context.Background(), Command{
		Executable: "/usr/bin/vagrant",
		Dir:        workspace,
		Env:        []string{"PATH=" + TrustedMutationPath},
	})
	if err != nil {
		t.Fatalf("trusted PATH rejected: %v", err)
	}
	if delegate.calls != 1 || delegate.command.Env[0] != "PATH="+TrustedMutationPath {
		t.Fatalf("delegated command = %+v, want trusted PATH", delegate.command)
	}

	delegate = &recordingRunner{}
	safe = NewMutationRunner(delegate, "PATH")
	_, err = safe.Run(context.Background(), Command{
		Executable: "/usr/bin/vagrant",
		Dir:        workspace,
		Env:        []string{"PATH=/attacker/bin"},
	})
	if err == nil || !strings.Contains(err.Error(), "trusted fixed path") {
		t.Fatalf("attacker PATH error = %v, want fixed-path rejection", err)
	}
	if delegate.calls != 0 {
		t.Fatalf("attacker PATH reached delegate: %d calls", delegate.calls)
	}
}

func TestMutationRunnerAllowsOnlySmallerOutputLimit(t *testing.T) {
	for _, test := range []struct {
		name string
		in   int64
		want int64
	}{
		{name: "smaller", in: 4096, want: 4096},
		{name: "zero cannot disable", in: 0, want: DefaultMutationMaxOutputBytes},
		{name: "larger is capped", in: DefaultMutationMaxOutputBytes + 1, want: DefaultMutationMaxOutputBytes},
	} {
		t.Run(test.name, func(t *testing.T) {
			delegate := &recordingRunner{}
			safe := NewMutationRunner(delegate)
			_, err := safe.Run(context.Background(), Command{
				Executable:     "/usr/bin/vagrant",
				Dir:            canonicalTempDir(t),
				MaxOutputBytes: test.in,
			})
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if delegate.command.MaxOutputBytes != test.want {
				t.Fatalf("MaxOutputBytes = %d, want %d", delegate.command.MaxOutputBytes, test.want)
			}
		})
	}
}

func TestMutationRunnerRejectsUnsafeInputsBeforeDelegate(t *testing.T) {
	workspace := canonicalTempDir(t)
	for _, test := range []struct {
		name    string
		command Command
		allowed []string
		want    string
	}{
		{
			name:    "relative executable",
			command: Command{Executable: "vagrant", Dir: workspace},
			want:    "absolute path",
		},
		{
			name:    "missing working directory",
			command: Command{Executable: "/usr/bin/vagrant"},
			want:    "working directory is required",
		},
		{
			name:    "relative working directory",
			command: Command{Executable: "/usr/bin/vagrant", Dir: "workspace"},
			want:    "must be absolute",
		},
		{
			name:    "unclean working directory",
			command: Command{Executable: "/usr/bin/vagrant", Dir: workspace + "/../" + filepath.Base(workspace)},
			want:    "must be clean",
		},
		{
			name:    "environment not allowlisted",
			command: Command{Executable: "/usr/bin/vagrant", Dir: workspace, Env: []string{"RUBYOPT=unsafe"}},
			want:    "not allowlisted",
		},
		{
			name:    "vagrant cwd remains denied when allowlisted",
			command: Command{Executable: "/usr/bin/vagrant", Dir: workspace, Env: []string{"VAGRANT_CWD=/tmp"}},
			allowed: []string{"VAGRANT_CWD"},
			want:    "is forbidden",
		},
		{
			name:    "proxy remains denied when allowlisted",
			command: Command{Executable: "/usr/bin/vagrant", Dir: workspace, Env: []string{"HTTPS_PROXY=http://proxy.invalid"}},
			allowed: []string{"HTTPS_PROXY"},
			want:    "is forbidden",
		},
		{
			name:    "credential remains denied when allowlisted",
			command: Command{Executable: "/usr/bin/vagrant", Dir: workspace, Env: []string{"GITHUB_TOKEN=secret"}},
			allowed: []string{"GITHUB_TOKEN"},
			want:    "is forbidden",
		},
		{
			name:    "duplicate key",
			command: Command{Executable: "/usr/bin/vagrant", Dir: workspace, Env: []string{"HOME=/a", "HOME=/b"}},
			allowed: []string{"HOME"},
			want:    "duplicate",
		},
		{
			name:    "negative output limit",
			command: Command{Executable: "/usr/bin/vagrant", Dir: workspace, MaxOutputBytes: -1},
			want:    "must not be negative",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			delegate := &recordingRunner{}
			safe := NewMutationRunner(delegate, test.allowed...)
			result, err := safe.Run(context.Background(), test.command)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Run() error = %v, want %q", err, test.want)
			}
			if result.Started || delegate.calls != 0 {
				t.Fatalf("result=%+v calls=%d, unsafe command reached delegate", result, delegate.calls)
			}
		})
	}
}

func TestMutationRunnerRejectsSymlinkWorkingDirectory(t *testing.T) {
	realDir := canonicalTempDir(t)
	linkParent := canonicalTempDir(t)
	link := filepath.Join(linkParent, "workspace-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatalf("Symlink(): %v", err)
	}

	delegate := &recordingRunner{}
	safe := NewMutationRunner(delegate)
	_, err := safe.Run(context.Background(), Command{Executable: "/usr/bin/vagrant", Dir: link})
	if err == nil || !strings.Contains(err.Error(), "must be canonical") {
		t.Fatalf("Run() error = %v, want canonical path rejection", err)
	}
	if delegate.calls != 0 {
		t.Fatalf("delegate calls = %d, want 0", delegate.calls)
	}
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	return canonical
}
