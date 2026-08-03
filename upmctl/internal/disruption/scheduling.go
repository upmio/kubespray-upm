package disruption

// This file contains the deliberately bounded scheduler proof used by the
// disruption checker. It is not a replacement for kube-scheduler. The proof
// only accepts facts that can be derived from the closed Node/Pod observation:
// Ready, schedulable nodes with allocatable CPU/memory/pod capacity, simple
// node selectors/required node affinity, taints/tolerations, and required
// pod-affinity/anti-affinity. Unknown fields or scheduler features fail
// closed, leaving the existing DISRUPTION_CAPACITY_AFFINITY_UNPROVEN finding.

import (
	"bytes"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
)

type resourceBudget struct {
	cpuMilli       int64
	memoryBytes    int64
	ephemeralBytes int64
	pods           int64
}

func (b resourceBudget) fits(request resourceBudget) bool {
	return request.cpuMilli <= b.cpuMilli &&
		request.memoryBytes <= b.memoryBytes &&
		request.ephemeralBytes <= b.ephemeralBytes &&
		request.pods <= b.pods
}

func (b *resourceBudget) subtract(request resourceBudget) {
	b.cpuMilli -= request.cpuMilli
	b.memoryBytes -= request.memoryBytes
	b.ephemeralBytes -= request.ephemeralBytes
	b.pods -= request.pods
}

type nodeBudget struct {
	node      node
	remaining resourceBudget
}

type affinitySpec struct {
	NodeAffinity    *nodeAffinitySpec `json:"nodeAffinity"`
	PodAffinity     *podAffinitySpec  `json:"podAffinity"`
	PodAntiAffinity *podAffinitySpec  `json:"podAntiAffinity"`
}

type nodeAffinitySpec struct {
	Required *nodeSelectorSet `json:"requiredDuringSchedulingIgnoredDuringExecution"`
}

type nodeSelectorSet struct {
	NodeSelectorTerms []nodeSelectorTerm `json:"nodeSelectorTerms"`
}

type podAffinitySpec struct {
	Required []podAffinityTerm `json:"requiredDuringSchedulingIgnoredDuringExecution"`
}

type podAffinityTerm struct {
	LabelSelector     *labelSelector  `json:"labelSelector"`
	Namespaces        []string        `json:"namespaces"`
	NamespaceSelector json.RawMessage `json:"namespaceSelector"`
	TopologyKey       string          `json:"topologyKey"`
}

// schedulingProof returns one decision per movable target Pod. A target with
// an existing hard storage/static/bare blocker is still included here; the
// caller reports the more specific blocker as well, and this proof never
// weakens it.
func schedulingProof(target string, targetPods []pod, resources resourceSet) map[string]bool {
	decisions := make(map[string]bool, len(targetPods))
	candidates, ok := schedulingCandidates(target, resources)
	if !ok {
		for _, item := range targetPods {
			decisions[podKey(item)] = false
		}
		return decisions
	}

	movable := make([]pod, 0, len(targetPods))
	for _, item := range targetPods {
		snapshot := podSnapshot(item)
		if terminalPod(item) || snapshot.DaemonSet || snapshot.Static || snapshot.Bare {
			continue
		}
		movable = append(movable, item)
	}
	// Deterministic first-fit decreasing placement prevents the proof from
	// depending on the API server's list order and handles multiple replicas
	// moving from one node in the same maintenance operation.
	sort.SliceStable(movable, func(i, j int) bool {
		left, leftOK := podRequests(movable[i])
		right, rightOK := podRequests(movable[j])
		if leftOK && rightOK {
			if left.memoryBytes != right.memoryBytes {
				return left.memoryBytes > right.memoryBytes
			}
			if left.cpuMilli != right.cpuMilli {
				return left.cpuMilli > right.cpuMilli
			}
		}
		return podKey(movable[i]) < podKey(movable[j])
	})

	for _, item := range movable {
		request, requestOK := podRequests(item)
		request.pods = 1
		placed := false
		if requestOK {
			for index := range candidates {
				if candidates[index].remaining.fits(request) && podFitsNode(item, candidates[index].node, resources) {
					candidates[index].remaining.subtract(request)
					decisions[podKey(item)] = true
					placed = true
					break
				}
			}
		}
		if !placed {
			decisions[podKey(item)] = false
			// One unschedulable target Pod makes the whole disruption proof
			// unsafe. Remaining entries are explicitly false for clarity.
			for _, remaining := range movable {
				if _, exists := decisions[podKey(remaining)]; !exists {
					decisions[podKey(remaining)] = false
				}
			}
			break
		}
	}
	return decisions
}

