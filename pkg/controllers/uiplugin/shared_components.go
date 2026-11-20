package uiplugin

import (
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/rhobs/observability-operator/pkg/reconciler"
)

// Registration and cutover remain the caller's responsibility. This builder is
// not wired into the live controller until those lifecycle guards exist.
func sharedFrontendReconcilers(state sharedState, signals []sharedSignal, apiReader client.Reader) ([]reconciler.Reconciler, error) {
	objects := sharedFrontendObjects(state)
	components := make([]reconciler.Reconciler, 0, len(objects))
	for _, object := range objects {
		desired, err := withSharedOwners(object, signals)
		if err != nil {
			return nil, err
		}
		if policy, ok := desired.(*networkingv1.NetworkPolicy); ok {
			components = append(components, reconciler.NewSharedNetworkPolicyUpdater(policy, apiReader))
			continue
		}
		// Labels must not depend on which contributor happens to be first.
		components = append(components, reconciler.NewUnmanagedUpdater(desired, &metav1.ObjectMeta{Name: sharedPluginName}))
	}
	return components, nil
}

func sharedFrontendObjects(state sharedState) []client.Object {
	info := state.Info
	namespace := info.ResourceNamespace
	// Monitoring's policy covers the frontend and both ACM proxy listeners,
	// including when Monitoring joins an already-running shared frontend.
	policy := newPluginBackendNetworkPolicy(info.Name, uiv1alpha1.TypeMonitoring, namespace)
	policy.Labels = componentLabels(info.Name)
	objects := []client.Object{
		policy,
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

	return objects
}
