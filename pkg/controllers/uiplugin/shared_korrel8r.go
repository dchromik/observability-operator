package uiplugin

import (
	"context"
	"fmt"
	"maps"
	"slices"

	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
	"github.com/rhobs/observability-operator/pkg/reconciler"
)

// applySharedKorrel8r reconciles the single Korrel8r workload for every shared
// contributor whose frontend proxies to it. Owners are the users, not only the
// contributor that provides the configuration, so the workload outlives a deleted
// TroubleshootingPanel CR while a Logging CR still links to it.
func (rm resourceManager) applySharedKorrel8r(ctx context.Context, plan *sharedPlan) error {
	namespace := rm.pluginConf.ResourcesNamespace
	users := sharedKorrel8rUsers(plan.Signals)
	if len(users) == 0 || legacyRoutesTroubleshootingPanel(plan) {
		return nil
	}
	// Only TroubleshootingPanel configures the workload. Without one there is nothing
	// to render: a Logging-only plan must not create an instance it cannot configure,
	// and the previous owner list already keeps an existing instance alive.
	if !slices.ContainsFunc(users, func(signal sharedSignal) bool { return korrel8rRequired(signal.Plugin, *signal.Info) }) {
		return nil
	}
	info := sharedKorrel8rInfo(*users[0].Info)
	if err := agreeOnKorrel8rConfig(users, namespace, info); err != nil {
		return err
	}
	// The policy precedes the workload it selects, as on the frontend path.
	objects := append([]client.Object{newKorrel8rNetworkPolicy(namespace)}, korrel8rBackendObjects(namespace, info)...)
	components := make([]reconciler.Reconciler, 0, len(objects))
	for _, object := range objects {
		desired, err := withSharedOwners(object, users)
		if err != nil {
			return err
		}
		if policy, ok := desired.(*networkingv1.NetworkPolicy); ok {
			components = append(components, reconciler.NewSharedNetworkPolicyUpdater(policy, rm.apiReader))
			continue
		}
		components = append(components, reconciler.NewSharedUpdater(desired, korrel8rName, rm.apiReader))
	}
	return rm.applyComponents(ctx, components)
}

func sharedKorrel8rUsers(signals []sharedSignal) []sharedSignal {
	var users []sharedSignal
	for _, signal := range signals {
		if signal.Info != nil && korrel8rUsers(signal.Plugin, *signal.Info) {
			users = append(users, signal)
		}
	}
	return users
}

func legacyRoutesTroubleshootingPanel(plan *sharedPlan) bool {
	return slices.ContainsFunc(plan.Legacy, func(plugin *uiv1alpha1.UIPlugin) bool {
		return plugin.Spec.Type == uiv1alpha1.TypeTroubleshootingPanel
	})
}

// sharedKorrel8rInfo renders the workload as the shared frontend service account:
// it is one workload, and monitoring-sa already carries the merged RBAC that the
// per-CR service account had.
func sharedKorrel8rInfo(info UIPluginInfo) UIPluginInfo {
	info.Name = sharedPluginName
	return info
}

// agreeOnKorrel8rConfig rejects users that would describe different configurations,
// since the workload they share can only run one of them.
func agreeOnKorrel8rConfig(users []sharedSignal, namespace string, agreed UIPluginInfo) error {
	expected, err := newKorrel8rConfigMap(korrel8rName, namespace, agreed)
	if err != nil {
		return fmt.Errorf("cannot build shared Korrel8r configuration: %w", err)
	}
	for _, user := range users[1:] {
		other, err := newKorrel8rConfigMap(korrel8rName, namespace, sharedKorrel8rInfo(*user.Info))
		if err != nil {
			return fmt.Errorf("cannot build Korrel8r configuration for UIPlugin %s: %w", user.Plugin.Name, err)
		}
		if !maps.Equal(expected.Data, other.Data) {
			return invalid("contributors disagree on the shared Korrel8r configuration")
		}
	}
	return nil
}
