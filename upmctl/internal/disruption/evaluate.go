package disruption

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	maxStringBytes          = 4096
	maxLabels               = 256
	maxVolumesPerPod        = 128
	maxOwnerReferences      = 32
	maxTargetStorageObjects = 1024
)

type evaluator struct {
	result   Result
	seen     map[string]struct{}
	overflow bool
}

func evaluate(target string, resources resourceSet) (Result, error) {
	result := emptyResult()
	result.Snapshot.Complete = true
	result.Snapshot.Counts = ResourceCounts{
		Nodes: len(resources.nodes), Pods: len(resources.pods), PDBs: len(resources.pdbs),
		PersistentVolumes: len(resources.pvs), PersistentVolumeClaims: len(resources.pvcs),
		StorageClasses: len(resources.storageClasses), VolumeAttachments: len(resources.volumeAttachments),
	}
	if err := validateResources(resources); err != nil {
		result.Snapshot.Complete = false
		result.Findings = append(result.Findings, blocker(FindingInvalidResponse, target, "Kubernetes resources were incomplete or internally inconsistent"))
		return result, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}

	e := &evaluator{result: result, seen: map[string]struct{}{}}
	var targetNode *node
	for i := range resources.nodes {
		if resources.nodes[i].Metadata.Name == target {
			targetNode = &resources.nodes[i]
			break
		}
	}
	if targetNode == nil {
		e.add(FindingTargetNodeNotFound, target, "The target node was not present in the complete NodeList")
		return e.finish()
	}
	e.result.Snapshot.TargetNode = nodeSnapshot(*targetNode)
	if e.result.Snapshot.TargetNode.BootID == "" {
		e.addWarning(FindingNodeBootIDMissing, target, "The Node status did not expose bootID; restart postconditions must fail closed until it is available")
	}
	if !e.result.Snapshot.TargetNode.Ready {
		e.add(FindingTargetNodeNotReady, target, "The target node was not Ready at observation time")
	}
	if e.result.Snapshot.TargetNode.ControlPlane {
		e.add(FindingControlPlaneNode, target, "Control-plane nodes are outside the single Worker disruption policy")
	}

	targetPods := make([]pod, 0)
	for _, item := range resources.pods {
		if item.Spec.NodeName == target {
			targetPods = append(targetPods, item)
		}
	}
	if len(targetPods) > MaxTargetPods {
		e.result.Snapshot.Complete = false
		e.add(FindingDerivedOutputLimitExceeded, target, "The target pod set exceeds the bounded derived-output limit")
		return e.result, ErrDerivedOutputLimit
	}

	pvcIndex := make(map[string]persistentVolumeClaim, len(resources.pvcs))
	for _, item := range resources.pvcs {
		pvcIndex[namespaced(item.Metadata.Namespace, item.Metadata.Name)] = item
	}
	pvIndex := make(map[string]persistentVolume, len(resources.pvs))
	for _, item := range resources.pvs {
		pvIndex[item.Metadata.Name] = item
	}
	scIndex := make(map[string]storageClass, len(resources.storageClasses))
	for _, item := range resources.storageClasses {
		scIndex[item.Metadata.Name] = item
	}
	attachments := make(map[string]bool)
	for _, item := range resources.volumeAttachments {
		if item.Spec.Source.PersistentVolumeName != nil && item.Spec.NodeName == target && item.Status.Attached {
			attachments[*item.Spec.Source.PersistentVolumeName] = true
		}
	}

	storageSeen := map[string]struct{}{}
	placement := schedulingProof(target, targetPods, resources)
	for _, item := range targetPods {
		snapshot := podSnapshot(item)
		e.result.Snapshot.TargetPods = append(e.result.Snapshot.TargetPods, snapshot)
		if terminalPod(item) {
			continue
		}
		resource := namespaced(item.Metadata.Namespace, item.Metadata.Name)
		// Kubespray installs a small, closed set of node-local networking
		// infrastructure. Those Pods deliberately use hostPath/emptyDir and
		// are either ignored by `kubectl drain --ignore-daemonsets` or are
		// mirror Pods (the generated nginx-proxy). Treating every such system
		// Pod as a business-data blocker makes the fixed Worker remove/stop
		// workflow unusable on a normal Kubespray node. Only explicitly
		// recognised infrastructure identities are exempt; arbitrary
		// kube-system addons remain fail-closed.
		infrastructure := knownSystemInfrastructurePod(item)
		if snapshot.Static && !infrastructure {
			e.add(FindingStaticPod, resource, "A static Pod cannot be safely evicted by the ordinary Worker workflow")
		}
		if snapshot.Bare {
			e.add(FindingBarePod, resource, "A bare Pod has no controller able to recreate it")
		}
		if snapshot.UsesHostPath && !infrastructure {
			e.add(FindingHostPath, resource, "A target Pod uses hostPath and its data semantics are not safely movable")
		}
		if snapshot.UsesEmptyDir && !infrastructure {
			e.add(FindingEmptyDir, resource, "A target Pod uses emptyDir and disruption may discard node-local ephemeral data")
		}

		for _, claimName := range snapshot.PersistentVolumeClaims {
			claimKey := namespaced(item.Metadata.Namespace, claimName)
			claim, ok := pvcIndex[claimKey]
			if !ok {
				e.add(FindingPVCMissing, claimKey, "A referenced PersistentVolumeClaim was absent from the complete PVC list")
				continue
			}
			if claim.Status.Phase != "Bound" || claim.Spec.VolumeName == "" {
				e.add(FindingPVCNotBound, claimKey, "A referenced PersistentVolumeClaim was not completely bound")
				continue
			}
			pv, ok := pvIndex[claim.Spec.VolumeName]
			if !ok {
				e.add(FindingPersistentVolumeMissing, claim.Spec.VolumeName, "A bound PersistentVolume was absent from the complete PV list")
				continue
			}
			key := pv.Metadata.Name + "\x00" + claimKey
			if _, ok := storageSeen[key]; !ok {
				if len(storageSeen) >= maxTargetStorageObjects {
					e.overflow = true
					continue
				}
				storageSeen[key] = struct{}{}
				e.result.Snapshot.PersistentVolumes = append(e.result.Snapshot.PersistentVolumes, PersistentVolumeSnapshot{
					Name: pv.Metadata.Name, Claim: claimKey, StorageClass: effectiveStorageClass(claim, pv),
					Local: pv.Spec.Local != nil, NodeAffinity: hasPVNodeAffinity(pv), AttachedToTarget: attachments[pv.Metadata.Name],
				})
			}
			if pv.Spec.Local != nil {
				e.add(FindingLocalPersistentVolume, pv.Metadata.Name, "A target Pod uses a local PersistentVolume")
			}
			if hasPVNodeAffinity(pv) {
				e.add(FindingPersistentVolumeNodeAffinity, pv.Metadata.Name, "A target Pod volume has node affinity that this checker cannot safely relocate")
			}
			storageClassName := effectiveStorageClass(claim, pv)
			if storageClassName != "" {
				storageClass, exists := scIndex[storageClassName]
				if !exists {
					e.add(FindingStorageClassMissing, storageClassName, "A referenced StorageClass was absent from the complete StorageClass list")
				} else if localStorageClass(storageClass) {
					e.add(FindingLocalStorageClass, storageClassName, "The volume uses a local or node-bound StorageClass")
				}
			}
			if attachments[pv.Metadata.Name] {
				e.add(FindingVolumeAttachment, pv.Metadata.Name, "An attached volume remains bound to the target node and must be detached before poweroff")
			}
		}

		if !snapshot.DaemonSet && !snapshot.Static && !snapshot.Bare {
			if !placement[podKey(item)] {
				if hasSchedulingConstraints(item) {
					e.add(FindingPodSchedulingConstraints, resource, "The Pod has scheduling constraints whose satisfiability was not proven")
				}
				e.add(FindingSchedulingUnproven, resource, "Remaining-node capacity, affinity, taints, topology, and scheduler feasibility were not reliably simulated")
			}
		}
	}

	if err := e.evaluatePDBs(targetPods, resources.pdbs); err != nil {
		e.result.Snapshot.Complete = false
		e.add(FindingInvalidResponse, target, "A PodDisruptionBudget selector or status was not safely evaluable")
		return e.result, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}
	return e.finish()
}

