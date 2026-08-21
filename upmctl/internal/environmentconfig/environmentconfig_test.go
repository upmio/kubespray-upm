package environmentconfig

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const validConfigJSON = `{
  "apiVersion": "upmctl.upm.io/v1alpha1",
  "kind": "EnvironmentConfig",
  "metadata": {"environmentId": "env-lab"},
  "spec": {
    "provider": "libvirt",
    "topology": {
      "prefix": "k8s",
      "controlPlaneCount": 1,
      "etcdCount": 1,
      "upmServiceWorkerCount": 1
    },
    "virtualization": {
      "guestOS": "rockylinux9",
      "timeZone": "Asia/Shanghai",
      "resources": {
        "controlPlane": {"cpu": 4, "memoryMiB": 4096},
        "upmServiceWorker": {"cpu": 4, "memoryMiB": 4096},
        "worker": {"cpu": 6, "memoryMiB": 8192}
      },
      "dataDisks": {"enabled": false, "countPerWorker": 0}
    },
    "network": {"mode": "nat", "dnsServers": ["8.8.8.8"]},
    "kubernetes": {"version": "1.36.1", "cni": {"name": "calico"}}
  }
}`

const validConfigYAML = `# Comments and key order must not affect the normalized result.
kind: EnvironmentConfig
apiVersion: upmctl.upm.io/v1alpha1
metadata:
  environmentId: env-lab
spec:
  kubernetes:
    cni:
      name: calico
    version: 1.36.1
  network:
    dnsServers:
      - 8.8.8.8
    mode: nat
  provider: libvirt
  virtualization:
    resources:
      worker: { memoryMiB: 8192, cpu: 6 }
      upmServiceWorker: { cpu: 4, memoryMiB: 4096 }
      controlPlane: { memoryMiB: 4096, cpu: 4 }
    dataDisks:
      countPerWorker: 0
      enabled: false
    timeZone: Asia/Shanghai
    guestOS: rockylinux9
  topology:
    upmServiceWorkerCount: 1
    etcdCount: 1
    controlPlaneCount: 1
    prefix: k8s
`

func TestDecodeJSONAndYAMLNormalizeIdentically(t *testing.T) {
	fromJSON, err := DecodeJSON([]byte(validConfigJSON))
	if err != nil {
		t.Fatalf("DecodeJSON() error = %v", err)
	}
	fromYAML, err := DecodeYAML([]byte(validConfigYAML))
	if err != nil {
		t.Fatalf("DecodeYAML() error = %v", err)
	}
	if !reflect.DeepEqual(fromJSON, fromYAML) {
		t.Fatalf("normalized values differ\nJSON: %#v\nYAML: %#v", fromJSON, fromYAML)
	}
	if fromJSON.Spec.Topology.NodeCount != DefaultNodeCount {
		t.Fatalf("nodeCount default = %d, want %d", fromJSON.Spec.Topology.NodeCount, DefaultNodeCount)
	}
	if fromJSON.Spec.Network.NodeAddressStart != DefaultNodeAddressStart {
		t.Fatalf("nodeAddressStart default = %d, want %d", fromJSON.Spec.Network.NodeAddressStart, DefaultNodeAddressStart)
	}
	if fromJSON.Spec.Kubernetes.Features == nil || !fromJSON.Spec.Kubernetes.Features.CertManager || fromJSON.Spec.Kubernetes.Features.LocalPathProvisioner {
		t.Fatalf("features defaults = %#v, want certManager=true and localPathProvisioner=false", fromJSON.Spec.Kubernetes.Features)
	}

	jsonCanonical, err := fromJSON.CanonicalJSON()
	if err != nil {
		t.Fatalf("JSON CanonicalJSON() error = %v", err)
	}
	yamlCanonical, err := fromYAML.CanonicalJSON()
	if err != nil {
		t.Fatalf("YAML CanonicalJSON() error = %v", err)
	}
	if string(jsonCanonical) != string(yamlCanonical) {
		t.Fatalf("canonical JSON differs\nJSON: %s\nYAML: %s", jsonCanonical, yamlCanonical)
	}
	jsonDigest, err := fromJSON.Digest()
	if err != nil {
		t.Fatalf("JSON Digest() error = %v", err)
	}
	yamlDigest, err := fromYAML.Digest()
	if err != nil {
		t.Fatalf("YAML Digest() error = %v", err)
	}
	if jsonDigest != yamlDigest {
		t.Fatalf("digests differ: JSON=%s YAML=%s", jsonDigest, yamlDigest)
	}
}

