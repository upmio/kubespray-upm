// Package kubectlmaintenance implements the closed Kubernetes mutation
// boundary used by the M1 VM stop and restart workflows. It intentionally
// exposes one API per permitted action instead of a generic kubectl runner.
//
// This package neither plans, admits, observes, journals, nor compensates a
// maintenance operation. Its callers must provide freshly observed, immutable
// identity and precondition facts, and must perform a fresh observation after
// every command outcome. In particular, an exit status of zero is never a
// declaration that cordon, drain, or uncordon completed semantically.
package kubectlmaintenance

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

const (
	// Action values are returned as evidence only. They are deliberately not
	// accepted from callers: the Cordon, Drain, and Uncordon APIs select their
	// action themselves.
	ActionCordon   = "kubernetes.node.cordon"
	ActionDrain    = "kubernetes.node.drain"
	ActionUncordon = "kubernetes.node.uncordon"

	RiskR2 = "R2"
	RiskR3 = "R3"

	RoleWorker  = topology.RoleWorker
	RoleService = topology.RoleService

	StateRunningHealthy = "RUNNING_HEALTHY"

	// These are product constants, not CLI or Request parameters. Drain's
	// command-line timeout is deliberately the same fixed ten minute bound.
	CordonExecutionTimeout   = 2 * time.Minute
	DrainExecutionTimeout    = 10 * time.Minute
	UncordonExecutionTimeout = 2 * time.Minute
	DrainArgumentTimeout     = "10m"

	maxPathBytes       = 4096
	maxKubeconfigBytes = 1 << 20
	maxIdentityBytes   = 512
	maxEnvironmentSize = 4096
)

var (
	ErrRunnerRequired          = errors.New("kubectl maintenance executor: runner is required")
	ErrUnsupportedTarget       = errors.New("kubectl maintenance executor: unsupported target")
	ErrUnsupportedRisk         = errors.New("kubectl maintenance executor: unsupported risk")
	ErrTopologyNotBound        = errors.New("kubectl maintenance executor: target topology is not a valid M1 binding")
	ErrTargetNotBound          = errors.New("kubectl maintenance executor: target is absent from the bound topology")
	ErrTargetRoleMismatch      = errors.New("kubectl maintenance executor: target role does not match the locked topology")
	ErrNodeIdentityIncomplete  = errors.New("kubectl maintenance executor: node identity is incomplete")
	ErrNodeIdentityMismatch    = errors.New("kubectl maintenance executor: fresh node identity does not match the baseline")
	ErrVMNotRunningHealthy     = errors.New("kubectl maintenance executor: target VM is not running healthy")
	ErrNodeNotReady            = errors.New("kubectl maintenance executor: Kubernetes Node is not Ready")
	ErrNodeNotSchedulable      = errors.New("kubectl maintenance executor: Kubernetes Node is not initially schedulable")
	ErrNodeNotCordoned         = errors.New("kubectl maintenance executor: Kubernetes Node is not cordoned")
	ErrCordonReceiptRequired   = errors.New("kubectl maintenance executor: durable cordon receipt is required")
	ErrDrainNotSafe            = errors.New("kubectl maintenance executor: disruption preflight is not safe")
	ErrInvalidDisruptionDigest = errors.New("kubectl maintenance executor: disruption evidence digest is invalid")
	ErrDrainReceiptRequired    = errors.New("kubectl maintenance executor: durable drain receipt is required")
	ErrUncordonNotPermitted    = errors.New("kubectl maintenance executor: pre-operation Node was not schedulable")
	ErrRestartHealthRequired   = errors.New("kubectl maintenance executor: restart health is not proven")
	ErrBootIDNotChanged        = errors.New("kubectl maintenance executor: Kubernetes boot ID did not change")
	ErrInvalidKubectlPath      = errors.New("kubectl maintenance executor: kubectl path is invalid")
	ErrInvalidKubeconfigPath   = errors.New("kubectl maintenance executor: kubeconfig path is invalid")
	ErrInvalidWorkspace        = errors.New("kubectl maintenance executor: workspace is not canonical")
	ErrInvalidEnvironment      = errors.New("kubectl maintenance executor: environment is invalid")
	ErrProcessBoundaryUnknown  = errors.New("kubectl maintenance executor: process boundary returned no terminal result")
	digestPattern              = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	environmentKeyPattern      = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
)

var allowedEnvironmentKeys = map[string]struct{}{
	"HOME":    {},
	"LANG":    {},
	"LC_ALL":  {},
	"LOGNAME": {},
	"TMPDIR":  {},
	"USER":    {},
}