func schedulingCandidates(target string, resources resourceSet) ([]nodeBudget, bool) {
	candidates := make([]nodeBudget, 0, len(resources.nodes))
	for _, item := range resources.nodes {
		if item.Metadata.Name == target || item.Spec.Unschedulable || !nodeReady(item) {
			continue
		}
		capacity, ok := nodeCapacity(item)
		if !ok {
			continue
		}
		used := resourceBudget{}
		valid := true
		for _, running := range resources.pods {
			if running.Spec.NodeName != item.Metadata.Name || terminalPod(running) {
				continue
			}
			request, requestOK := podRequests(running)
			if !requestOK {
				valid = false
				break
			}
			// Every scheduled Pod consumes one pod slot. The pod request map
			// may also contain an explicit `pods` request; it is not a normal
			// user-facing request, so count it only once.
			request.pods = 1
			used.cpuMilli += request.cpuMilli
			used.memoryBytes += request.memoryBytes
			used.ephemeralBytes += request.ephemeralBytes
			used.pods += request.pods
		}
		if !valid || !capacity.fits(used) {
			continue
		}
		capacity.subtract(used)
		candidates = append(candidates, nodeBudget{node: item, remaining: capacity})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].node.Metadata.Name < candidates[j].node.Metadata.Name })
	return candidates, len(candidates) > 0
}

func nodeReady(item node) bool {
	for _, condition := range item.Status.Conditions {
		if condition.Type == "Ready" {
			return condition.Status == "True"
		}
	}
	return false
}

func nodeCapacity(item node) (resourceBudget, bool) {
	if item.Status.Allocatable == nil {
		return resourceBudget{}, false
	}
	var result resourceBudget
	var ok bool
	if result.cpuMilli, ok = parseResourceQuantity(item.Status.Allocatable["cpu"], "cpu"); !ok {
		return resourceBudget{}, false
	}
	if result.memoryBytes, ok = parseResourceQuantity(item.Status.Allocatable["memory"], "memory"); !ok {
		return resourceBudget{}, false
	}
	if result.ephemeralBytes, ok = parseResourceQuantity(item.Status.Allocatable["ephemeral-storage"], "memory"); !ok {
		return resourceBudget{}, false
	}
	if result.pods, ok = parseResourceQuantity(item.Status.Allocatable["pods"], "integer"); !ok || result.pods <= 0 {
		return resourceBudget{}, false
	}
	return result, true
}

func podRequests(item pod) (resourceBudget, bool) {
	var app resourceBudget
	for _, container := range item.Spec.Containers {
		request, ok := containerRequests(container)
		if !ok {
			return resourceBudget{}, false
		}
		app.cpuMilli += request.cpuMilli
		app.memoryBytes += request.memoryBytes
		app.ephemeralBytes += request.ephemeralBytes
	}
	var initMax resourceBudget
	for _, container := range item.Spec.InitContainers {
		request, ok := containerRequests(container)
		if !ok {
			return resourceBudget{}, false
		}
		if request.cpuMilli > initMax.cpuMilli {
			initMax.cpuMilli = request.cpuMilli
		}
		if request.memoryBytes > initMax.memoryBytes {
			initMax.memoryBytes = request.memoryBytes
		}
		if request.ephemeralBytes > initMax.ephemeralBytes {
			initMax.ephemeralBytes = request.ephemeralBytes
		}
	}
	if initMax.cpuMilli > app.cpuMilli {
		app.cpuMilli = initMax.cpuMilli
	}
	if initMax.memoryBytes > app.memoryBytes {
		app.memoryBytes = initMax.memoryBytes
	}
	if initMax.ephemeralBytes > app.ephemeralBytes {
		app.ephemeralBytes = initMax.ephemeralBytes
	}
	return app, true
}