func TestDecodeSelectsJSONOrYAML(t *testing.T) {
	want, err := DecodeJSON([]byte(validConfigJSON))
	if err != nil {
		t.Fatalf("DecodeJSON() setup error = %v", err)
	}
	for name, contents := range map[string][]byte{
		"JSON": []byte(validConfigJSON),
		"YAML": []byte(validConfigYAML),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Decode(contents)
			if err != nil {
				t.Fatalf("Decode() error = %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Decode() = %#v, want %#v", got, want)
			}
		})
	}
}

func TestDecodeYAMLNormalizesSupportedIntegerSyntax(t *testing.T) {
	contents := strings.Replace(validConfigYAML, "    prefix: k8s", "    prefix: k8s\n    nodeCount: 0x5", 1)
	config, err := DecodeYAML([]byte(contents))
	if err != nil {
		t.Fatalf("DecodeYAML() error = %v", err)
	}
	if config.Spec.Topology.NodeCount != 5 {
		t.Fatalf("nodeCount = %d, want 5", config.Spec.Topology.NodeCount)
	}
}

func TestDecodeRejectsUnsafeJSONAndYAMLRepresentations(t *testing.T) {
	cases := []struct {
		name     string
		decode   func([]byte) (EnvironmentConfig, error)
		contents string
		contains string
	}{
		{
			name:     "JSON duplicate key",
			decode:   DecodeJSON,
			contents: `{"apiVersion":"upmctl.upm.io/v1alpha1","apiVersion":"other"}`,
			contains: "duplicate JSON object key",
		},
		{
			name:     "JSON null",
			decode:   DecodeJSON,
			contents: `{"apiVersion":null}`,
			contains: "null JSON values are not allowed",
		},
		{
			name:   "YAML duplicate key",
			decode: DecodeYAML,
			contents: `apiVersion: upmctl.upm.io/v1alpha1
apiVersion: another-version`,
			contains: "duplicate YAML mapping key",
		},
		{
			name:   "YAML anchor",
			decode: DecodeYAML,
			contents: `metadata: &metadata
  environmentId: env-lab`,
			contains: "YAML anchors are not allowed",
		},
		{
			name:     "YAML alias",
			decode:   DecodeYAML,
			contents: `metadata: *metadata`,
			contains: "YAML",
		},
		{
			name:   "YAML merge key",
			decode: DecodeYAML,
			contents: `metadata:
  <<: {environmentId: env-lab}`,
			contains: "YAML merge keys are not allowed",
		},
		{
			name:     "YAML null",
			decode:   DecodeYAML,
			contents: `apiVersion: null`,
			contains: "YAML null values are not allowed",
		},
		{
			name:     "YAML non JSON scalar",
			decode:   DecodeYAML,
			contents: `apiVersion: 2026-07-21`,
			contains: "YAML scalar type is not supported",
		},
		{
			name:   "YAML multiple documents",
			decode: DecodeYAML,
			contents: `---
apiVersion: upmctl.upm.io/v1alpha1
---
apiVersion: upmctl.upm.io/v1alpha2`,
			contains: "multiple YAML documents are not allowed",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.decode([]byte(test.contents)); err == nil {
				t.Fatal("decode error = nil, want rejection")
			} else if !strings.Contains(err.Error(), test.contains) {
				t.Fatalf("decode error = %q, want substring %q", err, test.contains)
			}
		})
	}
}

func TestDecodeRejectsUnknownAndCaseVariantFields(t *testing.T) {
	contents := strings.Replace(validConfigJSON, `"provider"`, `"Provider"`, 1)
	_, err := DecodeJSON([]byte(contents))
	requireFinding(t, err, "UNKNOWN", "/spec/Provider")

	contents = strings.Replace(validConfigYAML, "  provider: libvirt", "  provider: libvirt\n  unexpected: value", 1)
	_, err = DecodeYAML([]byte(contents))
	requireFinding(t, err, "UNKNOWN", "/spec/unexpected")
}