// Environment is an installation-derived, small set of non-sensitive process
// settings. It is never combined with the caller's process environment.
// KUBECONFIG, PATH, proxy, credential, plugin, and Vagrant settings are all
// rejected; the kubeconfig is always supplied by an exact argv pair.
type Environment []string

// NodeIdentity binds the immutable baseline Node identity from the Plan to a
// fresh observation made immediately before a kubectl mutation. The executor
// requires all fields to match, so a node recreation, name drift, or InternalIP
// drift cannot reach the command boundary.
type NodeIdentity struct {
	BaselineName       string
	BaselineUID        string
	BaselineInternalIP string
	ObservedName       string
	ObservedUID        string
	ObservedInternalIP string
}

// Request contains the shared closed facts for every allowed Kubernetes
// mutation. Action is intentionally absent: selecting a separate API is the
// immutable action binding. Topology is the persisted inventory binding from
// the Plan and must still validate as the fixed M1 topology.
type Request struct {
	Target            string
	RiskLevel         string
	Topology          topology.Binding
	NodeIdentity      NodeIdentity
	KubectlExecutable string
	Kubeconfig        string
	// Workspace is the immutable, canonical Vagrant/Kubespray workspace bound
	// by the Operation. It is deliberately independent from Kubeconfig: kubectl
	// must not inherit its process CWD from a credentials file's location.
	Workspace   string
	Environment Environment
}

// CordonRequest requires proof that the baseline target was a healthy,
// schedulable Node. It therefore cannot use cordon as an implicit repair or
// re-run it against a Node that was already cordoned before the operation.
type CordonRequest struct {
	Request
	VMHealth        string
	NodeReady       bool
	NodeSchedulable bool
}

// DrainRequest may be used only after a durable cordon receipt and a fresh
// safe disruption preflight. The receipt and digest are both required because
// a current unschedulable bit alone does not prove this workflow cordoned the
// same identity safely.
type DrainRequest struct {
	Request
	VMHealth         string
	NodeReady        bool
	NodeCordoned     bool
	CordonReceipt    bool
	DisruptionSafe   bool
	DisruptionDigest string
}

// NodeRemovalDrainRequest is the closed precondition set for node.remove.
// Unlike a VM stop/restart, node.remove has no preceding standalone cordon
// step: the fixed kubectl drain command itself marks the initially schedulable
// Node unschedulable before evicting workloads. The caller must therefore
// prove the Node is currently schedulable, healthy, and disruption-safe, while
// the postcondition layer proves the resulting cordon and Node removal.
type NodeRemovalDrainRequest struct {
	Request
	VMHealth         string
	NodeReady        bool
	NodeSchedulable  bool
	DisruptionSafe   bool
	DisruptionDigest string
}

// UncordonRequest is only for the restart workflow's final step. It forbids
// automatic cleanup for a Node that was already cordoned, or whose restart
// health and boot transition have not been freshly proven.
type UncordonRequest struct {
	Request
	VMHealth                   string
	NodeReady                  bool
	NodeCordoned               bool
	CordonReceipt              bool
	DrainReceipt               bool
	PreOperationSchedulable    bool
	FreshRestartHealthVerified bool
	CNIHealthy                 bool
	CriticalDaemonSetsHealthy  bool
	BootIDBefore               string
	BootIDAfter                string
}

// Outcome records only how the direct process boundary ended. It is not an
// operation result: every outcome, including EXITED with code zero, requires a
// fresh targeted Kubernetes observation before a workflow may advance.
type Outcome string

const (
	OutcomeExited     Outcome = "EXITED"
	OutcomeStartError Outcome = "START_ERROR"
	OutcomeTimedOut   Outcome = "TIMED_OUT"
	OutcomeSignaled   Outcome = "SIGNALED"
	OutcomeUnknown    Outcome = "UNKNOWN"
)

// Result retains bounded process evidence. ExitCode being zero is deliberately
// not surfaced as a success method; callers must make a fresh observation.
type Result struct {
	Action          string
	Outcome         Outcome
	ExitCode        *int
	Started         bool
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
}

// RequiresFreshObservation makes the executor's non-semantic outcome contract
// explicit for all callers, including a zero-exit command.
func (r Result) RequiresFreshObservation() bool { return true }

// Executor is the deliberately narrow direct-process boundary. New always
// installs runner.MutationRunner, so direct kubectl calls receive a clean
// allowlisted environment and an absolute executable requirement.
type Executor struct{ runner runner.Runner }

