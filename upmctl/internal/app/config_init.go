package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/upmio/kubespray-upm/upmctl/internal/environmentconfig"
)

// ConfigInitRequest deliberately contains only the two explicit file paths
// required for the non-interactive Phase 3b input flow. It has no workspace,
// provider, renderer, environment, command, or secret-value override.
type ConfigInitRequest struct {
	File   string
	Source string
}

// ConfigSummary is a safe, deterministic capacity preview. It is static
// configuration math, not a host-capacity, bridge, IP-allocation, or secret
// availability assertion.
type ConfigSummary struct {
	EnvironmentID        string `json:"environmentId"`
	NodeCount            int    `json:"nodeCount"`
	TotalCPU             int    `json:"totalCPU"`
	TotalMemoryMiB       int    `json:"totalMemoryMiB"`
	TotalDataDiskGiB     int    `json:"totalDataDiskGiB"`
	NetworkMode          string `json:"networkMode"`
	CNI                  string `json:"cni"`
	KubernetesVersion    string `json:"kubernetesVersion"`
	SecretReferenceCount int    `json:"secretReferenceCount"`
}

// SecretReferenceView is explicitly not a SecretReference. In particular it
// never includes the source path: local filesystem layout can itself be
// sensitive and the CLI must not echo it into output or logs.
type SecretReferenceView struct {
	Field        string `json:"field"`
	Provider     string `json:"provider"`
	Key          string `json:"key"`
	PathBasename string `json:"pathBasename"`
}

// ConfigInitResult is the public, redacted result of one newly published
// declarative configuration. The configuration body is intentionally absent;
// administrators read the private target file itself when they need to review
// it, and it can include secret-reference paths.
type ConfigInitResult struct {
	Disposition      string                `json:"disposition"`
	Path             string                `json:"path"`
	ConfigDigest     string                `json:"configDigest"`
	Summary          ConfigSummary         `json:"summary"`
	SecretReferences []SecretReferenceView `json:"secretReferences"`
}