func TestDecodeReportsConditionalSemanticFindings(t *testing.T) {
	base, err := DecodeJSON([]byte(validConfigJSON))
	if err != nil {
		t.Fatalf("DecodeJSON() setup error = %v", err)
	}

	tests := []struct {
		name  string
		edit  func(*EnvironmentConfig)
		code  string
		field string
	}{
		{
			name: "bridge needs bridge settings",
			edit: func(config *EnvironmentConfig) {
				config.Spec.Network.Mode = "bridge"
				config.Spec.Network.Bridge = nil
			},
			code: "REQUIRED", field: "/spec/network/bridge",
		},
		{
			name: "calico rejects cilium settings",
			edit: func(config *EnvironmentConfig) {
				config.Spec.Kubernetes.CNI.Cilium = &CiliumConfig{}
			},
			code: "FORBIDDEN", field: "/spec/kubernetes/cni/cilium",
		},
		{
			name: "enabled cilium load balancer requires pool",
			edit: func(config *EnvironmentConfig) {
				config.Spec.Kubernetes.CNI = CNI{
					Name: "cilium",
					Cilium: &CiliumConfig{
						LoadBalancer: CiliumLoadBalancer{Enabled: true},
					},
				}
			},
			code: "REQUIRED", field: "/spec/kubernetes/cni/cilium/loadBalancer/poolName",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := base
			test.edit(&candidate)
			contents, err := json.Marshal(candidate)
			if err != nil {
				t.Fatalf("marshal candidate: %v", err)
			}
			_, err = DecodeJSON(contents)
			requireFinding(t, err, test.code, test.field)
		})
	}
}

func TestVolumeGroupNameContractBoundaries(t *testing.T) {
	base, err := DecodeJSON([]byte(validConfigJSON))
	if err != nil {
		t.Fatalf("DecodeJSON() setup error = %v", err)
	}
	tests := []struct {
		name  string
		value string
		valid bool
	}{
		{name: "63 characters", value: strings.Repeat("a", 63), valid: true},
		{name: "64 characters", value: strings.Repeat("a", 64), valid: true},
		{name: "127 characters", value: strings.Repeat("a", 127), valid: true},
		{name: "128 characters", value: strings.Repeat("a", 128)},
		{name: "leading plus", value: "+vg.data-1", valid: true},
		{name: "leading underscore", value: "_vg.data-1", valid: true},
		{name: "leading hyphen", value: "-vg"},
		{name: "leading dot", value: ".vg"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := base
			sizeGiB := 200
			volumeGroup := test.value
			candidate.Spec.Virtualization.DataDisks = DataDisks{
				Enabled: true, CountPerWorker: 1, SizeGiB: &sizeGiB,
				VolumeGroup: &volumeGroup, CreateVolumeGroup: true,
			}
			err := Validate(candidate)
			if test.valid {
				if err != nil {
					t.Fatalf("Validate(%q) error = %v", test.value, err)
				}
				return
			}
			requireFinding(t, err, "PATTERN", "/spec/virtualization/dataDisks/volumeGroup")
		})
	}
}

func TestConfigDigestChangesForMeaningfulConfigurationChange(t *testing.T) {
	config, err := DecodeJSON([]byte(validConfigJSON))
	if err != nil {
		t.Fatalf("DecodeJSON() error = %v", err)
	}
	baseline, err := config.Digest()
	if err != nil {
		t.Fatalf("baseline Digest() error = %v", err)
	}
	config.Spec.Virtualization.Resources.Worker.CPU++
	changed, err := config.Digest()
	if err != nil {
		t.Fatalf("changed Digest() error = %v", err)
	}
	if baseline == changed {
		t.Fatalf("Digest() did not change after a meaningful resource change: %s", baseline)
	}
}

func requireFinding(t *testing.T, err error, code, field string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want finding %s at %s", code, field)
	}
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("error = %T %v, want *ValidationError with %s at %s", err, err, code, field)
	}
	for _, finding := range validation.Findings {
		if finding.Code == code && finding.Field == field {
			return
		}
	}
	t.Fatalf("findings = %#v, want %s at %s", validation.Findings, code, field)
}