// New creates a closed maintenance executor. commandRunner is normally an
// ExecRunner in production and a strict scripted runner in tests.
func New(commandRunner runner.Runner) (*Executor, error) {
	if commandRunner == nil {
		return nil, ErrRunnerRequired
	}
	return &Executor{runner: runner.NewMutationRunner(commandRunner,
		"HOME", "LANG", "LC_ALL", "LOGNAME", "TMPDIR", "USER",
	)}, nil
}

// Cordon invokes exactly:
//
//	<absolute-kubectl> --kubeconfig <bound-kubeconfig> cordon NODE
//
// No shell, arbitrary flags, patch, label, taint, or force option exists in
// this API.
func (e *Executor) Cordon(ctx context.Context, request CordonRequest) (Result, error) {
	return e.run(ctx, ActionCordon, request.Request, CordonExecutionTimeout,
		[]string{"--kubeconfig", request.Kubeconfig, "cordon", request.Target},
		func() error {
			if err := requireRunningHealthy(request.VMHealth); err != nil {
				return err
			}
			if !request.NodeReady {
				return ErrNodeNotReady
			}
			if !request.NodeSchedulable {
				return ErrNodeNotSchedulable
			}
			return nil
		},
	)
}

// Drain invokes exactly:
//
//	<absolute-kubectl> --kubeconfig <bound-kubeconfig> drain NODE --ignore-daemonsets --delete-emptydir-data --timeout=10m
//
// It never accepts force, disable-eviction, grace-period, selector, or other
// caller-provided arguments.
func (e *Executor) Drain(ctx context.Context, request DrainRequest) (Result, error) {
	return e.run(ctx, ActionDrain, request.Request, DrainExecutionTimeout,
		[]string{
			"--kubeconfig", request.Kubeconfig,
			"drain", request.Target,
			"--ignore-daemonsets",
			"--delete-emptydir-data",
			"--timeout=" + DrainArgumentTimeout,
		},
		func() error {
			if err := requireRunningHealthy(request.VMHealth); err != nil {
				return err
			}
			if !request.NodeReady {
				return ErrNodeNotReady
			}
			if !request.NodeCordoned {
				return ErrNodeNotCordoned
			}
			if !request.CordonReceipt {
				return ErrCordonReceiptRequired
			}
			if !request.DisruptionSafe {
				return ErrDrainNotSafe
			}
			if !digestPattern.MatchString(request.DisruptionDigest) {
				return fmt.Errorf("%w: %q", ErrInvalidDisruptionDigest, request.DisruptionDigest)
			}
			return nil
		},
	)
}

// DrainForRemoval invokes the same fixed kubectl drain argv as Drain, but with
// the node.remove boundary's initial-schedulable precondition. kubectl drain
// performs the cordon as part of that single command; this method is not a
// general-purpose bypass for the lifecycle Drain API.
func (e *Executor) DrainForRemoval(ctx context.Context, request NodeRemovalDrainRequest) (Result, error) {
	return e.run(ctx, ActionDrain, request.Request, DrainExecutionTimeout,
		[]string{
			"--kubeconfig", request.Kubeconfig,
			"drain", request.Target,
			"--ignore-daemonsets",
			"--delete-emptydir-data",
			"--timeout=" + DrainArgumentTimeout,
		},
		func() error {
			if err := requireRunningHealthy(request.VMHealth); err != nil {
				return err
			}
			if !request.NodeReady {
				return ErrNodeNotReady
			}
			if !request.NodeSchedulable {
				return ErrNodeNotSchedulable
			}
			if !request.DisruptionSafe {
				return ErrDrainNotSafe
			}
			if !digestPattern.MatchString(request.DisruptionDigest) {
				return fmt.Errorf("%w: %q", ErrInvalidDisruptionDigest, request.DisruptionDigest)
			}
			return nil
		},
	)
}

// Uncordon invokes exactly:
//
//	<absolute-kubectl> --kubeconfig <bound-kubeconfig> uncordon NODE
//
// It is deliberately not a generic rollback. It only permits the restart
// workflow to restore scheduling after all closed fresh health facts hold.
func (e *Executor) Uncordon(ctx context.Context, request UncordonRequest) (Result, error) {
	return e.run(ctx, ActionUncordon, request.Request, UncordonExecutionTimeout,
		[]string{"--kubeconfig", request.Kubeconfig, "uncordon", request.Target},
		func() error {
			if err := requireRunningHealthy(request.VMHealth); err != nil {
				return err
			}
			if !request.PreOperationSchedulable {
				return ErrUncordonNotPermitted
			}
			if !request.NodeCordoned {
				return ErrNodeNotCordoned
			}
			if !request.CordonReceipt {
				return ErrCordonReceiptRequired
			}
			if !request.DrainReceipt {
				return ErrDrainReceiptRequired
			}
			if !request.FreshRestartHealthVerified || !request.NodeReady || !request.CNIHealthy || !request.CriticalDaemonSetsHealthy {
				return ErrRestartHealthRequired
			}
			if !validOpaqueIdentity(request.BootIDBefore) || !validOpaqueIdentity(request.BootIDAfter) || request.BootIDBefore == request.BootIDAfter {
				return ErrBootIDNotChanged
			}
			return nil
		},
	)
}

