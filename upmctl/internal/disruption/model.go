// Package disruption performs a closed, read-only Kubernetes observation for
// deciding whether a single node may enter an externally managed maintenance
// workflow. It never drains, cordons, deletes, patches, or executes a shell.
package disruption

import "time"

const (
	MaxOutputBytes     int64 = 4 << 20
	MaxKubeconfigBytes       = 1 << 20
	MaxPathBytes             = 4096
	MaxTimeout               = 10 * time.Minute
	MaxItems                 = 10_000
	MaxTargetPods            = 512
	MaxFindings              = 512

	FindingQueryFailed                  = "DISRUPTION_QUERY_FAILED"
	FindingQueryTimedOut                = "DISRUPTION_QUERY_TIMED_OUT"
	FindingQueryCanceled                = "DISRUPTION_QUERY_CANCELED"
	FindingOutputLimitExceeded          = "DISRUPTION_OUTPUT_LIMIT_EXCEEDED"
	FindingInvalidResponse              = "DISRUPTION_RESPONSE_INVALID"
	FindingTargetNodeNotFound           = "DISRUPTION_TARGET_NODE_NOT_FOUND"
	FindingTargetNodeNotReady           = "DISRUPTION_TARGET_NODE_NOT_READY"
	FindingControlPlaneNode             = "DISRUPTION_CONTROL_PLANE_NODE"
	FindingNodeBootIDMissing            = "DISRUPTION_NODE_BOOT_ID_MISSING"
	FindingStaticPod                    = "DISRUPTION_STATIC_POD"
	FindingBarePod                      = "DISRUPTION_BARE_POD"
	FindingHostPath                     = "DISRUPTION_HOSTPATH_VOLUME"
	FindingEmptyDir                     = "DISRUPTION_EMPTYDIR_VOLUME"
	FindingPVCMissing                   = "DISRUPTION_PVC_MISSING"
	FindingPVCNotBound                  = "DISRUPTION_PVC_NOT_BOUND"
	FindingPersistentVolumeMissing      = "DISRUPTION_PV_MISSING"
	FindingLocalPersistentVolume        = "DISRUPTION_LOCAL_PV"
	FindingPersistentVolumeNodeAffinity = "DISRUPTION_PV_NODE_AFFINITY"
	FindingStorageClassMissing          = "DISRUPTION_STORAGE_CLASS_MISSING"
	FindingLocalStorageClass            = "DISRUPTION_LOCAL_STORAGE_CLASS"
	FindingVolumeAttachment             = "DISRUPTION_VOLUME_ATTACHMENT_PRESENT"
	FindingPDBStale                     = "DISRUPTION_PDB_STATUS_STALE"
	FindingPDBDisruptionDenied          = "DISRUPTION_PDB_DISRUPTIONS_NOT_ALLOWED"
	FindingMultiplePDBs                 = "DISRUPTION_MULTIPLE_PDBS_MATCH"
	FindingPodSchedulingConstraints     = "DISRUPTION_POD_SCHEDULING_CONSTRAINTS"
	FindingSchedulingUnproven           = "DISRUPTION_CAPACITY_AFFINITY_UNPROVEN"
	FindingDerivedOutputLimitExceeded   = "DISRUPTION_DERIVED_OUTPUT_LIMIT_EXCEEDED"
)

type Request struct {
	KubectlExecutable string
	Kubeconfig        string
	Node              string
	Timeout           time.Duration
}

type Finding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Resource string `json:"resource,omitempty"`
	Message  string `json:"message"`
}

type NodeSnapshot struct {
	Name          string `json:"name"`
	UID           string `json:"uid"`
	BootID        string `json:"bootId,omitempty"`
	Ready         bool   `json:"ready"`
	Unschedulable bool   `json:"unschedulable"`
	ControlPlane  bool   `json:"controlPlane"`
}

type PodSnapshot struct {
	Namespace              string   `json:"namespace"`
	Name                   string   `json:"name"`
	UID                    string   `json:"uid"`
	Phase                  string   `json:"phase"`
	OwnerKind              string   `json:"ownerKind,omitempty"`
	OwnerName              string   `json:"ownerName,omitempty"`
	DaemonSet              bool     `json:"daemonSet"`
	Static                 bool     `json:"static"`
	Bare                   bool     `json:"bare"`
	UsesHostPath           bool     `json:"usesHostPath"`
	UsesEmptyDir           bool     `json:"usesEmptyDir"`
	PersistentVolumeClaims []string `json:"persistentVolumeClaims"`
}

type PersistentVolumeSnapshot struct {
	Name             string `json:"name"`
	Claim            string `json:"claim"`
	StorageClass     string `json:"storageClass,omitempty"`
	Local            bool   `json:"local"`
	NodeAffinity     bool   `json:"nodeAffinity"`
	AttachedToTarget bool   `json:"attachedToTarget"`
}

type PDBSnapshot struct {
	Namespace          string   `json:"namespace"`
	Name               string   `json:"name"`
	DisruptionsAllowed int      `json:"disruptionsAllowed"`
	StatusCurrent      bool     `json:"statusCurrent"`
	MatchedPods        []string `json:"matchedPods"`
}

type ResourceCounts struct {
	Nodes                  int `json:"nodes"`
	Pods                   int `json:"pods"`
	PDBs                   int `json:"pdbs"`
	PersistentVolumes      int `json:"persistentVolumes"`
	PersistentVolumeClaims int `json:"persistentVolumeClaims"`
	StorageClasses         int `json:"storageClasses"`
	VolumeAttachments      int `json:"volumeAttachments"`
}

type Snapshot struct {
	Complete          bool                       `json:"complete"`
	TargetNode        NodeSnapshot               `json:"targetNode"`
	TargetPods        []PodSnapshot              `json:"targetPods"`
	PersistentVolumes []PersistentVolumeSnapshot `json:"persistentVolumes"`
	PDBs              []PDBSnapshot              `json:"pdbs"`
	Counts            ResourceCounts             `json:"counts"`
}

type Result struct {
	Snapshot Snapshot  `json:"snapshot"`
	Findings []Finding `json:"findings"`
	Safe     bool      `json:"safe"`
	Digest   string    `json:"digest"`
}