// knownSystemInfrastructurePod is deliberately narrower than "anything in
// kube-system". These are the Kubespray/CNI node-local agents whose
// hostPath/emptyDir mounts are recreated by the node-level controller and are
// explicitly covered by the fixed drain contract. An arbitrary addon, static
// Pod, or kube-system workload is still a hard blocker.
func knownSystemInfrastructurePod(value pod) bool {
	if value.Metadata.Namespace != "kube-system" {
		return false
	}
	for _, owner := range value.Metadata.OwnerReferences {
		if strings.EqualFold(owner.Kind, "DaemonSet") {
			switch strings.ToLower(owner.Name) {
			case "cilium", "cilium-envoy", "calico-node", "kube-proxy":
				return true
			}
		}
		// Kubespray's nginx proxy is a generated mirror/static Pod owned by
		// the Node object. It is skipped by kubectl drain and recreated by
		// kubelet when the node returns.
		if strings.EqualFold(owner.Kind, "Node") && strings.HasPrefix(value.Metadata.Name, "nginx-proxy-") {
			return true
		}
	}
	return false
}

func (e *evaluator) evaluatePDBs(pods []pod, pdbs []podDisruptionBudget) error {
	for _, budget := range pdbs {
		matched := make([]string, 0)
		for _, item := range pods {
			if terminalPod(item) || daemonSetOwned(item) || staticPod(item) || barePod(item) || item.Metadata.Namespace != budget.Metadata.Namespace {
				continue
			}
			matches, err := selectorMatches(budget.Spec.Selector, item.Metadata.Labels)
			if err != nil {
				return fmt.Errorf("PDB %s: %w", namespaced(budget.Metadata.Namespace, budget.Metadata.Name), err)
			}
			if matches {
				matched = append(matched, namespaced(item.Metadata.Namespace, item.Metadata.Name))
			}
		}
		if len(matched) == 0 {
			continue
		}
		sort.Strings(matched)
		current := budget.Status.ObservedGeneration != nil && *budget.Status.ObservedGeneration == budget.Metadata.Generation
		allowed := -1
		if budget.Status.DisruptionsAllowed != nil {
			allowed = *budget.Status.DisruptionsAllowed
		}
		e.result.Snapshot.PDBs = append(e.result.Snapshot.PDBs, PDBSnapshot{
			Namespace: budget.Metadata.Namespace, Name: budget.Metadata.Name,
			DisruptionsAllowed: allowed, StatusCurrent: current, MatchedPods: matched,
		})
		resource := namespaced(budget.Metadata.Namespace, budget.Metadata.Name)
		if !current || budget.Status.DisruptionsAllowed == nil {
			e.add(FindingPDBStale, resource, "The PDB status was absent or did not observe the current generation")
		}
		if budget.Status.DisruptionsAllowed == nil || *budget.Status.DisruptionsAllowed <= 0 {
			e.add(FindingPDBDisruptionDenied, resource, "The PDB does not currently allow a disruption")
		}
	}

	for _, item := range pods {
		if terminalPod(item) || daemonSetOwned(item) || staticPod(item) || barePod(item) {
			continue
		}
		matches := 0
		for _, budget := range e.result.Snapshot.PDBs {
			podKey := namespaced(item.Metadata.Namespace, item.Metadata.Name)
			if contains(budget.MatchedPods, podKey) {
				matches++
			}
		}
		if matches > 1 {
			e.add(FindingMultiplePDBs, namespaced(item.Metadata.Namespace, item.Metadata.Name), "More than one PDB selects the Pod; eviction semantics are not accepted as safe")
		}
	}
	return nil
}