func (e *Executor) run(ctx context.Context, action string, request Request, timeout time.Duration, args []string, validatePrecondition func() error) (Result, error) {
	result := Result{Action: action, Outcome: OutcomeStartError}
	if e == nil || e.runner == nil {
		return result, ErrRunnerRequired
	}
	workingDirectory, environment, err := validateRequest(request)
	if err != nil {
		return result, err
	}
	if err := validatePrecondition(); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return classify(action, runner.Result{ExitCode: -1}, err), err
	}

	runContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	value, err := e.runner.Run(runContext, runner.Command{
		Executable:     request.KubectlExecutable,
		Args:           append([]string(nil), args...),
		Dir:            workingDirectory,
		Env:            environment,
		MaxOutputBytes: runner.DefaultMutationMaxOutputBytes,
	})
	// A nil error without a started child and non-negative terminal exit code is
	// not a trustworthy command boundary. ExecRunner never emits that shape,
	// but treating a faulty alternate Runner as an error keeps tests and future
	// adapters from silently advancing an Operation.
	if err == nil && (!value.Started || value.ExitCode < 0) {
		err = ErrProcessBoundaryUnknown
	}
	return classify(action, value, err), err
}

func validateRequest(request Request) (string, []string, error) {
	if !supportedTarget(request.Target) {
		return "", nil, fmt.Errorf("%w: %q", ErrUnsupportedTarget, request.Target)
	}
	if err := topology.Validate(request.Topology); err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrTopologyNotBound, err)
	}
	role, found := request.Topology.Role(request.Target)
	if !found {
		return "", nil, fmt.Errorf("%w: %q", ErrTargetNotBound, request.Target)
	}
	wantRole, wantRisk := expectedRoleAndRisk(request.Target)
	if role != wantRole {
		return "", nil, fmt.Errorf("%w: target %q has role %q, want %q", ErrTargetRoleMismatch, request.Target, role, wantRole)
	}
	if request.RiskLevel != wantRisk {
		return "", nil, fmt.Errorf("%w: target %q has risk %q, want %q", ErrUnsupportedRisk, request.Target, request.RiskLevel, wantRisk)
	}
	if err := validateNodeIdentity(request.Target, request.NodeIdentity); err != nil {
		return "", nil, err
	}
	if err := validateKubectl(request.KubectlExecutable); err != nil {
		return "", nil, err
	}
	if err := validateKubeconfig(request.Kubeconfig); err != nil {
		return "", nil, err
	}
	workingDirectory, err := validateWorkspace(request.Workspace)
	if err != nil {
		return "", nil, err
	}
	environment, err := canonicalEnvironment(request.Environment)
	if err != nil {
		return "", nil, err
	}
	return workingDirectory, environment, nil
}

func supportedTarget(target string) bool {
	switch target {
	case "k8s-2", "k8s-3", "k8s-4", "k8s-5", "k8s-6", "k8s-7", "k8s-8":
		return true
	default:
		return false
	}
}

func expectedRoleAndRisk(target string) (string, string) {
	if target == "k8s-2" {
		return RoleService, RiskR3
	}
	return RoleWorker, RiskR2
}

func validateNodeIdentity(target string, identity NodeIdentity) error {
	for _, value := range []string{identity.BaselineName, identity.BaselineUID, identity.ObservedName, identity.ObservedUID} {
		if !validOpaqueIdentity(value) {
			return ErrNodeIdentityIncomplete
		}
	}
	if identity.BaselineName != target || identity.ObservedName != target || identity.BaselineUID != identity.ObservedUID {
		return ErrNodeIdentityMismatch
	}
	baselineIP, err := netip.ParseAddr(identity.BaselineInternalIP)
	if err != nil || baselineIP.IsUnspecified() {
		return ErrNodeIdentityIncomplete
	}
	observedIP, err := netip.ParseAddr(identity.ObservedInternalIP)
	if err != nil || observedIP.IsUnspecified() {
		return ErrNodeIdentityIncomplete
	}
	if baselineIP != observedIP {
		return ErrNodeIdentityMismatch
	}
	return nil
}

