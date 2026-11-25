package uiplugin

import (
	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/rhobs/observability-operator/pkg/reconciler"
)

type backendFeatures struct {
	korrel8r       bool
	healthAnalyzer bool
	perses         bool
}

func pluginBackendFeatures(plugin *uiv1alpha1.UIPlugin, info UIPluginInfo) backendFeatures {
	features := backendFeatures{korrel8r: plugin.Spec.Type == uiv1alpha1.TypeTroubleshootingPanel && info.Korrel8rImage != ""}
	config := plugin.Spec.Monitoring
	if plugin.Spec.Type != uiv1alpha1.TypeMonitoring || config == nil {
		return features
	}
	healthAnalyzerEnabled, _ := validateHealthanalyzerConfig(config)
	incidentsEnabled, _ := validateIncidentsConfig(config)
	persesEnabled, _ := validatePersesConfig(config)
	features.healthAnalyzer = (healthAnalyzerEnabled || incidentsEnabled) && info.HealthAnalyzerImage != ""
	features.perses = persesEnabled
	return features
}

func pluginBackendReconcilers(plugin *uiv1alpha1.UIPlugin, info UIPluginInfo, logger logr.Logger, apiReader client.Reader) []reconciler.Reconciler {
	features := pluginBackendFeatures(plugin, info)
	components := pluginBackendNetworkPolicyReconcilers(plugin, info, apiReader, features)
	switch plugin.Spec.Type {
	case uiv1alpha1.TypeLogging:
		for _, role := range info.ClusterRoles {
			if role == nil {
				continue
			}
			components = append(components, reconciler.NewUpdater(role, plugin))
		}
	case uiv1alpha1.TypeTroubleshootingPanel:
		if features.korrel8r {
			components = append(components, korrel8rComponentReconcilers(plugin, info)...)
		}
	case uiv1alpha1.TypeMonitoring:
		components = append(components, healthAnalyzerComponentReconcilers(plugin, info, features.healthAnalyzer)...)
		components = append(components, persesComponentReconcilers(plugin, info, logger, features.perses)...)
	}
	return components
}

func korrel8rComponentReconcilers(plugin *uiv1alpha1.UIPlugin, info UIPluginInfo) []reconciler.Reconciler {
	namespace := info.ResourceNamespace
	components := []reconciler.Reconciler{reconciler.NewUpdater(newKorrel8rService(korrel8rName, namespace), plugin)}
	config, err := newKorrel8rConfigMap(korrel8rName, namespace, info)
	if err != nil || config == nil {
		return components
	}
	return append(components,
		reconciler.NewUpdater(config, plugin),
		reconciler.NewUpdater(newKorrel8rDeployment(korrel8rName, namespace, info), plugin),
	)
}

func healthAnalyzerComponentReconcilers(plugin *uiv1alpha1.UIPlugin, info UIPluginInfo, enabled bool) []reconciler.Reconciler {
	namespace := info.ResourceNamespace
	serviceAccountName := plugin.Name + serviceAccountSuffix
	return []reconciler.Reconciler{
		reconciler.NewOptionalUpdater(componentsHealthClusterRole("components-health-view"), plugin, enabled),
		reconciler.NewOptionalUpdater(newClusterRoleBinding(namespace, serviceAccountName, "components-health-view", plugin.Name+"-components-health-view"), plugin, enabled),
		reconciler.NewOptionalUpdater(newComponentHealthConfig(namespace), plugin, enabled),
		reconciler.NewOptionalUpdater(newClusterRoleBinding(namespace, serviceAccountName, "cluster-monitoring-view", plugin.Name+"cluster-monitoring-view"), plugin, enabled),
		reconciler.NewOptionalUpdater(newClusterRoleBinding(namespace, serviceAccountName, "system:auth-delegator", serviceAccountName+"-system-auth-delegator"), plugin, enabled),
		reconciler.NewOptionalUpdater(newAlertManagerViewRoleBinding(serviceAccountName, namespace), plugin, enabled),
		reconciler.NewOptionalUpdater(newHealthAnalyzerPrometheusRole(namespace), plugin, enabled),
		reconciler.NewOptionalUpdater(newHealthAnalyzerPrometheusRoleBinding(namespace), plugin, enabled),
		reconciler.NewOptionalUpdater(newHealthAnalyzerService(namespace), plugin, enabled),
		reconciler.NewOptionalUpdater(newHealthAnalyzerDeployment(namespace, serviceAccountName, info), plugin, enabled),
		reconciler.NewOptionalUpdater(newHealthAnalyzerServiceMonitor(namespace), plugin, enabled),
	}
}

func persesComponentReconcilers(plugin *uiv1alpha1.UIPlugin, info UIPluginInfo, logger logr.Logger, enabled bool) []reconciler.Reconciler {
	namespace := info.ResourceNamespace
	serviceAccountName := "perses" + serviceAccountSuffix
	components := []reconciler.Reconciler{
		reconciler.NewOptionalUpdater(newServiceAccount("perses", namespace), plugin, enabled),
		reconciler.NewOptionalUpdater(newClusterRoleBinding(namespace, serviceAccountName, "system:auth-delegator", serviceAccountName+"-system-auth-delegator"), plugin, enabled),
		reconciler.NewOptionalUpdater(newPersesClusterRole(), plugin, enabled),
		reconciler.NewOptionalUpdater(newClusterRoleBinding(namespace, serviceAccountName, "perses-cr", serviceAccountName+"-perses-cr"), plugin, enabled),
		reconciler.NewOptionalUpdater(newPerses(namespace, info.PersesImage), plugin, enabled),
		reconciler.NewOptionalUpdater(newPrometheusGlobalDatasource(), plugin, enabled),
		reconciler.NewOptionalUpdater(newAcceleratorsDatasource(namespace), plugin, enabled),
	}
	acceleratorsDashboard, err := newAcceleratorsDashboard(namespace)
	if err != nil {
		logger.Error(err, "Cannot build Accelerators dashboard")
	} else {
		components = append(components, reconciler.NewOptionalUpdater(acceleratorsDashboard, plugin, enabled))
	}
	apmDashboard, err := newAPMDashboard(namespace)
	if err != nil {
		logger.Error(err, "Cannot build APM dashboard")
	} else {
		components = append(components, reconciler.NewOptionalUpdater(apmDashboard, plugin, enabled))
	}
	return components
}
