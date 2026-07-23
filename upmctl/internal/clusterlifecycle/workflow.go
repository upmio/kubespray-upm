// Package clusterlifecycle owns the closed, topology-derived M1 cluster
// workflow. It contains no runner, filesystem, approval, or Operation code:
// callers receive only the immutable sequence that later layers must bind to
// their durable intent before a Vagrant command can run.
package clusterlifecycle

import (
	"fmt"
	"reflect"

	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

const (
	ActionStart   = "cluster.start"
	ActionStop    = "cluster.stop"
	ActionRestart = "cluster.restart"

	StepRevalidate = "REVALIDATE_CLUSTER_BASIS"
	StepHalt       = "VAGRANT_HALT"
	StepUp         = "VAGRANT_UP_NO_PROVISION"
)

// Step is a single immutable execution intent. It intentionally contains no
// command argv: executor code owns the fixed argv mapping and has no access to
// user supplied values.
type Step struct {
	ID       string
	Code     string
	Resource string
}

// Workflow returns the only valid M1 sequence. Restart is a complete stop
// phase followed by a complete start phase; no caller can interleave them.
func Workflow(action string, binding topology.Binding) ([]Step, error) {
	if err := topology.Validate(binding); err != nil {
		return nil, fmt.Errorf("cluster topology: %w", err)
	}
	result := []Step{{ID: "cluster-01-revalidate", Code: StepRevalidate, Resource: "cluster"}}
	appendSteps := func(nodes []topology.Node, code string) {
		for _, node := range nodes {
			result = append(result, Step{ID: fmt.Sprintf("cluster-%02d-%s", len(result)+1, code), Code: code, Resource: node.Name})
		}
	}
	switch action {
	case ActionStop:
		nodes, err := topology.ClusterStopOrder(binding)
		if err != nil {
			return nil, err
		}
		appendSteps(nodes, StepHalt)
	case ActionStart:
		nodes, err := topology.ClusterStartOrder(binding)
		if err != nil {
			return nil, err
		}
		appendSteps(nodes, StepUp)
	case ActionRestart:
		sequence, err := topology.ClusterRestartSequence(binding)
		if err != nil {
			return nil, err
		}
		appendSteps(sequence.Stop, StepHalt)
		appendSteps(sequence.Start, StepUp)
	default:
		return nil, fmt.Errorf("unsupported cluster lifecycle action %q", action)
	}
	return result, nil
}

// Validate proves that a persisted Plan or future Operation has the exact
// current binary's workflow—not merely a sequence of individually permitted
// Vagrant steps.
func Validate(action string, binding topology.Binding, actual []Step) error {
	want, err := Workflow(action, binding)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(actual, want) {
		return fmt.Errorf("cluster workflow does not match the fixed %s sequence", action)
	}
	return nil
}