// ConfigValidationCheck represents one of the five static configuration
// check groups. NOT_CHECKED communicates a deliberately deferred live check;
// it must never be rendered as a successful host or cluster validation.
type ConfigValidationCheck struct {
	Group   string `json:"group"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

// ConfigValidationFinding is safe to render. The application sanitizes every
// decode error so arbitrary source field names, source bytes, secret values,
// and secret-reference paths never cross the public CLI boundary.
type ConfigValidationFinding struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// EnvironmentConfigValidation is independent from the legacy config.rb
// ConfigValidation result. Valid=false is a normal static validation outcome,
// not an infrastructure error, and CLI maps it to exit status 3 after writing
// this complete result envelope.
type EnvironmentConfigValidation struct {
	Path             string                    `json:"path"`
	ConfigDigest     string                    `json:"configDigest,omitempty"`
	Valid            bool                      `json:"valid"`
	Checks           []ConfigValidationCheck   `json:"checks"`
	Findings         []ConfigValidationFinding `json:"findings"`
	Summary          *ConfigSummary            `json:"summary,omitempty"`
	SecretReferences []SecretReferenceView     `json:"secretReferences,omitempty"`
}

// InitEnvironmentConfig validates an explicit source then publishes a
// normalized, readable JSON configuration without creating any workspace or
// invoking a runner. The safe publication primitive creates the target with
// no-overwrite semantics, so a concurrent initializer can never replace an
// existing configuration.
func (s *Service) InitEnvironmentConfig(ctx context.Context, request ConfigInitRequest) (ConfigInitResult, *Error) {
	if appErr := checkConfigContext(ctx); appErr != nil {
		return ConfigInitResult{}, appErr
	}
	if request.File == "" || request.Source == "" {
		return ConfigInitResult{}, &Error{Code: "UPMCTL_CONFIG_INVALID", Message: "configuration initialization requires explicit target and source files", Remediation: "use config init --file FILE --from SOURCE --non-interactive", ExitCode: 2}
	}

	config, appErr := loadEnvironmentConfig(request.Source)
	if appErr != nil {
		return ConfigInitResult{}, appErr
	}
	return s.PublishEnvironmentConfig(ctx, request.File, config)
}

// PublishEnvironmentConfig publishes a typed configuration through the same
// immutable private-file boundary as the non-interactive source flow. The
// wizard uses this method after collecting values from the controlling TTY;
// Normalize and strict readback remain mandatory here as a second safety
// boundary.
func (s *Service) PublishEnvironmentConfig(ctx context.Context, path string, config environmentconfig.EnvironmentConfig) (ConfigInitResult, *Error) {
	if appErr := checkConfigContext(ctx); appErr != nil {
		return ConfigInitResult{}, appErr
	}
	if strings.TrimSpace(path) == "" {
		return ConfigInitResult{}, &Error{Code: "UPMCTL_CONFIG_INVALID", Message: "configuration initialization requires an explicit target file", Remediation: "use config init --file FILE", ExitCode: 2}
	}
	normalized, err := environmentconfig.Normalize(config)
	if err != nil {
		return ConfigInitResult{}, invalidEnvironmentConfigError(err)
	}
	contents, err := renderEnvironmentConfig(normalized)
	if err != nil {
		return ConfigInitResult{}, &Error{Code: "UPMCTL_CONFIG_WRITE_FAILED", Message: "normalized configuration could not be rendered", Remediation: "correct the wizard values and retry", ExitCode: 70}
	}
	publishedPath, err := environmentconfig.Publish(path, contents)
	if err != nil {
		return ConfigInitResult{}, configFileError(err, path, "publish")
	}
	if appErr := checkConfigContext(ctx); appErr != nil {
		return ConfigInitResult{}, appErr
	}

	// Publish has already proved byte-for-byte readback. Decode the final path
	// again at the Application boundary so the public digest is tied to the
	// exact persisted representation rather than the in-memory source object.
	persisted, err := environmentconfig.LoadSource(publishedPath)
	if err != nil {
		return ConfigInitResult{}, configFileError(err, publishedPath, "read back")
	}
	digest, err := persisted.Digest()
	if err != nil {
		return ConfigInitResult{}, &Error{Code: "UPMCTL_CONFIG_WRITE_FAILED", Message: "published configuration digest could not be verified", Remediation: "inspect the target file and rerun config validate --file FILE", ExitCode: 70}
	}
	return configInitResult(publishedPath, digest, persisted), nil
}

// ValidateEnvironmentConfig validates an explicit declarative configuration.
// An invalid but safely readable document returns Valid=false with a complete
// safe result so a human or automation client can correct all findings in one
// pass. Unsafe file identities remain hard errors because no trustworthy input
// was available to validate.
func (s *Service) ValidateEnvironmentConfig(ctx context.Context, path string) (EnvironmentConfigValidation, *Error) {
	if appErr := checkConfigContext(ctx); appErr != nil {
		return EnvironmentConfigValidation{}, appErr
	}
	contents, err := environmentconfig.ReadSource(path)
	if err != nil {
		return EnvironmentConfigValidation{}, configFileError(err, path, "read")
	}
	if appErr := checkConfigContext(ctx); appErr != nil {
		return EnvironmentConfigValidation{}, appErr
	}
	config, err := environmentconfig.Decode(contents)
	if err != nil {
		return invalidEnvironmentConfigValidation(path, err), nil
	}
	digest, err := config.Digest()
	if err != nil {
		return EnvironmentConfigValidation{}, &Error{Code: "UPMCTL_CONFIG_WRITE_FAILED", Message: "configuration digest could not be computed", Remediation: "rerun config validate --file FILE; if the failure persists, preserve the file for support review", ExitCode: 70}
	}
	result := EnvironmentConfigValidation{
		Path:             path,
		ConfigDigest:     digest,
		Valid:            true,
		Checks:           validEnvironmentConfigChecks(),
		Findings:         []ConfigValidationFinding{},
		Summary:          configSummary(config),
		SecretReferences: secretReferenceViews(config),
	}
	return result, nil
}

func checkConfigContext(ctx context.Context) *Error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return &Error{Code: "UPMCTL_INTERRUPTED", Message: "configuration operation was interrupted", Remediation: "verify whether the target file was published, then rerun config validate --file FILE", ExitCode: 6}
	}
	return nil
}

func loadEnvironmentConfig(path string) (environmentconfig.EnvironmentConfig, *Error) {
	config, err := environmentconfig.LoadSource(path)
	if err == nil {
		return config, nil
	}
	if environmentconfig.FailureOf(err) != nil {
		return environmentconfig.EnvironmentConfig{}, configFileError(err, path, "read")
	}
	return environmentconfig.EnvironmentConfig{}, invalidEnvironmentConfigError(err)
}

func renderEnvironmentConfig(config environmentconfig.EnvironmentConfig) ([]byte, error) {
	normalized, err := environmentconfig.Normalize(config)
	if err != nil {
		return nil, err
	}
	contents, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(contents, '\n'), nil
}

func configInitResult(path, digest string, config environmentconfig.EnvironmentConfig) ConfigInitResult {
	return ConfigInitResult{
		Disposition:      "CREATED",
		Path:             path,
		ConfigDigest:     digest,
		Summary:          *configSummary(config),
		SecretReferences: secretReferenceViews(config),
	}
}

func configSummary(config environmentconfig.EnvironmentConfig) *ConfigSummary {
	topology := config.Spec.Topology
	resources := config.Spec.Virtualization.Resources
	ordinaryWorkers := topology.NodeCount - topology.ControlPlaneCount - topology.UPMServiceWorkerCount
	if ordinaryWorkers < 0 {
		ordinaryWorkers = 0
	}
	totalCPU := topology.ControlPlaneCount*resources.ControlPlane.CPU + topology.UPMServiceWorkerCount*resources.UPMServiceWorker.CPU + ordinaryWorkers*resources.Worker.CPU
	totalMemory := topology.ControlPlaneCount*resources.ControlPlane.MemoryMiB + topology.UPMServiceWorkerCount*resources.UPMServiceWorker.MemoryMiB + ordinaryWorkers*resources.Worker.MemoryMiB
	totalDisks := 0
	disks := config.Spec.Virtualization.DataDisks
	if disks.Enabled && disks.SizeGiB != nil {
		// The legacy Vagrantfile attaches data disks to every kube_node, which
		// includes the UPM service Worker but excludes the control-plane node.
		kubeNodes := topology.NodeCount - topology.ControlPlaneCount
		if kubeNodes > 0 {
			totalDisks = kubeNodes * disks.CountPerWorker * *disks.SizeGiB
		}
	}
	return &ConfigSummary{
		EnvironmentID: config.Metadata.EnvironmentID, NodeCount: topology.NodeCount,
		TotalCPU: totalCPU, TotalMemoryMiB: totalMemory, TotalDataDiskGiB: totalDisks,
		NetworkMode: config.Spec.Network.Mode, CNI: config.Spec.Kubernetes.CNI.Name,
		KubernetesVersion:    config.Spec.Kubernetes.Version,
		SecretReferenceCount: len(secretReferenceViews(config)),
	}
}

func secretReferenceViews(config environmentconfig.EnvironmentConfig) []SecretReferenceView {
	if config.Spec.Proxy == nil {
		return []SecretReferenceView{}
	}
	result := make([]SecretReferenceView, 0, 2)
	appendReference := func(field string, reference *environmentconfig.SecretReference) {
		if reference == nil {
			return
		}
		result = append(result, SecretReferenceView{
			Field: field, Provider: reference.Provider, Key: reference.Key,
			PathBasename: filepath.Base(reference.Path),
		})
	}
	appendReference("/spec/proxy/httpProxyRef", config.Spec.Proxy.HTTPProxyRef)
	appendReference("/spec/proxy/httpsProxyRef", config.Spec.Proxy.HTTPSProxyRef)
	return result
}

func validEnvironmentConfigChecks() []ConfigValidationCheck {
	return []ConfigValidationCheck{
		{Group: "schema", Status: "PASSED", Message: "strict JSON/YAML document decoding passed"},
		{Group: "semantics", Status: "PASSED", Message: "typed semantic validation and defaults passed"},
		{Group: "capacity", Status: "NOT_CHECKED", Message: "requires deploy-time host capacity observation"},
		{Group: "network", Status: "NOT_CHECKED", Message: "requires deploy-time bridge and address observation"},
		{Group: "secrets", Status: "NOT_CHECKED", Message: "only secret reference shape was checked; no secret file was read"},
	}
}

func invalidEnvironmentConfigValidation(path string, err error) EnvironmentConfigValidation {
	findings := safeConfigFindings(err)
	secretInvalid := false
	for _, finding := range findings {
		if strings.HasPrefix(finding.Field, "/spec/proxy/") {
			secretInvalid = true
			break
		}
	}
	secretStatus, secretMessage := "NOT_CHECKED", "only secret reference shape was not reached"
	if secretInvalid {
		secretStatus, secretMessage = "FAILED", "secret reference shape is invalid; no secret file was read"
	}
	return EnvironmentConfigValidation{
		Path: path, Valid: false, Findings: findings,
		Checks: []ConfigValidationCheck{
			{Group: "schema", Status: "FAILED", Message: "strict configuration decoding or static validation failed"},
			{Group: "semantics", Status: "NOT_CHECKED", Message: "not evaluated after invalid static configuration"},
			{Group: "capacity", Status: "NOT_CHECKED", Message: "requires deploy-time host capacity observation"},
			{Group: "network", Status: "NOT_CHECKED", Message: "requires deploy-time bridge and address observation"},
			{Group: "secrets", Status: secretStatus, Message: secretMessage},
		},
	}
}

func invalidEnvironmentConfigError(err error) *Error {
	findings := safeConfigFindings(err)
	code := "UPMCTL_CONFIG_INVALID"
	remediation := "correct the reported fields in the source configuration, then rerun config init"
	for _, finding := range findings {
		if strings.HasPrefix(finding.Field, "/spec/proxy/") {
			code = "UPMCTL_SECRET_REFERENCE_INVALID"
			remediation = "use only a clean absolute localFile secret reference path and supported key name, then rerun config init"
			break
		}
	}
	return &Error{
		Code: code, Message: "source EnvironmentConfig is invalid",
		Details: map[string]any{"findings": findings}, Remediation: remediation, ExitCode: 3,
	}
}

func safeConfigFindings(err error) []ConfigValidationFinding {
	var validation *environmentconfig.ValidationError
	if !errors.As(err, &validation) || len(validation.Findings) == 0 {
		return []ConfigValidationFinding{{Code: "DECODE", Field: "/", Message: "configuration content could not be decoded safely"}}
	}
	result := make([]ConfigValidationFinding, 0, len(validation.Findings))
	for _, finding := range validation.Findings {
		if finding.Code == "UNKNOWN" {
			// Unknown JSON/YAML keys are attacker-controlled strings. Do not put
			// them in a terminal, JSON envelope, or error detail.
			result = append(result, ConfigValidationFinding{Code: "UNKNOWN", Field: "/", Message: "configuration contains an unsupported field"})
			continue
		}
		result = append(result, ConfigValidationFinding{Code: finding.Code, Field: finding.Field, Message: finding.Message})
	}
	return result
}

func configFileError(err error, path, action string) *Error {
	failure := environmentconfig.FailureOf(err)
	if failure == nil {
		return &Error{Code: "UPMCTL_CONFIG_WRITE_FAILED", Message: "configuration file operation failed", Details: map[string]any{"path": path, "action": action}, Remediation: "inspect the filesystem and rerun config validate --file FILE", ExitCode: 70}
	}
	details := map[string]any{"path": path, "action": action}
	switch failure.Code {
	case environmentconfig.FailureTargetExists:
		return &Error{Code: "UPMCTL_CONFIG_EXISTS", Message: "configuration target already exists", Details: details, Remediation: "choose a new target path; config init never overwrites an existing file", ExitCode: 3}
	case environmentconfig.FailureSourceUnsafe, environmentconfig.FailureTargetUnsafe:
		return &Error{Code: "UPMCTL_CONFIG_SOURCE_UNSAFE", Message: "configuration source or target path is unsafe", Details: details, Remediation: "use an existing real parent directory and a regular non-symlink file path", ExitCode: 3}
	case environmentconfig.FailurePublish:
		return &Error{Code: "UPMCTL_CONFIG_WRITE_FAILED", Message: "configuration publication or readback failed", Details: details, Remediation: "inspect free space and filesystem health; do not overwrite the target, then rerun config validate --file FILE", ExitCode: 70}
	default:
		return &Error{Code: "UPMCTL_CONFIG_WRITE_FAILED", Message: "configuration file operation failed", Details: details, Remediation: "inspect the filesystem and rerun config validate --file FILE", ExitCode: 70}
	}
}
