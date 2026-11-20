package uiplugin

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
)

// withSharedOwners prepares a desired resource, not a live cluster object. It
// replaces (rather than appends to) owner references so removed and recreated
// contributors cannot leave stale references behind. The caller must use an
// unmanaged updater to avoid adding a controller owner to shared resources.
func withSharedOwners(desired client.Object, signals []sharedSignal) (client.Object, error) {
	contributors, errs := validateSharedSignals(signals)
	if len(errs) > 0 {
		return nil, errs[0]
	}
	if len(contributors) == 0 {
		return nil, fmt.Errorf("cannot apply shared resource without effective owners")
	}
	owners := make([]metav1.OwnerReference, 0, len(contributors))
	seen := map[types.UID]bool{}
	for _, signal := range contributors {
		plugin := signal.Plugin
		if plugin.UID == "" {
			return nil, fmt.Errorf("UIPlugin %s has no UID for shared ownership", plugin.Name)
		}
		if !plugin.DeletionTimestamp.IsZero() {
			return nil, fmt.Errorf("deleting UIPlugin %s cannot own desired shared resources", plugin.Name)
		}
		if seen[plugin.UID] {
			return nil, fmt.Errorf("duplicate UIPlugin UID %s for shared ownership", plugin.UID)
		}
		seen[plugin.UID] = true
		owners = append(owners, metav1.OwnerReference{
			APIVersion: uiv1alpha1.GroupVersion.String(),
			Kind:       "UIPlugin",
			Name:       plugin.Name,
			UID:        plugin.UID,
			// No controller or blockOwnerDeletion flags: every contributor is
			// an equal GC owner, and no one CR controls the shared resource.
		})
	}
	result := desired.DeepCopyObject().(client.Object)
	result.SetOwnerReferences(owners)
	return result, nil
}