func (e *evaluator) add(code, resource, message string) {
	e.addFinding(blocker(code, resource, message))
}

func (e *evaluator) addWarning(code, resource, message string) {
	e.addFinding(Finding{Code: code, Severity: "WARNING", Resource: resource, Message: message})
}

func (e *evaluator) addFinding(finding Finding) {
	code, resource := finding.Code, finding.Resource
	key := code + "\x00" + resource
	if _, ok := e.seen[key]; ok {
		return
	}
	e.seen[key] = struct{}{}
	if len(e.result.Findings) >= MaxFindings-1 {
		e.overflow = true
		return
	}
	e.result.Findings = append(e.result.Findings, finding)
}

func (e *evaluator) finish() (Result, error) {
	if e.overflow {
		return e.finishOverflow()
	}
	return e.result, nil
}

func (e *evaluator) finishOverflow() (Result, error) {
	e.result.Snapshot.Complete = false
	if len(e.result.Findings) < MaxFindings && !findingCodePresent(e.result.Findings, FindingDerivedOutputLimitExceeded) {
		e.result.Findings = append(e.result.Findings, blocker(FindingDerivedOutputLimitExceeded, e.result.Snapshot.TargetNode.Name, "Derived safety evidence exceeded a fixed result bound"))
	}
	return e.result, ErrDerivedOutputLimit
}

