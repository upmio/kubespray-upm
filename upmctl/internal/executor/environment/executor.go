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
	"strconv"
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

type GuestBaselineExpectation struct {
	TimeZone           string
	RequireVolumeGroup bool
	VolumeGroup        string
	DataDiskCount      int
	DataDiskSizeGiB    int
}

type StorageDeviceObservation struct {
	StableID     string
	Device       string
	SizeBytes    int64
	RootDevice   bool
	Mounted      bool
	HasSignature bool
	ExistingPV   bool
	ExistingVG   string
}

type StoragePreconditionState struct {
	Complete                bool
	ExpectedCount           int
	ExpectedSizeBytes       int64
	ExpectedVolumeGroup     string
	MatchedStableIDCount    int
	TargetVolumeGroupExists bool
	Devices                 []StorageDeviceObservation
	Findings                []string
}

type GuestBaselineState struct {
	Complete             bool
	TimeZone             string
	LocalRTC             string
	NTP                  bool
	NTPSynchronized      bool
	ChronydActive        bool
	ChronydEnabled       bool
	SwapDisabled         bool
	FirewalldInactive    bool
	VolumeGroupReady     bool
	ObservedVolumeGroups []string
	Findings             []string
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

var (
	guestTimeZonePattern         = regexp.MustCompile(`^[A-Za-z0-9_+.-]+(?:/[A-Za-z0-9_+.-]+)+$`)
	guestObservedTimeZonePattern = regexp.MustCompile(`^[A-Za-z0-9_+.-]+(?:/[A-Za-z0-9_+.-]+)*$`)
	guestVGPattern               = regexp.MustCompile(`^[A-Za-z0-9_+][A-Za-z0-9_.+-]{0,126}$`)
	guestCountPattern            = regexp.MustCompile(`^[0-9]{1,6}$`)
	guestDevicePattern           = regexp.MustCompile(`^/dev/[A-Za-z0-9._+:/-]{1,240}$`)
	guestStableIDPattern         = regexp.MustCompile(`^/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-[0-7]$`)
)

const (
	guestBaselineProvisioners       = "upmctl-rocky-network,upmctl-disable-swap,upmctl-disable-firewalld,upmctl-set-rtc-utc,upmctl-set-timezone"
	guestBaselineStorageProvisioner = "upmctl-safe-storage-vg"
)

const guestBaselineObservationScript = `set -u; printf 'UPMCTL_GUEST_BASELINE_TIMEZONE=%s\n' "$(timedatectl show -p Timezone --value)"; printf 'UPMCTL_GUEST_BASELINE_LOCAL_RTC=%s\n' "$(timedatectl show -p LocalRTC --value)"; printf 'UPMCTL_GUEST_BASELINE_NTP=%s\n' "$(timedatectl show -p NTP --value)"; printf 'UPMCTL_GUEST_BASELINE_NTP_SYNCHRONIZED=%s\n' "$(timedatectl show -p NTPSynchronized --value)"; printf 'UPMCTL_GUEST_BASELINE_CHRONYD_ACTIVE=%s\n' "$(systemctl is-active chronyd 2>/dev/null || true)"; printf 'UPMCTL_GUEST_BASELINE_CHRONYD_ENABLED=%s\n' "$(systemctl is-enabled chronyd 2>/dev/null || true)"; printf 'UPMCTL_GUEST_BASELINE_SWAP_DEVICES=%s\n' "$(swapon --noheadings | wc -l | tr -d ' ')"; printf 'UPMCTL_GUEST_BASELINE_FIREWALLD_ACTIVE=%s\n' "$(systemctl is-active firewalld 2>/dev/null || true)"; printf 'UPMCTL_GUEST_BASELINE_VOLUME_GROUPS=%s\n' "$(sudo vgs --noheadings -o vg_name 2>/dev/null | xargs | tr ' ' ',')"`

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

// GuestBaseline applies the fixed host-independent Vagrant shell baseline,
// including network, service, clock, swap, firewall and configured VG setup.
// It deliberately excludes the full Kubespray Ansible provisioner.
func (e *Executor) GuestBaseline(ctx context.Context, executable, workspace, node string, expectation GuestBaselineExpectation, env Environment) (Result, error) {
	if err := validateNode(node); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	if err := validateGuestBaselineExpectation(expectation); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	provisioners := guestBaselineProvisioners
	if expectation.RequireVolumeGroup {
		provisioners = strings.Replace(provisioners, "upmctl-disable-swap", guestBaselineStorageProvisioner+",upmctl-disable-swap", 1)
	}
	return e.run(ctx, executable, workspace, env, CommandTimeout, []string{"provision", node, "--provision-with", provisioners})
}

func validateGuestBaselineExpectation(expectation GuestBaselineExpectation) error {
	if !guestTimeZonePattern.MatchString(expectation.TimeZone) {
		return fmt.Errorf("guest baseline expectation has an invalid timezone")
	}
	if expectation.RequireVolumeGroup {
		if !guestVGPattern.MatchString(expectation.VolumeGroup) || expectation.DataDiskCount < 1 || expectation.DataDiskCount > 8 || expectation.DataDiskSizeGiB < 1 || expectation.DataDiskSizeGiB > 16384 {
			return fmt.Errorf("guest baseline expectation has invalid storage parameters")
		}
	} else if expectation.VolumeGroup != "" || expectation.DataDiskCount != 0 || expectation.DataDiskSizeGiB != 0 {
		return fmt.Errorf("guest baseline storage expectation is inconsistent")
	}
	return nil
}

// InspectStoragePrecondition observes only the declared libvirt-owned stable
// device IDs. It runs before the named storage provisioner and returns bounded
// structured evidence; it never initializes or rewrites a block device.
func (e *Executor) InspectStoragePrecondition(ctx context.Context, executable, workspace, node string, expectation GuestBaselineExpectation, env Environment) (StoragePreconditionState, error) {
	if err := validateNode(node); err != nil {
		return StoragePreconditionState{}, err
	}
	if err := validateGuestBaselineExpectation(expectation); err != nil || !expectation.RequireVolumeGroup {
		if err != nil {
			return StoragePreconditionState{}, err
		}
		return StoragePreconditionState{}, fmt.Errorf("storage precondition requires declared data disks and volume group")
	}
	script := storagePreconditionObservationScript(expectation)
	result, err := e.run(ctx, executable, workspace, env, CommandTimeout, []string{"ssh", node, "-c", script})
	if err != nil || !result.SuccessfulExit() {
		if err != nil {
			return StoragePreconditionState{}, fmt.Errorf("inspect storage precondition: %w", err)
		}
		return StoragePreconditionState{}, fmt.Errorf("inspect storage precondition: Vagrant SSH exited without a successful receipt")
	}
	return parseStoragePrecondition(result.Stdout, expectation)
}

func storagePreconditionObservationScript(expectation GuestBaselineExpectation) string {
	expectedBytes := int64(expectation.DataDiskSizeGiB) * 1024 * 1024 * 1024
	return fmt.Sprintf(`set -eu
prefix=/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-
expected_vg='%s'
for command in blockdev findmnt grep lsblk pvs readlink sudo tr udevadm vgs wipefs; do
  command -v "$command" >/dev/null 2>&1 || exit 70
done
sudo udevadm settle --timeout=30
printf 'UPMCTL_STORAGE_EXPECTED_COUNT=%%s\n' '%d'
printf 'UPMCTL_STORAGE_EXPECTED_SIZE_BYTES=%%s\n' '%d'
printf 'UPMCTL_STORAGE_EXPECTED_VG=%%s\n' "$expected_vg"
matched=0
for path in "${prefix}"*; do
  [ -L "$path" ] || continue
  matched=$((matched+1))
done
printf 'UPMCTL_STORAGE_MATCHED_COUNT=%%s\n' "$matched"
vg_matches=$(sudo vgs --readonly --noheadings -o vg_name --select "vg_name=$expected_vg")
if printf '%%s' "$vg_matches" | grep -q '[^[:space:]]'; then vg_exists=yes; else vg_exists=no; fi
printf 'UPMCTL_STORAGE_TARGET_VG_EXISTS=%%s\n' "$vg_exists"
root_source=$(findmnt -n -o SOURCE /)
root_source=$(readlink -f "$root_source")
root_ancestry=$(lsblk -snrpo NAME "$root_source")
i=0
while [ "$i" -lt %d ]; do
  stable_id="${prefix}${i}"
  device=$(readlink -f "$stable_id" 2>/dev/null || true)
  size=0; root=no; mounted=no; signature=no; pv=no; pv_vg=''
  if [ -n "$device" ] && [ -b "$device" ]; then
    size=$(sudo blockdev --getsize64 "$device")
    if printf '%%s\n' "$root_ancestry" | grep -Fxq "$device"; then root=yes; fi
    mountpoints=$(lsblk -nrpo MOUNTPOINTS "$device")
    if printf '%%s' "$mountpoints" | grep -q '[^[:space:]]'; then mounted=yes; fi
    signatures=$(sudo wipefs --no-act --noheadings --output TYPE "$device")
    if printf '%%s' "$signatures" | grep -q '[^[:space:]]'; then signature=yes; fi
    pv_matches=$(sudo pvs --readonly --noheadings -o pv_name --select "pv_name=$device")
    if printf '%%s' "$pv_matches" | grep -q '[^[:space:]]'; then
      pv=yes
      pv_vg=$(sudo pvs --readonly --noheadings -o vg_name --select "pv_name=$device")
      pv_vg=$(printf '%%s' "$pv_vg" | tr -d '[:space:]')
    fi
  fi
  printf 'UPMCTL_STORAGE_DEVICE=%%s|%%s|%%s|%%s|%%s|%%s|%%s|%%s\n' "$stable_id" "$device" "$size" "$root" "$mounted" "$signature" "$pv" "$pv_vg"
  i=$((i+1))
done`, expectation.VolumeGroup, expectation.DataDiskCount, expectedBytes, expectation.DataDiskCount)
}

// InspectGuestBaseline reads the fixed guest baseline surface after the shell
// provisioners complete. The command is observation-only and every value is
// parsed into a bounded typed result before it can enter an Operation journal.
func (e *Executor) InspectGuestBaseline(ctx context.Context, executable, workspace, node string, expectation GuestBaselineExpectation, env Environment) (GuestBaselineState, error) {
	if err := validateNode(node); err != nil {
		return GuestBaselineState{}, err
	}
	if !guestTimeZonePattern.MatchString(expectation.TimeZone) {
		return GuestBaselineState{}, fmt.Errorf("guest baseline expectation has an invalid timezone")
	}
	if expectation.RequireVolumeGroup && !guestVGPattern.MatchString(expectation.VolumeGroup) {
		return GuestBaselineState{}, fmt.Errorf("guest baseline expectation has an invalid volume group")
	}
	result, err := e.run(ctx, executable, workspace, env, CommandTimeout, []string{"ssh", node, "-c", guestBaselineObservationScript})
	if err != nil || !result.SuccessfulExit() {
		if err != nil {
			return GuestBaselineState{}, fmt.Errorf("inspect guest baseline: %w", err)
		}
		return GuestBaselineState{}, fmt.Errorf("inspect guest baseline: Vagrant SSH exited without a successful receipt")
	}
	return parseGuestBaseline(result.Stdout, expectation)
}

func parseGuestBaseline(output string, expectation GuestBaselineExpectation) (GuestBaselineState, error) {
	const prefix = "UPMCTL_GUEST_BASELINE_"
	required := []string{"TIMEZONE", "LOCAL_RTC", "NTP", "NTP_SYNCHRONIZED", "CHRONYD_ACTIVE", "CHRONYD_ENABLED", "SWAP_DEVICES", "FIREWALLD_ACTIVE", "VOLUME_GROUPS"}
	allowed := make(map[string]struct{}, len(required))
	for _, key := range required {
		allowed[key] = struct{}{}
	}
	values := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		key, value, found := strings.Cut(strings.TrimPrefix(line, prefix), "=")
		if !found || key == "" || len(value) > 512 {
			return GuestBaselineState{}, fmt.Errorf("guest baseline observation is malformed")
		}
		if _, known := allowed[key]; !known {
			return GuestBaselineState{}, fmt.Errorf("guest baseline observation contains unknown field %q", key)
		}
		if _, duplicate := values[key]; duplicate {
			return GuestBaselineState{}, fmt.Errorf("guest baseline observation contains duplicate field %q", key)
		}
		values[key] = value
	}
	for _, key := range required {
		if _, found := values[key]; !found {
			return GuestBaselineState{}, fmt.Errorf("guest baseline observation is missing field %q", key)
		}
	}
	if !guestObservedTimeZonePattern.MatchString(values["TIMEZONE"]) || !oneOfGuestValue(values["LOCAL_RTC"], "yes", "no") ||
		!oneOfGuestValue(values["NTP"], "yes", "no") || !oneOfGuestValue(values["NTP_SYNCHRONIZED"], "yes", "no") ||
		!oneOfGuestValue(values["CHRONYD_ACTIVE"], "active", "inactive", "failed", "unknown") ||
		!oneOfGuestValue(values["CHRONYD_ENABLED"], "enabled", "disabled", "static", "masked", "indirect", "generated", "transient") ||
		!guestCountPattern.MatchString(values["SWAP_DEVICES"]) || !oneOfGuestValue(values["FIREWALLD_ACTIVE"], "active", "inactive", "failed", "unknown") {
		return GuestBaselineState{}, fmt.Errorf("guest baseline observation contains an invalid field value")
	}
	groups := []string{}
	if values["VOLUME_GROUPS"] != "" {
		seen := map[string]struct{}{}
		for _, group := range strings.Split(values["VOLUME_GROUPS"], ",") {
			if !guestVGPattern.MatchString(group) || len(groups) >= 32 {
				return GuestBaselineState{}, fmt.Errorf("guest baseline observation contains invalid volume group")
			}
			if _, duplicate := seen[group]; duplicate {
				return GuestBaselineState{}, fmt.Errorf("guest baseline observation contains duplicate volume group")
			}
			seen[group] = struct{}{}
			groups = append(groups, group)
		}
	}
	state := GuestBaselineState{
		TimeZone: values["TIMEZONE"], LocalRTC: values["LOCAL_RTC"],
		NTP: values["NTP"] == "yes", NTPSynchronized: values["NTP_SYNCHRONIZED"] == "yes",
		ChronydActive: values["CHRONYD_ACTIVE"] == "active", ChronydEnabled: values["CHRONYD_ENABLED"] == "enabled",
		SwapDisabled: values["SWAP_DEVICES"] == "0", FirewalldInactive: values["FIREWALLD_ACTIVE"] == "inactive",
		VolumeGroupReady: !expectation.RequireVolumeGroup, ObservedVolumeGroups: groups,
	}
	for _, group := range groups {
		if expectation.RequireVolumeGroup && group == expectation.VolumeGroup {
			state.VolumeGroupReady = true
		}
	}
	checks := []struct {
		ok   bool
		code string
	}{
		{state.TimeZone == expectation.TimeZone, "GUEST_BASELINE_TIMEZONE_MISMATCH"},
		{state.LocalRTC == "no", "GUEST_BASELINE_LOCAL_RTC_INVALID"},
		{state.NTP, "GUEST_BASELINE_NTP_INACTIVE"},
		{state.NTPSynchronized, "GUEST_BASELINE_NTP_UNSYNCHRONIZED"},
		{state.ChronydActive, "GUEST_BASELINE_CHRONYD_INACTIVE"},
		{state.ChronydEnabled, "GUEST_BASELINE_CHRONYD_DISABLED"},
		{state.SwapDisabled, "GUEST_BASELINE_SWAP_ACTIVE"},
		{state.FirewalldInactive, "GUEST_BASELINE_FIREWALLD_ACTIVE"},
		{state.VolumeGroupReady, "GUEST_BASELINE_VOLUME_GROUP_MISSING"},
	}
	for _, check := range checks {
		if !check.ok {
			state.Findings = append(state.Findings, check.code)
		}
	}
	state.Complete = len(state.Findings) == 0
	return state, nil
}

