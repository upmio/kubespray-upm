// Package environmentconfig defines the M1 declarative EnvironmentConfig
// boundary. It accepts one strict JSON or YAML document. YAML is first reduced
// to the safe JSON data model after rejecting aliases, anchors, merge keys,
// duplicate keys, nulls, and non-JSON scalar types; both formats then use the
// same decode, default, and semantic-validation pipeline.
package environmentconfig

import (
	"fmt"
	"sort"
	"strings"
)

const (
	// APIVersion is the only EnvironmentConfig API version supported by M1.
	APIVersion = "upmctl.upm.io/v1alpha1"
	// Kind is the only top-level resource kind supported by this package.
	Kind = "EnvironmentConfig"

	// DefaultNodeCount is the published default for a new environment.
	DefaultNodeCount = 5
	// DefaultNodeAddressStart is the published NAT/bridge node-address start.
	DefaultNodeAddressStart = 101
)

// EnvironmentConfig is the typed, declarative input for a new managed
// environment. A value returned by Decode, DecodeJSON, or DecodeYAML is
// normalized: all published defaults are materialized before it is returned.
type EnvironmentConfig struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   Metadata `json:"metadata"`
	Spec       Spec     `json:"spec"`
}

type Metadata struct {
	EnvironmentID string `json:"environmentId"`
}

type Spec struct {
	Provider       string         `json:"provider"`
	Topology       Topology       `json:"topology"`
	Virtualization Virtualization `json:"virtualization"`
	Network        Network        `json:"network"`
	Kubernetes     Kubernetes     `json:"kubernetes"`
	Proxy          *Proxy         `json:"proxy,omitempty"`
}

type Topology struct {
	Prefix                string `json:"prefix"`
	NodeCount             int    `json:"nodeCount"`
	ControlPlaneCount     int    `json:"controlPlaneCount"`
	EtcdCount             int    `json:"etcdCount"`
	UPMServiceWorkerCount int    `json:"upmServiceWorkerCount"`
}

type Virtualization struct {
	GuestOS   string    `json:"guestOS"`
	TimeZone  string    `json:"timeZone"`
	Resources Resources `json:"resources"`
	DataDisks DataDisks `json:"dataDisks"`
}

type Resources struct {
	ControlPlane     ResourceProfile `json:"controlPlane"`
	UPMServiceWorker ResourceProfile `json:"upmServiceWorker"`
	Worker           ResourceProfile `json:"worker"`
}

type ResourceProfile struct {
	CPU       int `json:"cpu"`
	MemoryMiB int `json:"memoryMiB"`
}

type DataDisks struct {
	Enabled           bool    `json:"enabled"`
	CountPerWorker    int     `json:"countPerWorker"`
	SizeGiB           *int    `json:"sizeGiB,omitempty"`
	VolumeGroup       *string `json:"volumeGroup,omitempty"`
	CreateVolumeGroup bool    `json:"createVolumeGroup"`
}

type Network struct {
	Mode             string   `json:"mode"`
	NodeAddressStart int      `json:"nodeAddressStart"`
	DNSServers       []string `json:"dnsServers"`
	Bridge           *Bridge  `json:"bridge,omitempty"`
}

type Bridge struct {
	Name          string `json:"name"`
	HostInterface string `json:"hostInterface"`
	SubnetCIDR    string `json:"subnetCIDR"`
	Gateway       string `json:"gateway"`
}

type Kubernetes struct {
	Version  string    `json:"version"`
	CNI      CNI       `json:"cni"`
	Features *Features `json:"features,omitempty"`
}

type Features struct {
	CertManager          bool `json:"certManager"`
	LocalPathProvisioner bool `json:"localPathProvisioner"`
}

type CNI struct {
	Name   string        `json:"name"`
	Cilium *CiliumConfig `json:"cilium,omitempty"`
}

type CiliumConfig struct {
	KubeProxyReplacement bool               `json:"kubeProxyReplacement"`
	LoadBalancer         CiliumLoadBalancer `json:"loadBalancer"`
}

type CiliumLoadBalancer struct {
	Enabled                 bool    `json:"enabled"`
	PoolName                *string `json:"poolName,omitempty"`
	Start                   *string `json:"start,omitempty"`
	Stop                    *string `json:"stop,omitempty"`
	L2AnnouncementInterface *string `json:"l2AnnouncementInterface,omitempty"`
}

type Proxy struct {
	HTTPProxyRef  *SecretReference `json:"httpProxyRef,omitempty"`
	HTTPSProxyRef *SecretReference `json:"httpsProxyRef,omitempty"`
	NoProxy       []string         `json:"noProxy,omitempty"`
}

// SecretReference is only a reference shape. This package deliberately does
// not read the referenced file or expose its value.
type SecretReference struct {
	Provider string `json:"provider"`
	Path     string `json:"path"`
	Key      string `json:"key"`
}

// Finding is one deterministic semantic validation failure. Field uses JSON
// Pointer notation so CLI/application layers can render it without parsing a
// human message.
type Finding struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ValidationError contains all deterministic semantic findings. It is
// intentionally value-only: no input values (which could include a sensitive
// reference path) are copied into messages.
type ValidationError struct {
	Findings []Finding
}

func (e *ValidationError) Error() string {
	if e == nil || len(e.Findings) == 0 {
		return "environment config is invalid"
	}
	return fmt.Sprintf("environment config is invalid: %s", e.Findings[0].Message)
}

func newValidationError(findings []Finding) error {
	if len(findings) == 0 {
		return nil
	}
	sort.Slice(findings, func(left, right int) bool {
		if findings[left].Field != findings[right].Field {
			return findings[left].Field < findings[right].Field
		}
		if findings[left].Code != findings[right].Code {
			return findings[left].Code < findings[right].Code
		}
		return findings[left].Message < findings[right].Message
	})
	return &ValidationError{Findings: findings}
}

func addFinding(findings *[]Finding, code, field, message string) {
	*findings = append(*findings, Finding{Code: code, Field: field, Message: strings.TrimSpace(message)})
}