func validateResources(resources resourceSet) error {
	if err := validateUnique(resources.nodes, func(value node) objectMeta { return value.Metadata }, false); err != nil {
		return fmt.Errorf("nodes: %w", err)
	}
	for _, item := range resources.nodes {
		if len(item.Status.NodeInfo.BootID) > 256 || strings.IndexFunc(item.Status.NodeInfo.BootID, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return fmt.Errorf("node %q bootID is oversized or contains control characters", item.Metadata.Name)
		}
	}
	if err := validateUnique(resources.pods, func(value pod) objectMeta { return value.Metadata }, true); err != nil {
		return fmt.Errorf("pods: %w", err)
	}
	for _, item := range resources.pods {
		if len(item.Spec.Volumes) > maxVolumesPerPod || len(item.Metadata.OwnerReferences) > maxOwnerReferences {
			return fmt.Errorf("pod %s has an oversized derived field", namespaced(item.Metadata.Namespace, item.Metadata.Name))
		}
	}
	if err := validateUnique(resources.pdbs, func(value podDisruptionBudget) objectMeta { return value.Metadata }, true); err != nil {
		return fmt.Errorf("PDBs: %w", err)
	}
	if err := validateUnique(resources.pvs, func(value persistentVolume) objectMeta { return value.Metadata }, false); err != nil {
		return fmt.Errorf("PVs: %w", err)
	}
	if err := validateUnique(resources.pvcs, func(value persistentVolumeClaim) objectMeta { return value.Metadata }, true); err != nil {
		return fmt.Errorf("PVCs: %w", err)
	}
	if err := validateUnique(resources.storageClasses, func(value storageClass) objectMeta { return value.Metadata }, false); err != nil {
		return fmt.Errorf("StorageClasses: %w", err)
	}
	if err := validateUnique(resources.volumeAttachments, func(value volumeAttachment) objectMeta { return value.Metadata }, false); err != nil {
		return fmt.Errorf("VolumeAttachments: %w", err)
	}
	return nil
}

