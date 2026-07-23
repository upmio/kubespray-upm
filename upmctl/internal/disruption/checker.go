package disruption

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/upmio/kubespray-upm/upmctl/internal/digest"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

var (
	ErrRunnerRequired        = errors.New("disruption: runner is required")
	ErrInvalidKubectlPath    = errors.New("disruption: kubectl path is invalid")
	ErrInvalidKubeconfigPath = errors.New("disruption: kubeconfig path is invalid")
	ErrInvalidNode           = errors.New("disruption: node is invalid")
	ErrInvalidTimeout        = errors.New("disruption: timeout is invalid")
	ErrQueryFailed           = errors.New("disruption: Kubernetes query failed")
	ErrOutputLimitExceeded   = errors.New("disruption: kubectl output limit exceeded")
	ErrInvalidResponse       = errors.New("disruption: Kubernetes response is invalid")
	ErrDerivedOutputLimit    = errors.New("disruption: derived output limit exceeded")
	ErrInvalidResult         = errors.New("disruption: result is invalid")

	nodeNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?$`)
)

type query struct {
	resource string
	allNS    bool
	kind     string
}

var closedQueries = []query{
	{resource: "nodes", kind: "NodeList"},
	{resource: "pods", allNS: true, kind: "PodList"},
	{resource: "poddisruptionbudgets.policy", allNS: true, kind: "PodDisruptionBudgetList"},
	{resource: "persistentvolumes", kind: "PersistentVolumeList"},
	{resource: "persistentvolumeclaims", allNS: true, kind: "PersistentVolumeClaimList"},
	{resource: "storageclasses.storage.k8s.io", kind: "StorageClassList"},
	{resource: "volumeattachments.storage.k8s.io", kind: "VolumeAttachmentList"},
}

type Checker struct {
	runner runner.Runner
}

func New(commandRunner runner.Runner) (*Checker, error) {
	if commandRunner == nil {
		return nil, ErrRunnerRequired
	}
	return &Checker{runner: commandRunner}, nil
}

// Check executes only the seven closed kubectl get commands in closedQueries.
// A result is safe only when all data was retrieved and every derived blocker
// is absent. Raw Kubernetes responses and stderr are never returned.
func (c *Checker) Check(ctx context.Context, request Request) (Result, error) {
	result := emptyResult()
	if c == nil || c.runner == nil {
		return result, ErrRunnerRequired
	}
	if err := validateRequest(request); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return c.queryFailure(result, request.Node, err)
	}

	queryContext, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	var resources resourceSet
	for queryIndex, observation := range closedQueries {
		args := []string{"--kubeconfig", request.Kubeconfig, "get", observation.resource}
		if observation.allNS {
			args = append(args, "--all-namespaces")
		}
		args = append(args, "-o", "json")
		runResult, err := c.runner.Run(queryContext, runner.Command{
			Executable:                request.KubectlExecutable,
			Args:                      args,
			Env:                       []string{},
			CleanEnv:                  true,
			RequireAbsoluteExecutable: true,
			MaxOutputBytes:            MaxOutputBytes,
		})
		if err != nil {
			return c.queryFailure(result, observation.resource, err)
		}
		if !runResult.Started || runResult.ExitCode != 0 {
			return c.queryFailure(result, observation.resource, ErrQueryFailed)
		}
		if runResult.StdoutTruncated || runResult.StderrTruncated ||
			int64(len(runResult.Stdout)) > MaxOutputBytes || int64(len(runResult.Stderr)) > MaxOutputBytes {
			result.Findings = append(result.Findings, blocker(FindingOutputLimitExceeded, observation.resource, "A Kubernetes read exceeded the fixed output limit"))
			return finalize(result), ErrOutputLimitExceeded
		}
		if err := decodeResponse(&resources, queryIndex, runResult.Stdout); err != nil {
			// Drop the only raw-output-holding value before returning a derived
			// finding. Neither stdout nor stderr enters Result or the error.
			runResult = runner.Result{}
			result.Findings = append(result.Findings, blocker(FindingInvalidResponse, observation.resource, "A Kubernetes read returned incomplete or ambiguous JSON"))
			return finalize(result), fmt.Errorf("%w: %s response did not satisfy the closed contract", ErrInvalidResponse, observation.resource)
		}
		// Do not retain stdout or stderr after parsing the bounded response.
		runResult = runner.Result{}
	}

	result, err := evaluate(request.Node, resources)
	if err != nil {
		return finalize(result), err
	}
	return finalize(result), nil
}

func decodeResponse(set *resourceSet, index int, response string) error {
	var err error
	switch index {
	case 0:
		set.nodes, err = decodeList[node](response, closedQueries[index].kind)
	case 1:
		set.pods, err = decodeList[pod](response, closedQueries[index].kind)
	case 2:
		set.pdbs, err = decodeList[podDisruptionBudget](response, closedQueries[index].kind)
	case 3:
		set.pvs, err = decodeList[persistentVolume](response, closedQueries[index].kind)
	case 4:
		set.pvcs, err = decodeList[persistentVolumeClaim](response, closedQueries[index].kind)
	case 5:
		set.storageClasses, err = decodeList[storageClass](response, closedQueries[index].kind)
	case 6:
		set.volumeAttachments, err = decodeList[volumeAttachment](response, closedQueries[index].kind)
	default:
		return errors.New("query index is outside the closed query set")
	}
	return err
}

func (c *Checker) queryFailure(result Result, resource string, err error) (Result, error) {
	code := FindingQueryFailed
	message := "A required Kubernetes read failed"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		code = FindingQueryTimedOut
		message = "A required Kubernetes read timed out"
	case errors.Is(err, context.Canceled):
		code = FindingQueryCanceled
		message = "A required Kubernetes read was canceled"
	}
	result.Findings = append(result.Findings, blocker(code, resource, message))
	return finalize(result), fmt.Errorf("%w: %w", ErrQueryFailed, err)
}

func emptyResult() Result {
	return Result{Snapshot: Snapshot{
		TargetPods: []PodSnapshot{}, PersistentVolumes: []PersistentVolumeSnapshot{}, PDBs: []PDBSnapshot{},
	}, Findings: []Finding{}}
}

func finalize(result Result) Result {
	result = canonicalResult(result)
	value, err := ResultDigest(result)
	if err == nil {
		result.Digest = value
	}
	return result
}

// ResultDigest returns the digest of the canonical safe-to-persist disruption
// projection. It never includes raw kubectl stdout/stderr or a kubeconfig.
func ResultDigest(result Result) (string, error) {
	canonical := canonicalResult(result)
	semantic := struct {
		Snapshot Snapshot  `json:"snapshot"`
		Findings []Finding `json:"findings"`
		Safe     bool      `json:"safe"`
	}{Snapshot: canonical.Snapshot, Findings: canonical.Findings, Safe: canonical.Safe}
	return digest.Sum(semantic)
}

// ValidateResult verifies the persisted form of a disruption result. It is
// used at Plan/Operation boundaries so a schema-valid reordered or edited
// evidence object cannot claim the digest of a different safety observation.
// It proves internal integrity, not freshness; callers still must make a new
// Checker.Check observation before any mutation.
func ValidateResult(result Result) error {
	if !validDigest(result.Digest) {
		return fmt.Errorf("%w: digest is invalid", ErrInvalidResult)
	}
	canonical := canonicalResult(result)
	if canonical.Safe != result.Safe {
		return fmt.Errorf("%w: safe flag does not match complete/blocker state", ErrInvalidResult)
	}
	canonical.Digest = result.Digest
	if !reflect.DeepEqual(result, canonical) {
		return fmt.Errorf("%w: evidence is not in canonical order", ErrInvalidResult)
	}
	want, err := ResultDigest(result)
	if err != nil {
		return fmt.Errorf("%w: calculate digest: %v", ErrInvalidResult, err)
	}
	if result.Digest != want {
		return fmt.Errorf("%w: digest does not match safety evidence", ErrInvalidResult)
	}
	if result.Snapshot.TargetNode.Name == "" || result.Snapshot.TargetNode.UID == "" {
		return fmt.Errorf("%w: target Node identity is incomplete", ErrInvalidResult)
	}
	if len(result.Snapshot.TargetPods) > MaxTargetPods || len(result.Findings) > MaxFindings {
		return fmt.Errorf("%w: derived evidence exceeds a fixed bound", ErrInvalidResult)
	}
	return nil
}

func canonicalResult(result Result) Result {
	result = cloneResult(result)
	normalizeResult(&result)
	result.Safe = result.Snapshot.Complete && !hasBlocker(result.Findings)
	result.Digest = ""
	return result
}

func cloneResult(value Result) Result {
	result := value
	result.Findings = cloneFindings(value.Findings)
	result.Snapshot.TargetPods = clonePods(value.Snapshot.TargetPods)
	for index := range result.Snapshot.TargetPods {
		result.Snapshot.TargetPods[index].PersistentVolumeClaims = cloneStrings(value.Snapshot.TargetPods[index].PersistentVolumeClaims)
	}
	result.Snapshot.PersistentVolumes = clonePersistentVolumes(value.Snapshot.PersistentVolumes)
	result.Snapshot.PDBs = clonePDBs(value.Snapshot.PDBs)
	for index := range result.Snapshot.PDBs {
		result.Snapshot.PDBs[index].MatchedPods = cloneStrings(value.Snapshot.PDBs[index].MatchedPods)
	}
	return result
}

func cloneFindings(value []Finding) []Finding {
	if len(value) == 0 {
		return []Finding{}
	}
	return append([]Finding(nil), value...)
}

func clonePods(value []PodSnapshot) []PodSnapshot {
	if len(value) == 0 {
		return []PodSnapshot{}
	}
	return append([]PodSnapshot(nil), value...)
}

func clonePersistentVolumes(value []PersistentVolumeSnapshot) []PersistentVolumeSnapshot {
	if len(value) == 0 {
		return []PersistentVolumeSnapshot{}
	}
	return append([]PersistentVolumeSnapshot(nil), value...)
}

func clonePDBs(value []PDBSnapshot) []PDBSnapshot {
	if len(value) == 0 {
		return []PDBSnapshot{}
	}
	return append([]PDBSnapshot(nil), value...)
}

func cloneStrings(value []string) []string {
	if len(value) == 0 {
		return []string{}
	}
	return append([]string(nil), value...)
}

func validDigest(value string) bool {
	if len(value) != len("sha256:")+64 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	for _, character := range value[len("sha256:"):] {
		if character < '0' || character > 'f' || character > '9' && character < 'a' {
			return false
		}
	}
	return true
}

func validateRequest(request Request) error {
	if err := validateAbsoluteCleanPath(request.KubectlExecutable); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKubectlPath, err)
	}
	kubectlInfo, err := os.Lstat(request.KubectlExecutable)
	if err != nil || !kubectlInfo.Mode().IsRegular() || kubectlInfo.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%w: executable must be an available regular executable file", ErrInvalidKubectlPath)
	}
	resolvedKubectl, err := filepath.EvalSymlinks(request.KubectlExecutable)
	if err != nil || resolvedKubectl != request.KubectlExecutable {
		return fmt.Errorf("%w: executable must be canonical and must not be a symlink", ErrInvalidKubectlPath)
	}
	if err := validateAbsoluteCleanPath(request.Kubeconfig); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKubeconfigPath, err)
	}
	kubeconfigInfo, err := os.Lstat(request.Kubeconfig)
	if err != nil || !kubeconfigInfo.Mode().IsRegular() || kubeconfigInfo.Size() > MaxKubeconfigBytes {
		return fmt.Errorf("%w: file must be available, regular, and bounded", ErrInvalidKubeconfigPath)
	}
	resolvedKubeconfig, err := filepath.EvalSymlinks(request.Kubeconfig)
	if err != nil || resolvedKubeconfig != request.Kubeconfig {
		return fmt.Errorf("%w: file must be canonical and must not be a symlink", ErrInvalidKubeconfigPath)
	}
	if len(request.Node) > 253 || !nodeNamePattern.MatchString(request.Node) || strings.Contains(request.Node, "..") {
		return fmt.Errorf("%w: %q", ErrInvalidNode, request.Node)
	}
	if request.Timeout <= 0 || request.Timeout > MaxTimeout {
		return fmt.Errorf("%w: %s is outside (0,%s]", ErrInvalidTimeout, request.Timeout, MaxTimeout)
	}
	return nil
}

func validateAbsoluteCleanPath(path string) error {
	if path == "" || len(path) > MaxPathBytes || !utf8.ValidString(path) || strings.IndexFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return errors.New("path is empty, oversized, invalid UTF-8, or contains control characters")
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be absolute and clean")
	}
	return nil
}