func parseStoragePrecondition(output string, expectation GuestBaselineExpectation) (StoragePreconditionState, error) {
	if err := validateGuestBaselineExpectation(expectation); err != nil || !expectation.RequireVolumeGroup {
		return StoragePreconditionState{}, fmt.Errorf("storage precondition expectation is invalid")
	}
	const prefix = "UPMCTL_STORAGE_"
	scalars := map[string]string{}
	devices := []StorageDeviceObservation{}
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		key, value, found := strings.Cut(strings.TrimPrefix(line, prefix), "=")
		if !found || key == "" || len(value) > 1024 {
			return StoragePreconditionState{}, fmt.Errorf("storage precondition observation is malformed")
		}
		if key == "DEVICE" {
			parts := strings.Split(value, "|")
			if len(parts) != 8 || len(devices) >= 8 || !guestStableIDPattern.MatchString(parts[0]) || (parts[1] != "" && !guestDevicePattern.MatchString(parts[1])) || !regexp.MustCompile(`^[0-9]{1,20}$`).MatchString(parts[2]) || !oneOfGuestValue(parts[3], "yes", "no") || !oneOfGuestValue(parts[4], "yes", "no") || !oneOfGuestValue(parts[5], "yes", "no") || !oneOfGuestValue(parts[6], "yes", "no") || (parts[7] != "" && !guestVGPattern.MatchString(parts[7])) {
				return StoragePreconditionState{}, fmt.Errorf("storage precondition device observation is invalid")
			}
			size, err := strconv.ParseInt(parts[2], 10, 64)
			if err != nil || size < 0 {
				return StoragePreconditionState{}, fmt.Errorf("storage precondition device size is invalid")
			}
			devices = append(devices, StorageDeviceObservation{StableID: parts[0], Device: parts[1], SizeBytes: size, RootDevice: parts[3] == "yes", Mounted: parts[4] == "yes", HasSignature: parts[5] == "yes", ExistingPV: parts[6] == "yes", ExistingVG: parts[7]})
			continue
		}
		if !oneOfGuestValue(key, "EXPECTED_COUNT", "EXPECTED_SIZE_BYTES", "EXPECTED_VG", "MATCHED_COUNT", "TARGET_VG_EXISTS") {
			return StoragePreconditionState{}, fmt.Errorf("storage precondition observation contains unknown field %q", key)
		}
		if _, duplicate := scalars[key]; duplicate {
			return StoragePreconditionState{}, fmt.Errorf("storage precondition observation contains duplicate field %q", key)
		}
		scalars[key] = value
	}
	for _, key := range []string{"EXPECTED_COUNT", "EXPECTED_SIZE_BYTES", "EXPECTED_VG", "MATCHED_COUNT", "TARGET_VG_EXISTS"} {
		if _, found := scalars[key]; !found {
			return StoragePreconditionState{}, fmt.Errorf("storage precondition observation is missing field %q", key)
		}
	}
	expectedCount, countErr := strconv.Atoi(scalars["EXPECTED_COUNT"])
	expectedSize, sizeErr := strconv.ParseInt(scalars["EXPECTED_SIZE_BYTES"], 10, 64)
	matchedCount, matchedErr := strconv.Atoi(scalars["MATCHED_COUNT"])
	if countErr != nil || sizeErr != nil || matchedErr != nil || expectedCount < 1 || expectedCount > 8 || expectedSize < 1 || matchedCount < 0 || matchedCount > 64 || scalars["EXPECTED_VG"] != expectation.VolumeGroup || !oneOfGuestValue(scalars["TARGET_VG_EXISTS"], "yes", "no") {
		return StoragePreconditionState{}, fmt.Errorf("storage precondition scalar observation is invalid")
	}
	wantSize := int64(expectation.DataDiskSizeGiB) * 1024 * 1024 * 1024
	state := StoragePreconditionState{ExpectedCount: expectedCount, ExpectedSizeBytes: expectedSize, ExpectedVolumeGroup: scalars["EXPECTED_VG"], MatchedStableIDCount: matchedCount, TargetVolumeGroupExists: scalars["TARGET_VG_EXISTS"] == "yes", Devices: devices}
	addFinding := func(condition bool, code string) {
		if condition {
			state.Findings = append(state.Findings, code)
		}
	}
	addFinding(expectedCount != expectation.DataDiskCount || len(devices) != expectation.DataDiskCount, "STORAGE_PRECONDITION_DEVICE_COUNT_INVALID")
	addFinding(expectedSize != wantSize, "STORAGE_PRECONDITION_EXPECTED_SIZE_INVALID")
	addFinding(matchedCount != expectation.DataDiskCount, "STORAGE_PRECONDITION_STABLE_ID_MAPPING_INVALID")
	addFinding(state.TargetVolumeGroupExists, "STORAGE_PRECONDITION_TARGET_VG_EXISTS")
	seenDevices := map[string]struct{}{}
	for index, device := range devices {
		wantID := fmt.Sprintf("/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-%d", index)
		addFinding(device.StableID != wantID || device.Device == "", "STORAGE_PRECONDITION_STABLE_ID_MISSING_OR_UNEXPECTED")
		if device.Device != "" {
			if _, duplicate := seenDevices[device.Device]; duplicate {
				addFinding(true, "STORAGE_PRECONDITION_DUPLICATE_DEVICE")
			}
			seenDevices[device.Device] = struct{}{}
		}
		addFinding(device.SizeBytes != wantSize, "STORAGE_PRECONDITION_DEVICE_SIZE_MISMATCH")
		addFinding(device.RootDevice, "STORAGE_PRECONDITION_ROOT_DEVICE")
		addFinding(device.Mounted, "STORAGE_PRECONDITION_DEVICE_MOUNTED")
		addFinding(device.HasSignature, "STORAGE_PRECONDITION_DEVICE_SIGNATURE_PRESENT")
		addFinding(device.ExistingPV || device.ExistingVG != "", "STORAGE_PRECONDITION_FOREIGN_LVM_PRESENT")
	}
	state.Findings = uniqueStrings(state.Findings)
	state.Complete = len(state.Findings) == 0
	return state, nil
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func oneOfGuestValue(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if value == candidate {
			return true
		}
	}
	return false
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