func validateUnique[T any](values []T, metadata func(T) objectMeta, namespacedResource bool) error {
	keys := make(map[string]struct{}, len(values))
	uids := make(map[string]struct{}, len(values))
	for _, value := range values {
		meta := metadata(value)
		if meta.Name == "" || meta.UID == "" || len(meta.Name) > maxStringBytes || len(meta.Namespace) > maxStringBytes || len(meta.UID) > maxStringBytes || len(meta.Labels) > maxLabels || len(meta.Annotations) > maxLabels {
			return errors.New("metadata identity or map bounds are invalid")
		}
		if namespacedResource && meta.Namespace == "" {
			return fmt.Errorf("resource %q has no namespace", meta.Name)
		}
		key := meta.Name
		if namespacedResource {
			key = namespaced(meta.Namespace, meta.Name)
		}
		if _, ok := keys[key]; ok {
			return fmt.Errorf("duplicate object identity %q", key)
		}
		if _, ok := uids[meta.UID]; ok {
			return fmt.Errorf("duplicate object UID %q", meta.UID)
		}
		keys[key] = struct{}{}
		uids[meta.UID] = struct{}{}
	}
	return nil
}

func nodeSnapshot(value node) NodeSnapshot {
	result := NodeSnapshot{Name: value.Metadata.Name, UID: value.Metadata.UID, BootID: value.Status.NodeInfo.BootID, Unschedulable: value.Spec.Unschedulable}
	for _, condition := range value.Status.Conditions {
		if condition.Type == "Ready" {
			result.Ready = condition.Status == "True"
		}
	}
	_, controlPlane := value.Metadata.Labels["node-role.kubernetes.io/control-plane"]
	_, master := value.Metadata.Labels["node-role.kubernetes.io/master"]
	result.ControlPlane = controlPlane || master
	return result
}

func podSnapshot(value pod) PodSnapshot {
	result := PodSnapshot{
		Namespace: value.Metadata.Namespace, Name: value.Metadata.Name, UID: value.Metadata.UID, Phase: value.Status.Phase,
		DaemonSet: daemonSetOwned(value), Static: staticPod(value), Bare: barePod(value), PersistentVolumeClaims: []string{},
	}
	for _, owner := range value.Metadata.OwnerReferences {
		if result.OwnerKind == "" || owner.Controller != nil && *owner.Controller {
			result.OwnerKind, result.OwnerName = owner.Kind, owner.Name
		}
		if owner.Controller != nil && *owner.Controller {
			break
		}
	}
	for _, volume := range value.Spec.Volumes {
		result.UsesHostPath = result.UsesHostPath || volume.HostPath != nil
		result.UsesEmptyDir = result.UsesEmptyDir || presentJSON(volume.EmptyDir)
		if volume.PersistentVolumeClaim != nil && volume.PersistentVolumeClaim.ClaimName != "" {
			result.PersistentVolumeClaims = append(result.PersistentVolumeClaims, volume.PersistentVolumeClaim.ClaimName)
		}
	}
	sort.Strings(result.PersistentVolumeClaims)
	return result
}

func terminalPod(value pod) bool {
	return value.Status.Phase == "Succeeded" || value.Status.Phase == "Failed"
}

func daemonSetOwned(value pod) bool {
	for _, owner := range value.Metadata.OwnerReferences {
		if strings.EqualFold(owner.Kind, "DaemonSet") {
			return true
		}
	}
	return false
}

func staticPod(value pod) bool {
	if _, ok := value.Metadata.Annotations["kubernetes.io/config.mirror"]; ok {
		return true
	}
	for _, owner := range value.Metadata.OwnerReferences {
		if strings.EqualFold(owner.Kind, "Node") {
			return true
		}
	}
	return false
}

func barePod(value pod) bool { return len(value.Metadata.OwnerReferences) == 0 && !staticPod(value) }

func hasSchedulingConstraints(value pod) bool {
	if len(value.Spec.NodeSelector) > 0 || len(value.Spec.TopologySpreadConstraints) > 0 || presentJSON(value.Spec.Affinity) {
		return true
	}
	return false
}

func presentJSON(value []byte) bool { return presentJSONBytes(value) }