func validOpaqueIdentity(value string) bool {
	if value == "" || len(value) > maxIdentityBytes || !utf8.ValidString(value) {
		return false
	}
	return strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f || unicode.IsSpace(r) }) < 0
}

func requireRunningHealthy(value string) error {
	if value != StateRunningHealthy {
		return fmt.Errorf("%w: %q", ErrVMNotRunningHealthy, value)
	}
	return nil
}

func validateKubectl(path string) error {
	if err := validateAbsoluteCleanPath(path); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKubectlPath, err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%w: executable must be an available regular executable file", ErrInvalidKubectlPath)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return fmt.Errorf("%w: executable must be canonical and must not be a symlink", ErrInvalidKubectlPath)
	}
	return nil
}

func validateKubeconfig(path string) error {
	if err := validateAbsoluteCleanPath(path); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKubeconfigPath, err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxKubeconfigBytes {
		return fmt.Errorf("%w: file must be available, regular, and no larger than %d bytes", ErrInvalidKubeconfigPath, maxKubeconfigBytes)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return fmt.Errorf("%w: file must be canonical and must not be a symlink", ErrInvalidKubeconfigPath)
	}
	directory := filepath.Dir(path)
	directoryInfo, err := os.Lstat(directory)
	if err != nil || !directoryInfo.IsDir() {
		return fmt.Errorf("%w: containing directory is unavailable", ErrInvalidKubeconfigPath)
	}
	resolvedDirectory, err := filepath.EvalSymlinks(directory)
	if err != nil || resolvedDirectory != directory {
		return fmt.Errorf("%w: containing directory is not canonical", ErrInvalidKubeconfigPath)
	}
	return nil
}

// validateWorkspace refuses a relative, non-canonical, absent, or symlinked
// working directory. The process boundary also enforces this invariant, but
// checking it before Run makes the executor fail closed without exposing a
// caller-provided CWD to an alternate Runner implementation.
func validateWorkspace(path string) (string, error) {
	if err := validateAbsoluteCleanPath(path); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidWorkspace, err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: workspace must be an available directory", ErrInvalidWorkspace)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return "", fmt.Errorf("%w: workspace must be canonical and must not be a symlink", ErrInvalidWorkspace)
	}
	return path, nil
}

func validateAbsoluteCleanPath(path string) error {
	if path == "" || len(path) > maxPathBytes || !utf8.ValidString(path) || strings.IndexFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return errors.New("path is empty, oversized, invalid UTF-8, or contains control characters")
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be absolute and clean")
	}
	return nil
}

func canonicalEnvironment(value Environment) ([]string, error) {
	if len(value) > len(allowedEnvironmentKeys) {
		return nil, fmt.Errorf("%w: too many entries", ErrInvalidEnvironment)
	}
	seen := make(map[string]struct{}, len(value))
	result := make([]string, 0, len(value))
	for _, entry := range value {
		if len(entry) > maxEnvironmentSize || !utf8.ValidString(entry) || strings.IndexFunc(entry, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return nil, fmt.Errorf("%w: entry has invalid encoding or control characters", ErrInvalidEnvironment)
		}
		key, _, found := strings.Cut(entry, "=")
		if !found || !environmentKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("%w: invalid key", ErrInvalidEnvironment)
		}
		if _, duplicate := seen[key]; duplicate {
			return nil, fmt.Errorf("%w: duplicate key %q", ErrInvalidEnvironment, key)
		}
		if _, allowed := allowedEnvironmentKeys[key]; !allowed {
			return nil, fmt.Errorf("%w: key %q is not allowlisted", ErrInvalidEnvironment, key)
		}
		seen[key] = struct{}{}
		result = append(result, entry)
	}
	sort.Strings(result)
	return result, nil
}

func classify(action string, value runner.Result, runError error) Result {
	result := Result{
		Action:          action,
		Started:         value.Started,
		Stdout:          value.Stdout,
		Stderr:          value.Stderr,
		StdoutTruncated: value.StdoutTruncated,
		StderrTruncated: value.StderrTruncated,
	}
	switch {
	case errors.Is(runError, context.DeadlineExceeded):
		result.Outcome = OutcomeTimedOut
	case errors.Is(runError, context.Canceled):
		result.Outcome = OutcomeSignaled
	case value.Started && value.ExitCode >= 0:
		result.Outcome = OutcomeExited
		exitCode := value.ExitCode
		result.ExitCode = &exitCode
	case !value.Started:
		result.Outcome = OutcomeStartError
	default:
		result.Outcome = OutcomeUnknown
	}
	return result
}
