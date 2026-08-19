// Package environment provides the closed command boundary for declarative
// cluster provisioning/destruction and one-tail-worker scaling.  It exposes
// named operations instead of a generic argv runner, so callers cannot turn
// upmctl into a shell or pass arbitrary Vagrant/Ansible flags.
package environment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

const (
	Provider = "libvirt"
	RiskR2   = "R2"
	RiskR3   = "R3"

	ansiblePlaybookEnvironmentKey = "UPMCTL_ANSIBLE_PLAYBOOK"

	ProvisionTimeout = 60 * time.Minute
	CommandTimeout   = 30 * time.Minute
)

type Outcome string

const (
	OutcomeExited     Outcome = "EXITED"
	OutcomeStartError Outcome = "START_ERROR"
	OutcomeTimedOut   Outcome = "TIMED_OUT"
	OutcomeSignaled   Outcome = "SIGNALED"
	OutcomeUnknown    Outcome = "UNKNOWN"
)

type Environment []string

type Result struct {
	Outcome         Outcome
	ExitCode        *int
	Started         bool
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
}

// CiliumScaleOptions is the closed set of Cilium variables that the Vagrant
// provisioner passes to Kubespray.  It is deliberately a typed value rather
// than a caller-provided argv or map so node.add cannot smuggle arbitrary
// Ansible extra vars into the mutation boundary.
type CiliumScaleOptions struct {
	KubeProxyReplacement bool
	LoadBalancerEnabled  bool
	PoolName             string
	Start                string
	Stop                 string
}

type ciliumScaleExtraVars struct {
	KubeOwner                 string                   `json:"kube_owner"`
	KubeProxyReplacement      bool                     `json:"cilium_kube_proxy_replacement"`
	KubeProxyRemove           bool                     `json:"kube_proxy_remove"`
	DNSProxyEnableTransparent *bool                    `json:"cilium_dns_proxy_enable_transparent_mode,omitempty"`
	L2Announcements           *bool                    `json:"cilium_l2announcements,omitempty"`
	LoadBalancerIPPools       []ciliumLoadBalancerPool `json:"cilium_loadbalancer_ip_pools,omitempty"`
}

type ciliumLoadBalancerPool struct {
	Name   string                      `json:"name"`
	Ranges []ciliumLoadBalancerIPRange `json:"ranges"`
}

type ciliumLoadBalancerIPRange struct {
	Start string `json:"start"`
	Stop  string `json:"stop"`
}

func (r Result) SuccessfulExit() bool {
	return r.Outcome == OutcomeExited && r.ExitCode != nil && *r.ExitCode == 0
}

type Executor struct{ runner runner.Runner }

var (
	ErrRunnerRequired      = errors.New("environment executor: runner is required")
	ErrInvalidExecutable   = errors.New("environment executor: executable is invalid")
	ErrInvalidWorkspace    = errors.New("environment executor: workspace is invalid")
	ErrInvalidRepository   = errors.New("environment executor: repository is invalid")
	ErrInvalidInventory    = errors.New("environment executor: inventory is invalid")
	ErrInvalidKubeconfig   = errors.New("environment executor: kubeconfig is invalid")
	ErrInvalidNode         = errors.New("environment executor: node is invalid")
	ErrInvalidTimeout      = errors.New("environment executor: timeout is invalid")
	ErrTargetMustExist     = errors.New("environment executor: target must exist")
	ErrTargetMustNotExist  = errors.New("environment executor: target must not exist")
	ErrTopologyNotBound    = errors.New("environment executor: topology is not bound")
	ErrUnsupportedProvider = errors.New("environment executor: unsupported provider")
)

var nodePattern = regexp.MustCompile(`^k8s-[3-8]$`)

func New(commandRunner runner.Runner) (*Executor, error) {
	if commandRunner == nil {
		return nil, ErrRunnerRequired
	}
	return &Executor{runner: runner.NewMutationRunner(commandRunner,
		"HOME", "LANG", "LC_ALL", "LIBVIRT_DEFAULT_URI", "LOGNAME", "PATH", "TMPDIR", ansiblePlaybookEnvironmentKey, "USER", "VAGRANT_HOME",
	)}, nil
}

// Provision invokes the fixed full-cluster Vagrant provisioning boundary.
func (e *Executor) Provision(ctx context.Context, executable, ansibleExecutable, workspace string, env Environment) (Result, error) {
	if err := validateExecutable(ansibleExecutable); err != nil {
		return Result{Outcome: OutcomeStartError}, fmt.Errorf("%w: canonical ansible-playbook executable: %v", ErrInvalidExecutable, err)
	}
	provisionEnvironment := append(append(Environment(nil), env...), ansiblePlaybookEnvironmentKey+"="+ansibleExecutable)
	return e.run(ctx, executable, workspace, provisionEnvironment, ProvisionTimeout, []string{"up", "--provider=libvirt", "--no-parallel", "--provision"})
}