func presentJSONBytes(value []byte) bool {
	trimmed := bytes.TrimSpace(value)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func hasPVNodeAffinity(value persistentVolume) bool {
	return value.Spec.NodeAffinity != nil && value.Spec.NodeAffinity.Required != nil && len(value.Spec.NodeAffinity.Required.NodeSelectorTerms) > 0
}

func effectiveStorageClass(claim persistentVolumeClaim, volume persistentVolume) string {
	if claim.Spec.StorageClassName != "" {
		return claim.Spec.StorageClassName
	}
	return volume.Spec.StorageClassName
}

func localStorageClass(value storageClass) bool {
	joined := strings.ToLower(value.Metadata.Name + " " + value.Provisioner)
	return strings.Contains(joined, "local") || strings.Contains(joined, "lvm") || value.Provisioner == "kubernetes.io/no-provisioner"
}

func selectorMatches(selector *labelSelector, labels map[string]string) (bool, error) {
	if selector == nil {
		return false, nil
	}
	for key, expected := range selector.MatchLabels {
		if labels[key] != expected {
			return false, nil
		}
	}
	for _, expression := range selector.MatchExpressions {
		actual, exists := labels[expression.Key]
		switch expression.Operator {
		case "In":
			if !exists || !contains(expression.Values, actual) || len(expression.Values) == 0 {
				return false, nil
			}
		case "NotIn":
			if len(expression.Values) == 0 {
				return false, errors.New("NotIn selector has no values")
			}
			if exists && contains(expression.Values, actual) {
				return false, nil
			}
		case "Exists":
			if len(expression.Values) != 0 {
				return false, errors.New("Exists selector has values")
			}
			if !exists {
				return false, nil
			}
		case "DoesNotExist":
			if len(expression.Values) != 0 {
				return false, errors.New("DoesNotExist selector has values")
			}
			if exists {
				return false, nil
			}
		default:
			return false, fmt.Errorf("unsupported selector operator %q", expression.Operator)
		}
	}
	return true, nil
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func namespaced(namespace, name string) string { return namespace + "/" + name }

func blocker(code, resource, message string) Finding {
	return Finding{Code: code, Severity: "BLOCKER", Resource: resource, Message: message}
}

func hasBlocker(findings []Finding) bool {
	for _, finding := range findings {
		if finding.Severity == "BLOCKER" {
			return true
		}
	}
	return false
}

func findingCodePresent(findings []Finding, code string) bool {
	for _, finding := range findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}

func normalizeResult(result *Result) {
	for i := range result.Snapshot.TargetPods {
		sort.Strings(result.Snapshot.TargetPods[i].PersistentVolumeClaims)
	}
	for i := range result.Snapshot.PDBs {
		sort.Strings(result.Snapshot.PDBs[i].MatchedPods)
	}
	sort.Slice(result.Snapshot.TargetPods, func(i, j int) bool {
		left, right := result.Snapshot.TargetPods[i], result.Snapshot.TargetPods[j]
		return left.Namespace < right.Namespace || left.Namespace == right.Namespace && left.Name < right.Name
	})
	sort.Slice(result.Snapshot.PersistentVolumes, func(i, j int) bool {
		left, right := result.Snapshot.PersistentVolumes[i], result.Snapshot.PersistentVolumes[j]
		return left.Name < right.Name || left.Name == right.Name && left.Claim < right.Claim
	})
	sort.Slice(result.Snapshot.PDBs, func(i, j int) bool {
		left, right := result.Snapshot.PDBs[i], result.Snapshot.PDBs[j]
		return left.Namespace < right.Namespace || left.Namespace == right.Namespace && left.Name < right.Name
	})
	sort.Slice(result.Findings, func(i, j int) bool {
		left, right := result.Findings[i], result.Findings[j]
		if left.Code != right.Code {
			return left.Code < right.Code
		}
		if left.Resource != right.Resource {
			return left.Resource < right.Resource
		}
		return left.Message < right.Message
	})
}
