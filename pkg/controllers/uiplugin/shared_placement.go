package uiplugin

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
)

// placementContributor is one UIPlugin's stated value for a disputed selector key.
type placementContributor struct {
	Name  string
	Value string
}

// placementConflict lists every contributor to a disputed nodeSelector key,
// including contributors that agree with one another: a pure render cannot know
// which CRs match the retained placement, so it reports all of them.
type placementConflict struct {
	Key          string
	Contributors []placementContributor // Sorted by Name.
}

func (c placementConflict) Error() string {
	contributors := make([]string, 0, len(c.Contributors))
	for _, contributor := range c.Contributors {
		contributors = append(contributors, contributor.Name+"="+contributor.Value)
	}
	return fmt.Sprintf("conflicting nodeSelector key %q: %s", c.Key, strings.Join(contributors, ", "))
}

// tolerationKey is the comparable identity of a Toleration, whose TolerationSeconds
// pointer makes the API value itself incomparable.
type tolerationKey struct {
	key        string
	operator   corev1.TolerationOperator
	value      string
	effect     corev1.TaintEffect
	seconds    int64
	hasSeconds bool // An absent duration stays distinct from an explicit zero.
}

func newTolerationKey(toleration *corev1.Toleration) tolerationKey {
	key := tolerationKey{
		key:      toleration.Key,
		operator: toleration.Operator,
		value:    toleration.Value,
		effect:   toleration.Effect,
	}
	if toleration.TolerationSeconds != nil {
		key.seconds = *toleration.TolerationSeconds
		key.hasSeconds = true
	}
	return key
}

// compare orders keys field by field, so the merged list does not depend on input order.
func (k tolerationKey) compare(other tolerationKey) int {
	if ordered := cmp.Or(
		cmp.Compare(k.key, other.key),
		cmp.Compare(k.operator, other.operator),
		cmp.Compare(k.value, other.value),
		cmp.Compare(k.effect, other.effect),
	); ordered != 0 {
		return ordered
	}
	if k.hasSeconds != other.hasSeconds {
		if other.hasSeconds {
			return -1 // Absent sorts before any explicit duration.
		}
		return 1
	}
	return cmp.Compare(k.seconds, other.seconds)
}

// mergeSharedPlacement unions the explicit placement of every contributing CR.
// An omitted selector contributes nothing and never conflicts; defaults stay with
// createNodeSelectorAndTolerations. The result is order-independent and aliases
// neither the input CRs nor defaultNodeSelector. A conflict yields a nil
// placement: the caller keeps the last known good Deployment.
func mergeSharedPlacement(plugins []*uiv1alpha1.UIPlugin) (*uiv1alpha1.DeploymentConfig, []placementConflict) {
	selectors := map[string]map[string][]string{} // key -> value -> contributing CR names.
	tolerations := map[tolerationKey]corev1.Toleration{}
	for _, plugin := range plugins {
		if plugin == nil || plugin.Spec.Deployment == nil {
			continue
		}
		for key, value := range plugin.Spec.Deployment.NodeSelector {
			if selectors[key] == nil {
				selectors[key] = map[string][]string{}
			}
			selectors[key][value] = append(selectors[key][value], plugin.Name)
		}
		for i := range plugin.Spec.Deployment.Tolerations {
			toleration := &plugin.Spec.Deployment.Tolerations[i]
			tolerations[newTolerationKey(toleration)] = *toleration.DeepCopy()
		}
	}

	return renderPlacement(selectors, tolerations)
}

// renderPlacement resolves collected contributor values into one placement.
func renderPlacement(selectors map[string]map[string][]string, tolerations map[tolerationKey]corev1.Toleration) (*uiv1alpha1.DeploymentConfig, []placementConflict) {
	nodeSelector := make(map[string]string, len(selectors))
	var conflicts []placementConflict
	for _, key := range slices.Sorted(maps.Keys(selectors)) {
		values := selectors[key]
		if len(values) > 1 {
			conflicts = append(conflicts, newPlacementConflict(key, values))
			continue
		}
		for value := range values {
			nodeSelector[key] = value
		}
	}
	if len(conflicts) > 0 {
		return nil, conflicts
	}

	// A nil selector means "use the defaults"; an empty one would suppress them.
	placement := &uiv1alpha1.DeploymentConfig{}
	if len(nodeSelector) > 0 {
		placement.NodeSelector = nodeSelector
	}
	for _, key := range slices.SortedFunc(maps.Keys(tolerations), tolerationKey.compare) {
		placement.Tolerations = append(placement.Tolerations, tolerations[key])
	}
	return placement, nil
}

// newPlacementConflict flattens one disputed key into contributors sorted by name.
func newPlacementConflict(key string, values map[string][]string) placementConflict {
	conflict := placementConflict{Key: key}
	for value, names := range values {
		for _, name := range names {
			conflict.Contributors = append(conflict.Contributors, placementContributor{Name: name, Value: value})
		}
	}
	slices.SortFunc(conflict.Contributors, func(a, b placementContributor) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return conflict
}