// Destroy invokes the fixed full-cluster Vagrant destroy boundary.
func (e *Executor) Destroy(ctx context.Context, executable, workspace string, env Environment) (Result, error) {
	return e.run(ctx, executable, workspace, env, ProvisionTimeout, []string{"destroy", "-f"})
}

// AddVM creates one already-planned tail worker without running the full
// Kubespray provisioner.
func (e *Executor) AddVM(ctx context.Context, executable, workspace, node string, env Environment) (Result, error) {
	if err := validateNode(node); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	return e.run(ctx, executable, workspace, env, CommandTimeout, []string{"up", node, "--provider=libvirt", "--no-provision"})
}

// RemoveVM destroys only the admitted highest tail worker.
func (e *Executor) RemoveVM(ctx context.Context, executable, workspace, node string, env Environment) (Result, error) {
	if err := validateNode(node); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	return e.run(ctx, executable, workspace, env, CommandTimeout, []string{"destroy", "-f", node})
}

// Facts refreshes Kubespray facts for the complete inventory before scaling.
func (e *Executor) Facts(ctx context.Context, executable, workspace, inventory, repository string, env Environment) (Result, error) {
	if err := validateAnsibleInputs(executable, workspace, inventory, repository); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	return e.runWith(ctx, executable, repository, env, CommandTimeout, []string{"playbooks/facts.yml", "-i", inventory, "-b"})
}

// Scale executes Kubespray's upstream scale playbook with no caller flags.
func (e *Executor) Scale(ctx context.Context, executable, workspace, inventory, repository string, env Environment) (Result, error) {
	if err := validateAnsibleInputs(executable, workspace, inventory, repository); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	return e.runWith(ctx, executable, repository, env, CommandTimeout, []string{"scale.yml", "-i", inventory, "-b"})
}

// ScaleCilium executes the same fixed Kubespray scale workflow as the
// Vagrant provisioner.  The extra vars are encoded as one deterministic JSON
// object and are selected from the typed options above; callers cannot supply
// arbitrary Ansible flags or variables.
func (e *Executor) ScaleCilium(ctx context.Context, executable, workspace, inventory, repository string, options CiliumScaleOptions, env Environment) (Result, error) {
	if err := validateAnsibleInputs(executable, workspace, inventory, repository); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	extraVars, err := marshalCiliumScaleExtraVars(options)
	if err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	return e.runWith(ctx, executable, repository, env, CommandTimeout, []string{"scale.yml", "-i", inventory, "-b", "-e", extraVars})
}

