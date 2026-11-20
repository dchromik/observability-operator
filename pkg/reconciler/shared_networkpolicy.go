package reconciler

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// NewSharedNetworkPolicyUpdater requires prepared non-controller owner references.
// Existing policies must share an exact owner identity with the desired policy;
// a matching legacy controller owner can be converted in place. With no overlap,
// wait for GC rather than adopting a policy from a previous owner's incarnation.
// apiReader must bypass the cache, just as for NewNetworkPolicyUpdater.
func NewSharedNetworkPolicyUpdater(resource *networkingv1.NetworkPolicy, apiReader client.Reader) Reconciler {
	return networkPolicyReconciler{resource: resource, apiReader: apiReader, present: true, shared: true}
}

func validateSharedPolicyOwners(owners []metav1.OwnerReference) error {
	if len(owners) == 0 {
		return fmt.Errorf("shared policy must have effective owners")
	}
	seen := map[types.UID]bool{}
	for _, owner := range owners {
		if owner.Name == "" || owner.UID == "" || owner.APIVersion == "" || owner.Kind == "" {
			return fmt.Errorf("shared policy owner identity must be complete")
		}
		if _, err := schema.ParseGroupVersion(owner.APIVersion); err != nil {
			return fmt.Errorf("invalid shared policy owner API version: %w", err)
		}
		if (owner.Controller != nil && *owner.Controller) || (owner.BlockOwnerDeletion != nil && *owner.BlockOwnerDeletion) {
			return fmt.Errorf("shared policy owners cannot control or block deletion")
		}
		if seen[owner.UID] {
			return fmt.Errorf("duplicate shared policy owner UID %s", owner.UID)
		}
		seen[owner.UID] = true
	}
	return nil
}

func checkSharedPolicyOwners(current *networkingv1.NetworkPolicy, desired []metav1.OwnerReference) error {
	matched := false
	for _, actual := range current.OwnerReferences {
		allowedKind := slices.ContainsFunc(desired, func(expected metav1.OwnerReference) bool {
			return ownerGroupKind(actual) == ownerGroupKind(expected)
		})
		if !allowedKind || actual.Name == "" || actual.UID == "" {
			return fmt.Errorf("NetworkPolicy %s: ownership conflict: foreign shared owner %v", client.ObjectKeyFromObject(current), actual)
		}
		sameOwner := slices.ContainsFunc(desired, func(expected metav1.OwnerReference) bool {
			return actual.Name == expected.Name && actual.UID == expected.UID && ownerGroupKind(actual) == ownerGroupKind(expected)
		})
		if actual.Controller != nil && *actual.Controller && !sameOwner {
			return fmt.Errorf("NetworkPolicy %s: ownership conflict: foreign controller %v", client.ObjectKeyFromObject(current), actual)
		}
		matched = matched || sameOwner
	}
	if !matched {
		return fmt.Errorf("NetworkPolicy %s: ownership conflict: no shared owner identity matches", client.ObjectKeyFromObject(current))
	}
	return nil
}

func replaceSharedPolicyOwners(ctx context.Context, c client.Client, current *networkingv1.NetworkPolicy, owners []metav1.OwnerReference) error {
	if equality.Semantic.DeepEqual(current.OwnerReferences, owners) {
		return nil
	}
	// SSA merges ownerReferences by UID, and cannot remove entries held by a
	// different field manager. Replace the list explicitly under the same
	// identity/version guard used for apply, without touching policy rules.
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"uid": current.UID, "resourceVersion": current.ResourceVersion, "ownerReferences": owners,
	}})
	if err != nil {
		return err
	}
	if err := c.Patch(ctx, current, client.RawPatch(types.MergePatchType, patch), client.FieldOwner("observability-operator")); err != nil {
		return fmt.Errorf("NetworkPolicy %s: failed to replace shared owners: %w", client.ObjectKeyFromObject(current), err)
	}
	if !equality.Semantic.DeepEqual(current.OwnerReferences, owners) {
		return fmt.Errorf("NetworkPolicy %s: ownership conflict: admission changed shared owners", client.ObjectKeyFromObject(current))
	}
	return nil
}

func ownerGroupKind(owner metav1.OwnerReference) schema.GroupKind {
	return schema.FromAPIVersionAndKind(owner.APIVersion, owner.Kind).GroupKind()
}
