package uiplugin

import (
	"context"
	"fmt"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/rhobs/observability-operator/pkg/reconciler"
)

func (rm resourceManager) cleanupObsoleteFrontends(ctx context.Context, plan *sharedPlan) error {
	for _, signal := range plan.Signals {
		if signal.Info == nil {
			continue
		}
		if err := rm.cleanupObsoleteFrontend(ctx, signal, *plan.State); err != nil {
			return fmt.Errorf("UIPlugin %s obsolete frontend: %w", signal.Plugin.Name, err)
		}
	}
	return nil
}

func (rm resourceManager) cleanupObsoleteFrontend(ctx context.Context, signal sharedSignal, state sharedState) error {
	// The shared plugin serves this signal's features now, so its per-type
	// registration must go before the objects it points at. Monitoring keeps
	// its own console name as the shared one.
	if legacy := signal.Info.ConsoleName; legacy != state.Info.ConsoleName {
		if err := client.IgnoreNotFound(rm.deregisterPluginFromConsole(ctx, legacy)); err != nil {
			return err
		}
	}
	owner := metav1.OwnerReference{APIVersion: uiv1alpha1.GroupVersion.String(), Kind: "UIPlugin", Name: signal.Plugin.Name, UID: signal.Plugin.UID}
	for _, object := range obsoleteFrontendObjects(signal, state) {
		if err := reconciler.NewOwnedDeleter(object, owner, rm.apiReader).Reconcile(ctx, rm.k8sClient, rm.scheme); err != nil {
			return err
		}
	}
	return nil
}

func obsoleteFrontendObjects(signal sharedSignal, state sharedState) []client.Object {
	info := *signal.Info
	namespace := info.ResourceNamespace
	keep := map[string]bool{}
	for _, desired := range sharedFrontendObjects(state) {
		keep[frontendObjectIdentity(desired)] = true
	}
	// CR names are unrestricted: a legacy frontend can coincide with a
	// backend workload. Those identities belong to backend reconciliation.
	for _, backend := range backendFrontendDependencies(signal) {
		keep[frontendObjectIdentity(backend)] = true
	}
	// Placement conflicts omit the desired Deployment but never authorize
	// removing the retained live workload.
	keep[frontendObjectIdentity(newDeployment(state.Info, namespace, nil))] = true
	if pluginBackendFeatures(signal.Plugin, info).healthAnalyzer {
		keep[frontendObjectIdentity(newServiceAccount(info.Name, namespace))] = true
	}
	var obsolete []client.Object
	for _, object := range frontendCandidates(signal) {
		if !keep[frontendObjectIdentity(object)] {
			obsolete = append(obsolete, object)
		}
	}
	return obsolete
}

func frontendCandidates(signal sharedSignal) []client.Object {
	info := *signal.Info
	namespace := info.ResourceNamespace
	objects := []client.Object{
		newDeployment(info, namespace, signal.Plugin.Spec.Deployment),
		newService(info, namespace),
		newServiceAccount(info.Name, namespace),
		newConsolePlugin(info, namespace),
		newPluginBackendNetworkPolicy(info.Name, signal.Plugin.Spec.Type, namespace),
	}
	if info.ConfigMap != nil {
		objects = append(objects, info.ConfigMap)
	}
	return append(objects, contributorRBACObjects(signal)...)
}

// backendFrontendDependencies lists every backend identity that can collide with a
// frontend object name, because CR names are unrestricted.
func backendFrontendDependencies(signal sharedSignal) []client.Object {
	info := *signal.Info
	namespace := info.ResourceNamespace
	objects := fixedBackendObjects(namespace)
	if signal.Plugin.Spec.Type == uiv1alpha1.TypeMonitoring {
		objects = append(objects, newHealthAnalyzerDeployment(namespace, signal.Plugin.Name+serviceAccountSuffix, info))
	}
	if pluginBackendFeatures(signal.Plugin, info).korrel8r {
		objects = append(objects, korrel8rBackendObjects(namespace, info)...)
	}
	return objects
}

// fixedBackendObjects are backend names that no frontend may claim, regardless of
// which CR requested them. Korrel8r is per-signal because it only exists while a
// TroubleshootingPanel contributor enables it.
func fixedBackendObjects(namespace string) []client.Object {
	return []client.Object{
		newHealthAnalyzerService(namespace),
		newHealthAnalyzerNetworkPolicy(namespace),
		newComponentHealthConfig(namespace),
		newServiceAccount("perses", namespace),
	}
}

// korrel8rBackendObjects omits the workload when its configuration cannot be built,
// so korrel8r never starts without its ConfigMap.
func korrel8rBackendObjects(namespace string, info UIPluginInfo) []client.Object {
	objects := []client.Object{newKorrel8rService(korrel8rName, namespace)}
	config, err := newKorrel8rConfigMap(korrel8rName, namespace, info)
	if err != nil || config == nil {
		return objects
	}
	return append(objects, config, newKorrel8rDeployment(korrel8rName, namespace, info))
}

func frontendObjectIdentity(object client.Object) string {
	key := client.ObjectKeyFromObject(object)
	// RBAC templates carry a namespace even for cluster-scoped kinds, while the
	// API server drops it from stored objects.
	switch object.(type) {
	case *rbacv1.ClusterRole, *rbacv1.ClusterRoleBinding:
		key.Namespace = ""
	}
	return fmt.Sprintf("%T/%s", object, key)
}