func containerRequests(item container) (resourceBudget, bool) {
	result := resourceBudget{}
	for name, raw := range item.Resources.Requests {
		kind := ""
		switch name {
		case "cpu":
			kind = "cpu"
		case "memory":
			kind = "memory"
		case "ephemeral-storage":
			kind = "memory"
		case "pods":
			kind = "integer"
		default:
			// Extended resources and hugepages are intentionally not guessed.
			value, valid := rawQuantity(raw)
			if !valid || value != "0" {
				return resourceBudget{}, false
			}
			continue
		}
		value, ok := parseResourceQuantity(stringValue(raw), kind)
		if !ok {
			return resourceBudget{}, false
		}
		switch name {
		case "cpu":
			result.cpuMilli += value
		case "memory":
			result.memoryBytes += value
		case "ephemeral-storage":
			result.ephemeralBytes += value
		case "pods":
			result.pods += value
		}
	}
	return result, true
}

func stringValue(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			return value
		}
	}
	return trimmed
}

func rawQuantity(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "0", true
	}
	return stringValue(raw), true
}

func parseResourceQuantity(raw, kind string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return 0, true
	}
	if strings.HasPrefix(raw, "-") {
		return 0, false
	}
	multiplier := float64(1)
	number := raw
	if kind == "cpu" {
		switch {
		case strings.HasSuffix(raw, "n"):
			multiplier = 0.000001
			number = strings.TrimSuffix(raw, "n")
		case strings.HasSuffix(raw, "u"):
			multiplier = 0.001
			number = strings.TrimSuffix(raw, "u")
		case strings.HasSuffix(raw, "m"):
			multiplier = 1
			number = strings.TrimSuffix(raw, "m")
		default:
			multiplier = 1000
		}
	} else if kind == "memory" {
		// Longest suffixes must be checked first (for example, `Mi` before
		// `M`); using a map here would make otherwise valid quantities depend on
		// randomized map iteration order.
		for _, suffix := range []struct {
			name string
			unit float64
		}{
			{name: "Ki", unit: 1 << 10}, {name: "Mi", unit: 1 << 20},
			{name: "Gi", unit: 1 << 30}, {name: "Ti", unit: 1 << 40},
			{name: "Pi", unit: 1 << 50}, {name: "Ei", unit: 1 << 60},
			{name: "k", unit: 1e3}, {name: "M", unit: 1e6}, {name: "G", unit: 1e9},
			{name: "T", unit: 1e12}, {name: "P", unit: 1e15}, {name: "E", unit: 1e18},
		} {
			if strings.HasSuffix(raw, suffix.name) {
				multiplier = suffix.unit
				number = strings.TrimSuffix(raw, suffix.name)
				break
			}
		}
	} else if kind == "integer" {
		if strings.ContainsAny(raw, ".eE") {
			return 0, false
		}
	}
	value, err := strconv.ParseFloat(number, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	value *= multiplier
	if value < 0 || value > float64(math.MaxInt64) {
		return 0, false
	}
	if kind == "integer" && math.Trunc(value) != value {
		return 0, false
	}
	// Requests are rounded up so a fractional quantity can never make a
	// placement appear safer than it is.
	return int64(math.Ceil(value)), true
}

func podFitsNode(item pod, candidate node, resources resourceSet) bool {
	for key, expected := range item.Spec.NodeSelector {
		if candidate.Metadata.Labels[key] != expected {
			return false
		}
	}
	affinity, ok := decodeAffinity(item.Spec.Affinity)
	if !ok {
		return false
	}
	if affinity.NodeAffinity != nil && affinity.NodeAffinity.Required != nil && !nodeSelectorSetMatches(*affinity.NodeAffinity.Required, candidate) {
		return false
	}
	if !toleratesTaints(item.Spec.Tolerations, candidate.Spec.Taints) {
		return false
	}
	if !requiredPodAffinityMatches(item, candidate, affinity, resources) {
		return false
	}
	if len(item.Spec.TopologySpreadConstraints) > 0 {
		// Preferred spread is safe to ignore, but a DoNotSchedule constraint
		// requires a full scheduler simulation that is outside this closed
		// reader. Keep the old fail-closed behavior for it.
		for _, raw := range item.Spec.TopologySpreadConstraints {
			var constraint struct {
				WhenUnsatisfiable string `json:"whenUnsatisfiable"`
			}
			if json.Unmarshal(raw, &constraint) != nil || constraint.WhenUnsatisfiable == "DoNotSchedule" {
				return false
			}
		}
	}
	return true
}

func decodeAffinity(raw json.RawMessage) (affinitySpec, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return affinitySpec{}, true
	}
	var result affinitySpec
	if json.Unmarshal(trimmed, &result) != nil {
		return affinitySpec{}, false
	}
	return result, true
}

