package disruption

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type objectMeta struct {
	Name            string            `json:"name"`
	Namespace       string            `json:"namespace"`
	UID             string            `json:"uid"`
	Generation      int64             `json:"generation"`
	Labels          map[string]string `json:"labels"`
	Annotations     map[string]string `json:"annotations"`
	OwnerReferences []ownerReference  `json:"ownerReferences"`
}

type ownerReference struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Controller *bool  `json:"controller"`
}

type node struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		Unschedulable bool    `json:"unschedulable"`
		Taints        []taint `json:"taints"`
	} `json:"spec"`
	Status struct {
		Conditions []condition `json:"conditions"`
		NodeInfo   struct {
			BootID string `json:"bootID"`
		} `json:"nodeInfo"`
		// Kubernetes serializes resource quantities as strings. The evaluator
		// uses this bounded projection only for a read-only rescheduling proof.
		Allocatable map[string]string `json:"allocatable"`
	} `json:"status"`
}

type condition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

type taint struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Effect string `json:"effect"`
}

type pod struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		NodeName                  string            `json:"nodeName"`
		NodeSelector              map[string]string `json:"nodeSelector"`
		Affinity                  json.RawMessage   `json:"affinity"`
		TopologySpreadConstraints []json.RawMessage `json:"topologySpreadConstraints"`
		Tolerations               []toleration      `json:"tolerations"`
		Containers                []container       `json:"containers"`
		InitContainers            []container       `json:"initContainers"`
		Volumes                   []volume          `json:"volumes"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

type container struct {
	Name      string `json:"name"`
	Resources struct {
		Requests map[string]json.RawMessage `json:"requests"`
	} `json:"resources"`
}

type toleration struct {
	Key      string `json:"key"`
	Operator string `json:"operator"`
	Value    string `json:"value"`
	Effect   string `json:"effect"`
}

type volume struct {
	Name                  string                    `json:"name"`
	HostPath              *hostPathVolumeSource     `json:"hostPath"`
	EmptyDir              json.RawMessage           `json:"emptyDir"`
	PersistentVolumeClaim *persistentVolumeClaimRef `json:"persistentVolumeClaim"`
}

type hostPathVolumeSource struct {
	Path string `json:"path"`
}

type persistentVolumeClaimRef struct {
	ClaimName string `json:"claimName"`
}

type podDisruptionBudget struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		Selector *labelSelector `json:"selector"`
	} `json:"spec"`
	Status struct {
		ObservedGeneration *int64 `json:"observedGeneration"`
		DisruptionsAllowed *int   `json:"disruptionsAllowed"`
	} `json:"status"`
}

type labelSelector struct {
	MatchLabels      map[string]string          `json:"matchLabels"`
	MatchExpressions []labelSelectorRequirement `json:"matchExpressions"`
}

type labelSelectorRequirement struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values"`
}

type persistentVolume struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		StorageClassName string              `json:"storageClassName"`
		Local            *localVolumeSource  `json:"local"`
		NodeAffinity     *volumeNodeAffinity `json:"nodeAffinity"`
		ClaimRef         *objectReference    `json:"claimRef"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

type localVolumeSource struct {
	Path string `json:"path"`
}

type volumeNodeAffinity struct {
	Required *nodeSelector `json:"required"`
}

type nodeSelector struct {
	NodeSelectorTerms []nodeSelectorTerm `json:"nodeSelectorTerms"`
}

type nodeSelectorTerm struct {
	MatchExpressions []nodeSelectorRequirement `json:"matchExpressions"`
	MatchFields      []nodeSelectorRequirement `json:"matchFields"`
}

type nodeSelectorRequirement struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values"`
}

type objectReference struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type persistentVolumeClaim struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		VolumeName       string `json:"volumeName"`
		StorageClassName string `json:"storageClassName"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

type storageClass struct {
	Metadata          objectMeta `json:"metadata"`
	Provisioner       string     `json:"provisioner"`
	VolumeBindingMode string     `json:"volumeBindingMode"`
}

type volumeAttachment struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		NodeName string `json:"nodeName"`
		Source   struct {
			PersistentVolumeName *string `json:"persistentVolumeName"`
		} `json:"source"`
	} `json:"spec"`
	Status struct {
		Attached bool `json:"attached"`
	} `json:"status"`
}

type resourceSet struct {
	nodes             []node
	pods              []pod
	pdbs              []podDisruptionBudget
	pvs               []persistentVolume
	pvcs              []persistentVolumeClaim
	storageClasses    []storageClass
	volumeAttachments []volumeAttachment
}

type listEnvelope struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Items      []json.RawMessage `json:"items"`
}

func decodeList[T any](raw, wantKind string) ([]T, error) {
	if err := rejectDuplicateKeys([]byte(raw)); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	var envelope listEnvelope
	if err := decoder.Decode(&envelope); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("trailing JSON value")
		}
		return nil, err
	}
	// kubectl commonly serializes a resource collection as the generic
	// Kubernetes `List` kind (the live Rocky/libvirt fixture does this), while
	// fixtures and some API servers return the resource-specific List kind.
	// The query itself is closed and each item is decoded into the resource
	// specific type below, so accepting the generic envelope does not widen the
	// command or resource surface.
	if (envelope.Kind != wantKind && envelope.Kind != "List") || envelope.APIVersion == "" || envelope.Items == nil {
		return nil, fmt.Errorf("expected non-null %s or List with apiVersion", wantKind)
	}
	if len(envelope.Items) > MaxItems {
		return nil, fmt.Errorf("%s contains more than %d items", wantKind, MaxItems)
	}
	items := make([]T, len(envelope.Items))
	for i := range envelope.Items {
		if err := json.Unmarshal(envelope.Items[i], &items[i]); err != nil {
			return nil, fmt.Errorf("decode %s item %d: %w", wantKind, i, err)
		}
	}
	return items, nil
}

// rejectDuplicateKeys walks the complete JSON token stream. Kubernetes APIs
// may add fields, so unknown fields are retained as compatible input, while
// ambiguous duplicate keys and excessive nesting are rejected.
func rejectDuplicateKeys(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := walkJSONValue(decoder, 0); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return err
	}
	return nil
}

func walkJSONValue(decoder *json.Decoder, depth int) error {
	if depth > 128 {
		return errors.New("JSON nesting exceeds 128 levels")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, isDelim := token.(json.Delim)
	if !isDelim {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("object key is not a string")
			}
			if _, exists := seen[key]; exists {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("unterminated JSON object")
		}
	case '[':
		for decoder.More() {
			if err := walkJSONValue(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("unterminated JSON array")
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
	return nil
}
