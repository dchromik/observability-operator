package uiplugin

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/rhobs/observability-operator/pkg/reconciler"
)

func (rm resourceManager) cleanupObsoleteMonitoringFrontends(ctx context.Context, plan *sharedPlan) error {
	for _, signal := range plan.Signals {
		if signal.Plugin.Spec.Type != uiv1alpha1.TypeMonitoring || signal.Info == nil {
			continue
		}
		if err := rm.cleanupObsoleteMonitoringFrontend(ctx, signal, *plan.State); err != nil {
			return fmt.Errorf("UIPlugin %s obsolete frontend: %w", signal.Plugin.Name, err)
		}
	}
	return nil
}

func (rm resourceManager) cleanupObsoleteMonitoringFrontend(ctx context.Context, signal sharedSignal, state sharedState) error {
	owner := metav1.OwnerReference{APIVersion: uiv1alpha1.GroupVersion.String(), Kind: "UIPlugin", Name: signal.Plugin.Name, UID: signal.Plugin.UID}
	for _, object := range obsoleteMonitoringFrontendObjects(signal, state) {
		if err := reconciler.NewOwnedDeleter(object, owner, rm.apiReader).Reconcile(ctx, rm.k8sClient, rm.scheme); err != nil {
			return err
		}
	}
	return nil
}

func obsoleteMonitoringFrontendObjects(signal sharedSignal, state sharedState) []client.Object {
	info := *signal.Info
	namespace := info.ResourceNamespace
	keep := map[string]bool{}
	for _, desired := range sharedFrontendObjects(state) {
		keep[frontendObjectIdentity(desired)] = true
	}
	// CR names are unrestricted: a legacy frontend can coincide with a
	// backend workload. Those identities belong to backend reconciliation.
	for _, backend := range monitoringBackendFrontendDependencies(signal) {
		keep[frontendObjectIdentity(backend)] = true
	}
	// Placement conflicts omit the desired Deployment but never authorize
	// removing the retained live workload.
	keep[frontendObjectIdentity(newDeployment(state.Info, namespace, nil))] = true
	if pluginBackendFeatures(signal.Plugin, info).healthAnalyzer {
		keep[frontendObjectIdentity(newServiceAccount(info.Name, namespace))] = true
	}
	var obsolete []client.Object
	for _, object := range monitoringFrontendCandidates(signal) {
		if !keep[frontendObjectIdentity(object)] {
			obsolete = append(obsolete, object)
		}
	}
	return obsolete
}

func monitoringFrontendCandidates(signal sharedSignal) []client.Object {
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

func monitoringBackendFrontendDependencies(signal sharedSignal) []client.Object {
	namespace := signal.Info.ResourceNamespace
	return []client.Object{
		newHealthAnalyzerDeployment(namespace, signal.Plugin.Name+serviceAccountSuffix, *signal.Info),
		newHealthAnalyzerService(namespace),
		newHealthAnalyzerNetworkPolicy(namespace),
		newComponentHealthConfig(namespace),
		newServiceAccount("perses", namespace),
	}
}

func frontendObjectIdentity(object client.Object) string {
	return fmt.Sprintf("%T/%s", object, client.ObjectKeyFromObject(object))
}
