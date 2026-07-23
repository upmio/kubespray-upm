package environmentconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// DecodeJSON strictly decodes one EnvironmentConfig JSON document, rejects
// unsafe JSON representation details, materializes the published defaults,
// and validates the resulting semantic object.
func DecodeJSON(contents []byte) (EnvironmentConfig, error) {
	return decodeJSONDocument(contents, "JSON")
}

// decodeJSONDocument is the common JSON-model pipeline used by strict JSON
// input and by YAML after its safe conversion to the JSON data model.
func decodeJSONDocument(contents []byte, format string) (EnvironmentConfig, error) {
	var result EnvironmentConfig
	if err := rejectDuplicateKeysAndNulls(contents); err != nil {
		return result, fmt.Errorf("decode environment config %s: %w", format, err)
	}
	root, err := decodeObject(contents)
	if err != nil {
		return EnvironmentConfig{}, fmt.Errorf("decode environment config %s object: %w", format, err)
	}
	if err := newValidationError(unknownFieldFindings(root)); err != nil {
		return EnvironmentConfig{}, err
	}
	if err := decodeStrict(contents, &result); err != nil {
		return EnvironmentConfig{}, fmt.Errorf("decode environment config %s: %w", format, err)
	}

	findings := requiredFindings(root, result)
	applyDecodedDefaults(&result, root)
	findings = append(findings, semanticFindings(result)...)
	if err := newValidationError(findings); err != nil {
		return EnvironmentConfig{}, err
	}
	return result, nil
}

func decodeStrict(contents []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return fmt.Errorf("trailing JSON data: %w", err)
	}
	return nil
}

// rejectDuplicateKeysAndNulls walks tokens before typed decoding. The standard
// library otherwise accepts duplicate object keys by retaining only the final
// value, which is not safe for configuration input.
func rejectDuplicateKeysAndNulls(contents []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.UseNumber()
	if err := walkJSONValue(decoder); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return fmt.Errorf("trailing JSON data: %w", err)
	}
	return nil
}

func walkJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token == nil {
		return errors.New("null JSON values are not allowed")
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("JSON object key is not a string")
			}
			if _, exists := seen[key]; exists {
				return fmt.Errorf("duplicate JSON object key %q", key)
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(decoder); err != nil {
				return err
			}
		}
		if _, err := decoder.Token(); err != nil {
			return err
		}
		return nil
	case '[':
		for decoder.More() {
			if err := walkJSONValue(decoder); err != nil {
				return err
			}
		}
		if _, err := decoder.Token(); err != nil {
			return err
		}
		return nil
	default:
		return errors.New("unexpected JSON delimiter")
	}
}

type jsonObject map[string]json.RawMessage

// knownFields models the closed object portions of EnvironmentConfig. JSON's
// struct decoder deliberately accepts case-insensitive field names, so
// DisallowUnknownFields alone is not sufficient for a strict configuration
// contract. This model rejects every spelling that is not the exact published
// field name before typed decoding.
type knownFields map[string]knownFields

var environmentConfigKnownFields = knownFields{
	"apiVersion": nil,
	"kind":       nil,
	"metadata": {
		"environmentId": nil,
	},
	"spec": {
		"provider": nil,
		"topology": {
			"prefix":                nil,
			"nodeCount":             nil,
			"controlPlaneCount":     nil,
			"etcdCount":             nil,
			"upmServiceWorkerCount": nil,
		},
		"virtualization": {
			"guestOS":  nil,
			"timeZone": nil,
			"resources": {
				"controlPlane": {
					"cpu":       nil,
					"memoryMiB": nil,
				},
				"upmServiceWorker": {
					"cpu":       nil,
					"memoryMiB": nil,
				},
				"worker": {
					"cpu":       nil,
					"memoryMiB": nil,
				},
			},
			"dataDisks": {
				"enabled":           nil,
				"countPerWorker":    nil,
				"sizeGiB":           nil,
				"volumeGroup":       nil,
				"createVolumeGroup": nil,
			},
		},
		"network": {
			"mode":             nil,
			"nodeAddressStart": nil,
			"dnsServers":       nil,
			"bridge": {
				"name":          nil,
				"hostInterface": nil,
				"subnetCIDR":    nil,
				"gateway":       nil,
			},
		},
		"kubernetes": {
			"version": nil,
			"cni": {
				"name": nil,
				"cilium": {
					"kubeProxyReplacement": nil,
					"loadBalancer": {
						"enabled":                 nil,
						"poolName":                nil,
						"start":                   nil,
						"stop":                    nil,
						"l2AnnouncementInterface": nil,
					},
				},
			},
			"features": {
				"certManager":          nil,
				"localPathProvisioner": nil,
			},
		},
		"proxy": {
			"httpProxyRef": {
				"provider": nil,
				"path":     nil,
				"key":      nil,
			},
			"httpsProxyRef": {
				"provider": nil,
				"path":     nil,
				"key":      nil,
			},
			"noProxy": nil,
		},
	},
}

func unknownFieldFindings(root jsonObject) []Finding {
	findings := make([]Finding, 0)
	findUnknownFields(&findings, root, "", environmentConfigKnownFields)
	return findings
}

func findUnknownFields(findings *[]Finding, object jsonObject, base string, known knownFields) {
	for name, raw := range object {
		children, exists := known[name]
		if !exists {
			addFinding(findings, "UNKNOWN", jsonPointerField(base, name), "unknown field is not supported")
			continue
		}
		if children == nil {
			continue
		}
		child, isObject := decodeRawObject(raw)
		if isObject {
			findUnknownFields(findings, child, jsonPointerField(base, name), children)
		}
	}
}

