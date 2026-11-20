package uiplugin

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/rhobs/observability-operator/pkg/reconciler"
)

// sharedFrontendReconcilers prepares only frontend resources. The caller must
// reconcile guarded shared network policies before applying these components,
// and handle registration, backend reconciliation and cutover separately.
// It is not wired into the live controller until those lifecycle guards exist.
func sharedFrontendReconcilers(state sharedState, signals []sharedSignal) ([]reconciler.Reconciler, error) {
	info := state.Info
	namespace := info.ResourceNamespace
	objects := []client.Object{
		newServiceAccount(info.Name, namespace),
		newService(info, namespace),
		newConsolePlugin(info, namespace),
	}
	if info.ConfigMap != nil {
		objects = append(objects, info.ConfigMap)
	}
	objects = append(objects, state.RBAC...)
	// A nil placement means a conflict, not default scheduling. Omitting the
	// entire Deployment preserves the live last-known-good state across restarts.
	if state.Placement != nil {
		objects = append(objects, newDeployment(info, namespace, state.Placement))
	}

	components := make([]reconciler.Reconciler, 0, len(objects))
	for _, object := range objects {
		desired, err := withSharedOwners(object, signals)
		if err != nil {
			return nil, err
		}
		// Labels must not depend on which contributor happens to be first.
		components = append(components, reconciler.NewUnmanagedUpdater(desired, &metav1.ObjectMeta{Name: sharedPluginName}))
	}
	return components, nil
}
