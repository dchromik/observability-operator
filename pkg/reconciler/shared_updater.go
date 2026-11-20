package reconciler

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	"github.com/rhobs/observability-operator/pkg/controllers/util"
)

type sharedUpdater struct {
	resource      client.Object
	componentName string
	apiReader     client.Reader
}

// NewSharedUpdater requires prepared non-controller references to owners whose
// scope permits owning the resource. Matching live owner identity authorizes
// legacy conversion; labels alone never authorize adoption. apiReader must be
// uncached, since managed resources can leave the cache's label selector.
func NewSharedUpdater(resource client.Object, componentName string, apiReader client.Reader) Reconciler {
	return sharedUpdater{resource: resource, componentName: componentName, apiReader: apiReader}
}

func (r sharedUpdater) Reconcile(ctx context.Context, c client.Client, scheme *runtime.Scheme) error {
	desired, err := r.desiredResource(scheme)
	if err != nil {
		return err
	}
	current, err := r.readOrReserve(ctx, c, desired)
	if err != nil {
		return err
	}
	if err := CheckSharedOwners(current, desired.GetOwnerReferences()); err != nil {
		return err
	}
	if err := replaceSharedOwners(ctx, c, current, desired.GetOwnerReferences()); err != nil {
		return err
	}
	desired.SetUID(current.GetUID())
	desired.SetResourceVersion(current.GetResourceVersion())
	return NewUnmanagedUpdater(desired, &metav1.ObjectMeta{Name: r.componentName}).Reconcile(ctx, c, scheme)
}

func (r sharedUpdater) desiredResource(scheme *runtime.Scheme) (client.Object, error) {
	desired := r.resource.DeepCopyObject().(client.Object)
	if desired.GetName() == "" {
		return nil, fmt.Errorf("shared resource name must be set")
	}
	if err := validateSharedOwners(desired.GetOwnerReferences()); err != nil {
		return nil, err
	}
	gvk, err := apiutil.GVKForObject(desired, scheme)
	if err != nil {
		return nil, err
	}
	desired.GetObjectKind().SetGroupVersionKind(gvk)
	util.AddCommonLabels(desired, r.componentName)
	return desired, nil
}

func (r sharedUpdater) readOrReserve(ctx context.Context, c client.Client, desired client.Object) (client.Object, error) {
	key := client.ObjectKeyFromObject(desired)
	gvk := desired.GetObjectKind().GroupVersionKind()
	var current client.Object = &unstructured.Unstructured{}
	current.GetObjectKind().SetGroupVersionKind(gvk)
	// Always read live: an unlabeled resource must not look like a free name.
	err := r.apiReader.Get(ctx, key, current)
	if apierrors.IsNotFound(err) {
		current = desired.DeepCopyObject().(client.Object)
		// Reserve atomically, never upsert after a miss. An AlreadyExists race
		// is retried from a fresh live read, without modifying the winner.
		err = c.Create(ctx, current, client.FieldOwner("observability-operator"))
	}
	if err != nil {
		return nil, fmt.Errorf("%s %s: failed to read or reserve shared resource: %w", gvk.Kind, key, err)
	}
	return current, nil
}