func jsonPointerField(base, name string) string {
	escaped := strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
	return base + "/" + escaped
}

func decodeObject(contents []byte) (jsonObject, error) {
	var object jsonObject
	decoder := json.NewDecoder(bytes.NewReader(contents))
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, errors.New("top-level JSON value must be an object")
	}
	return object, nil
}

func objectField(object jsonObject, name string) (jsonObject, bool) {
	raw, ok := object[name]
	if !ok {
		return nil, false
	}
	return decodeRawObject(raw)
}

func decodeRawObject(raw json.RawMessage) (jsonObject, bool) {
	var child jsonObject
	if err := json.Unmarshal(raw, &child); err != nil || child == nil {
		return nil, false
	}
	return child, true
}

func requireFields(findings *[]Finding, object jsonObject, base string, names ...string) {
	for _, name := range names {
		if _, ok := object[name]; !ok {
			addFinding(findings, "REQUIRED", base+"/"+name, "required field is missing")
		}
	}
}

// requiredFindings enforces non-defaulted required fields and all conditional
// requirements. Fields with a published JSON-Schema default are allowed to be
// absent here and materialized before semantic validation.
func requiredFindings(root jsonObject, config EnvironmentConfig) []Finding {
	findings := make([]Finding, 0)
	requireFields(&findings, root, "", "apiVersion", "kind", "metadata", "spec")

	metadata, hasMetadata := objectField(root, "metadata")
	if hasMetadata {
		requireFields(&findings, metadata, "/metadata", "environmentId")
	}

	spec, hasSpec := objectField(root, "spec")
	if !hasSpec {
		return findings
	}
	requireFields(&findings, spec, "/spec", "provider", "topology", "virtualization", "network", "kubernetes")

	topology, hasTopology := objectField(spec, "topology")
	if hasTopology {
		// nodeCount has a published default.
		requireFields(&findings, topology, "/spec/topology", "prefix", "controlPlaneCount", "etcdCount", "upmServiceWorkerCount")
	}

	virtualization, hasVirtualization := objectField(spec, "virtualization")
	if hasVirtualization {
		requireFields(&findings, virtualization, "/spec/virtualization", "guestOS", "timeZone", "resources", "dataDisks")
		resources, hasResources := objectField(virtualization, "resources")
		if hasResources {
			requireFields(&findings, resources, "/spec/virtualization/resources", "controlPlane", "upmServiceWorker", "worker")
			for _, name := range []string{"controlPlane", "upmServiceWorker", "worker"} {
				if profile, ok := objectField(resources, name); ok {
					requireFields(&findings, profile, "/spec/virtualization/resources/"+name, "cpu", "memoryMiB")
				}
			}
		}
		dataDisks, hasDataDisks := objectField(virtualization, "dataDisks")
		if hasDataDisks && config.Spec.Virtualization.DataDisks.Enabled {
			requireFields(&findings, dataDisks, "/spec/virtualization/dataDisks", "sizeGiB")
		}
	}

	network, hasNetwork := objectField(spec, "network")
	if hasNetwork {
		// nodeAddressStart has a published default.
		requireFields(&findings, network, "/spec/network", "mode", "dnsServers")
		if config.Spec.Network.Mode == "bridge" {
			bridge, hasBridge := objectField(network, "bridge")
			if !hasBridge {
				addFinding(&findings, "REQUIRED", "/spec/network/bridge", "bridge configuration is required when network mode is bridge")
			} else {
				requireFields(&findings, bridge, "/spec/network/bridge", "name", "hostInterface", "subnetCIDR", "gateway")
			}
		}
	}

	kubernetes, hasKubernetes := objectField(spec, "kubernetes")
	if !hasKubernetes {
		return findings
	}
	requireFields(&findings, kubernetes, "/spec/kubernetes", "version", "cni")
	cni, hasCNI := objectField(kubernetes, "cni")
	if !hasCNI {
		return findings
	}
	requireFields(&findings, cni, "/spec/kubernetes/cni", "name")
	if config.Spec.Kubernetes.CNI.Name != "cilium" {
		return findings
	}
	cilium, hasCilium := objectField(cni, "cilium")
	if !hasCilium {
		addFinding(&findings, "REQUIRED", "/spec/kubernetes/cni/cilium", "cilium configuration is required when cni name is cilium")
		return findings
	}
	requireFields(&findings, cilium, "/spec/kubernetes/cni/cilium", "kubeProxyReplacement", "loadBalancer")
	loadBalancer, hasLoadBalancer := objectField(cilium, "loadBalancer")
	if hasLoadBalancer && config.Spec.Kubernetes.CNI.Cilium != nil && config.Spec.Kubernetes.CNI.Cilium.LoadBalancer.Enabled {
		requireFields(&findings, loadBalancer, "/spec/kubernetes/cni/cilium/loadBalancer", "poolName", "start", "stop", "l2AnnouncementInterface")
	}
	return findings
}

func applyDecodedDefaults(config *EnvironmentConfig, root jsonObject) {
	applyDefaults(config)

	spec, hasSpec := objectField(root, "spec")
	if !hasSpec {
		return
	}
	kubernetes, hasKubernetes := objectField(spec, "kubernetes")
	if !hasKubernetes {
		return
	}
	features, hasFeatures := objectField(kubernetes, "features")
	if !hasFeatures {
		return
	}
	if _, present := features["certManager"]; !present && config.Spec.Kubernetes.Features != nil {
		config.Spec.Kubernetes.Features.CertManager = true
	}
	if _, present := features["localPathProvisioner"]; !present && config.Spec.Kubernetes.Features != nil {
		config.Spec.Kubernetes.Features.LocalPathProvisioner = false
	}
}