func marshalCiliumScaleExtraVars(options CiliumScaleOptions) (string, error) {
	if options.LoadBalancerEnabled {
		if options.PoolName == "" || options.Start == "" || options.Stop == "" {
			return "", fmt.Errorf("cilium LoadBalancer options require pool name and start/stop addresses")
		}
		if !regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`).MatchString(options.PoolName) || len(options.PoolName) > 63 {
			return "", fmt.Errorf("cilium LoadBalancer pool name is invalid")
		}
		start := net.ParseIP(options.Start)
		stop := net.ParseIP(options.Stop)
		if start == nil || stop == nil || start.To4() == nil || stop.To4() == nil {
			return "", fmt.Errorf("cilium LoadBalancer range must contain IPv4 addresses")
		}
		if bytesCompareIP(start, stop) > 0 {
			return "", fmt.Errorf("cilium LoadBalancer range is reversed")
		}
	}

	vars := ciliumScaleExtraVars{
		KubeOwner:            "root",
		KubeProxyReplacement: options.KubeProxyReplacement,
		KubeProxyRemove:      options.KubeProxyReplacement,
	}
	if options.KubeProxyReplacement {
		transparentMode := false
		vars.DNSProxyEnableTransparent = &transparentMode
	}
	if options.LoadBalancerEnabled {
		announcements := true
		vars.L2Announcements = &announcements
		vars.LoadBalancerIPPools = []ciliumLoadBalancerPool{{
			Name: options.PoolName,
			Ranges: []ciliumLoadBalancerIPRange{{
				Start: options.Start,
				Stop:  options.Stop,
			}},
		}}
	}
	encoded, err := json.Marshal(vars)
	if err != nil {
		return "", fmt.Errorf("marshal cilium scale variables: %w", err)
	}
	return string(encoded), nil
}

func bytesCompareIP(left, right net.IP) int {
	left4, right4 := left.To4(), right.To4()
	for index := range left4 {
		if left4[index] < right4[index] {
			return -1
		}
		if left4[index] > right4[index] {
			return 1
		}
	}
	return 0
}

// RemoveNode executes the upstream Kubespray remove-node playbook. The node
// name is the only caller-controlled value; the confirmation bypass is a
// fixed value because upmctl has already completed its own human Approval and
// admission gate. Keeping it in this closed executor avoids an interactive
// Ansible prompt (and an EOF failure) while still preventing arbitrary extra
// flags from reaching Kubespray.
func (e *Executor) RemoveNode(ctx context.Context, executable, workspace, inventory, repository, node string, env Environment) (Result, error) {
	if err := validateNode(node); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	if err := validateAnsibleInputs(executable, workspace, inventory, repository); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	return e.runWith(ctx, executable, repository, env, CommandTimeout, []string{"remove_node.yml", "-i", inventory, "-b", "-e", "node=" + node, "-e", "skip_confirmation=true"})
}

func (e *Executor) run(ctx context.Context, executable, workspace string, env Environment, timeout time.Duration, args []string) (Result, error) {
	return e.runWith(ctx, executable, workspace, env, timeout, args)
}

func (e *Executor) runWith(ctx context.Context, executable, workspace string, env Environment, timeout time.Duration, args []string) (Result, error) {
	if e == nil || e.runner == nil {
		return Result{Outcome: OutcomeStartError}, ErrRunnerRequired
	}
	if err := validateExecutable(executable); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	if err := validateDirectory(workspace); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	if timeout != ProvisionTimeout && timeout != CommandTimeout {
		return Result{Outcome: OutcomeStartError}, ErrInvalidTimeout
	}
	if err := ctx.Err(); err != nil {
		return classify(runner.Result{ExitCode: -1}, err), err
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	value, err := e.runner.Run(callCtx, runner.Command{Executable: executable, Args: append([]string(nil), args...), Dir: workspace, Env: append([]string(nil), env...), MaxOutputBytes: runner.DefaultMutationMaxOutputBytes})
	return classify(value, err), err
}

func validateAnsibleInputs(executable, workspace, inventory, repository string) error {
	if err := validateExecutable(executable); err != nil {
		return err
	}
	if err := validateDirectory(workspace); err != nil {
		return err
	}
	if err := validateDirectory(repository); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRepository, err)
	}
	if err := validateRegularFile(inventory, false); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInventory, err)
	}
	if !strings.HasPrefix(inventory, filepath.Clean(workspace)+string(os.PathSeparator)) {
		return fmt.Errorf("%w: inventory must remain inside workspace", ErrInvalidInventory)
	}
	return nil
}

func validateNode(node string) error {
	if !nodePattern.MatchString(node) {
		return fmt.Errorf("%w: %q", ErrInvalidNode, node)
	}
	return nil
}

func validateExecutable(path string) error {
	if err := validateRegularFile(path, true); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidExecutable, err)
	}
	return nil
}

func validateDirectory(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ErrInvalidWorkspace
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return ErrInvalidWorkspace
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Clean(resolved) != path {
		return ErrInvalidWorkspace
	}
	return nil
}

func validateRegularFile(path string, executable bool) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be absolute and clean")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || (executable && info.Mode().Perm()&0o111 == 0) {
		return errors.New("path must be a canonical regular file")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Clean(resolved) != path {
		return errors.New("path must not be a symlink")
	}
	return nil
}

func classify(value runner.Result, runError error) Result {
	result := Result{Started: value.Started, Stdout: value.Stdout, Stderr: value.Stderr, StdoutTruncated: value.StdoutTruncated, StderrTruncated: value.StderrTruncated}
	switch {
	case errors.Is(runError, context.DeadlineExceeded):
		result.Outcome = OutcomeTimedOut
	case errors.Is(runError, context.Canceled):
		result.Outcome = OutcomeSignaled
	case runError == nil && value.Started:
		result.Outcome = OutcomeExited
		code := value.ExitCode
		result.ExitCode = &code
	case runError == nil:
		result.Outcome = OutcomeUnknown
	case value.Started && value.ExitCode >= 0:
		result.Outcome = OutcomeExited
		code := value.ExitCode
		result.ExitCode = &code
	case !value.Started:
		result.Outcome = OutcomeStartError
	default:
		result.Outcome = OutcomeUnknown
	}
	return result
}
