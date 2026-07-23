package topology

// ClusterLifecycleSequence is the closed, role-derived order for a full M1
// cluster restart. Stop and Start remain separate slices so the future
// executor can persist the complete stop phase before it starts any machine.
type ClusterLifecycleSequence struct {
	Stop  []Node
	Start []Node
}

// ClusterStopOrder returns the only M1 graceful-stop order: ordinary Workers
// descending, then the service/storage convention node, and finally the sole
// control-plane/etcd node. It accepts only the exact topology binding used by
// mutation planning; callers must not substitute config.rb or VM names.
func ClusterStopOrder(binding Binding) ([]Node, error) {
	if err := Validate(binding); err != nil {
		return nil, err
	}
	result := make([]Node, len(binding.Nodes))
	for index := range binding.Nodes {
		result[len(binding.Nodes)-1-index] = binding.Nodes[index]
	}
	return result, nil
}

// ClusterStartOrder returns the only M1 startup order: the sole control-plane
// and etcd node, then the service/storage convention node, then ordinary
// Workers in ascending index order. Per-role readiness gates are deliberately
// enforced by the future executor between these stable sequence entries.
func ClusterStartOrder(binding Binding) ([]Node, error) {
	if err := Validate(binding); err != nil {
		return nil, err
	}
	return append([]Node(nil), binding.Nodes...), nil
}

// ClusterRestartSequence binds the complete stop phase and complete start
// phase from the same immutable inventory proof. It does not authorize a
// caller to begin Start before every Stop entry has durable completion proof.
func ClusterRestartSequence(binding Binding) (ClusterLifecycleSequence, error) {
	stop, err := ClusterStopOrder(binding)
	if err != nil {
		return ClusterLifecycleSequence{}, err
	}
	start, err := ClusterStartOrder(binding)
	if err != nil {
		return ClusterLifecycleSequence{}, err
	}
	return ClusterLifecycleSequence{Stop: stop, Start: start}, nil
}
