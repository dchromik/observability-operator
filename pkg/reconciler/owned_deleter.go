package reconciler

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type ownedDeleter struct {
	resource client.Object
	owner    metav1.OwnerReference
	reader   client.Reader
}

// NewOwnedDeleter deletes only resources solely owned by the expected identity.
// An uncached read and delete preconditions prevent stale cutover plans from
// deleting resources whose ownership or identity changed in the meantime.
func NewOwnedDeleter(resource client.Object, owner metav1.OwnerReference, reader client.Reader) Reconciler {
	return ownedDeleter{resource: resource, owner: owner, reader: reader}
}

func (r ownedDeleter) Reconcile(ctx context.Context, c client.Client, _ *runtime.Scheme) error {
	if r.reader == nil {
		return fmt.Errorf("owned deletion requires an uncached reader")
	}
	if err := validateSharedOwners([]metav1.OwnerReference{r.owner}); err != nil {
		return err
	}
	current := r.resource.DeepCopyObject().(client.Object)
	if err := r.reader.Get(ctx, client.ObjectKeyFromObject(current), current); err != nil {
		return client.IgnoreNotFound(err)
	}
	if err := validateOwnedDeletion(current, r.owner); err != nil {
		return err
	}
	uid, version := current.GetUID(), current.GetResourceVersion()
	return client.IgnoreNotFound(c.Delete(ctx, current, client.Preconditions{UID: &uid, ResourceVersion: &version}))
}

func validateOwnedDeletion(current client.Object, expected metav1.OwnerReference) error {
	owners := current.GetOwnerReferences()
	if len(owners) != 1 || owners[0].Name != expected.Name || owners[0].UID != expected.UID || ownerGroupKind(owners[0]) != ownerGroupKind(expected) {
		return fmt.Errorf("resource %s: ownership conflict: expected sole owner %s (UID %s)", client.ObjectKeyFromObject(current), expected.Name, expected.UID)
	}
	if current.GetUID() == "" || current.GetResourceVersion() == "" {
		return fmt.Errorf("resource %s: deletion requires UID and resource version", client.ObjectKeyFromObject(current))
	}
	return nil
}