func nodeSelectorSetMatches(value nodeSelectorSet, candidate node) bool {
	if len(value.NodeSelectorTerms) == 0 {
		return false
	}
	for _, term := range value.NodeSelectorTerms {
		matches := true
		for _, expression := range term.MatchExpressions {
			if !nodeRequirementMatches(expression, candidate.Metadata.Labels, candidate.Metadata.Name) {
				matches = false
				break
			}
		}
		if matches {
			for _, expression := range term.MatchFields {
				if expression.Key != "metadata.name" || !nodeRequirementMatches(expression, map[string]string{"metadata.name": candidate.Metadata.Name}, candidate.Metadata.Name) {
					matches = false
					break
				}
			}
		}
		if matches {
			return true
		}
	}
	return false
}

func nodeRequirementMatches(requirement nodeSelectorRequirement, labels map[string]string, nodeName string) bool {
	value, exists := labels[requirement.Key]
	switch requirement.Operator {
	case "In":
		return exists && len(requirement.Values) > 0 && contains(requirement.Values, value)
	case "NotIn":
		return len(requirement.Values) > 0 && (!exists || !contains(requirement.Values, value))
	case "Exists":
		return len(requirement.Values) == 0 && exists
	case "DoesNotExist":
		return len(requirement.Values) == 0 && !exists
	default:
		return false
	}
}

func toleratesTaints(tolerations []toleration, taints []taint) bool {
	for _, taint := range taints {
		if taint.Effect != "NoSchedule" && taint.Effect != "NoExecute" {
			continue
		}
		matched := false
		for _, toleration := range tolerations {
			effectMatches := toleration.Effect == "" || toleration.Effect == taint.Effect
			if !effectMatches || (toleration.Key != "" && toleration.Key != taint.Key) {
				continue
			}
			operator := toleration.Operator
			if operator == "" {
				operator = "Equal"
			}
			switch operator {
			case "Exists":
				matched = true
			case "Equal":
				if toleration.Key == taint.Key && toleration.Value == taint.Value {
					matched = true
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func requiredPodAffinityMatches(item pod, candidate node, affinity affinitySpec, resources resourceSet) bool {
	if affinity.PodAffinity != nil {
		for _, term := range affinity.PodAffinity.Required {
			if !podAffinityTermMatches(item, candidate, term, resources, false) {
				return false
			}
		}
	}
	if affinity.PodAntiAffinity != nil {
		for _, term := range affinity.PodAntiAffinity.Required {
			if podAffinityTermMatches(item, candidate, term, resources, true) {
				return false
			}
		}
	}
	return true
}

func podAffinityTermMatches(item pod, candidate node, term podAffinityTerm, resources resourceSet, anti bool) bool {
	if term.LabelSelector == nil || term.TopologyKey == "" || len(term.NamespaceSelector) > 0 && !bytes.Equal(bytes.TrimSpace(term.NamespaceSelector), []byte("null")) {
		return false
	}
	candidateDomain := topologyValue(candidate, term.TopologyKey)
	if candidateDomain == "" {
		return false
	}
	for _, existing := range resources.pods {
		if terminalPod(existing) || existing.Spec.NodeName == "" {
			continue
		}
		if !podNamespaceMatches(item.Metadata.Namespace, existing.Metadata.Namespace, term.Namespaces) {
			continue
		}
		if matched, err := selectorMatches(term.LabelSelector, existing.Metadata.Labels); err != nil || !matched {
			continue
		}
		var existingNode node
		found := false
		for _, candidateNode := range resources.nodes {
			if candidateNode.Metadata.Name == existing.Spec.NodeName {
				existingNode = candidateNode
				found = true
				break
			}
		}
		if found && topologyValue(existingNode, term.TopologyKey) == candidateDomain {
			return true
		}
	}
	return false
}

func podNamespaceMatches(podNamespace, existingNamespace string, namespaces []string) bool {
	if len(namespaces) == 0 {
		return podNamespace == existingNamespace
	}
	return contains(namespaces, existingNamespace)
}

func topologyValue(item node, key string) string {
	if value := item.Metadata.Labels[key]; value != "" {
		return value
	}
	if key == "kubernetes.io/hostname" {
		return item.Metadata.Name
	}
	return ""
}

func podKey(item pod) string {
	if item.Metadata.UID != "" {
		return item.Metadata.UID
	}
	return namespaced(item.Metadata.Namespace, item.Metadata.Name)
}
