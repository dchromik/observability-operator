package uiplugin

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
)

// Fixed names of the shared frontend. The controller reuses them when it takes over
// the shared resources and cleans up the per-CR ones, so they are runtime contract.
const (
	sharedPluginName         = "monitoring"
	sharedServiceAccountName = sharedPluginName + serviceAccountSuffix
	sharedConfigMapName      = sharedPluginName + "-config"
	sharedBackendAlias       = "backend"
	sharedLoggingAlias       = "loki"
	sharedPluginConfigFlag   = "-plugin-config-path="
	sharedPluginConfigArg    = sharedPluginConfigFlag + "/etc/plugin/config/config.yaml"
)

// sharedConfigSections omits monitoring on purpose: its settings are dynamic flags
// and proxies, not a serialized section.
var sharedConfigSections = map[uiv1alpha1.UIPluginType]string{
	uiv1alpha1.TypeLogging:              "logging",
	uiv1alpha1.TypeDistributedTracing:   "distributedTracing",
	uiv1alpha1.TypeTroubleshootingPanel: "troubleshootingPanel",
}

// sharedSignalFeatures maps a signal to the flag that enables it; the flag names are
// part of the merged plugin's runtime contract.
var sharedSignalFeatures = map[uiv1alpha1.UIPluginType]string{
	uiv1alpha1.TypeLogging:              "logging",
	uiv1alpha1.TypeDistributedTracing:   "tracing",
	uiv1alpha1.TypeTroubleshootingPanel: "troubleshooting",
}

// Cluster discovery and compatibility gating are resolved before a signal reaches the
// renderer, which keeps aggregation free of clients and image lookups.
type sharedSignal struct {
	Plugin *uiv1alpha1.UIPlugin
	Info   *UIPluginInfo
}

type sharedState struct {
	Info      UIPluginInfo
	Placement *uiv1alpha1.DeploymentConfig
	RBAC      []client.Object
}

// invalidContribution never reaches the cluster on its own: the caller keeps the last
// known good shared resources and reports the error on the owning CR.
type invalidContribution struct {
	message string
	cause   error
}

func (e invalidContribution) Error() string {
	return e.message
}

func (e invalidContribution) Unwrap() error {
	return e.cause
}

func invalid(format string, args ...any) error {
	return invalidContribution{message: fmt.Sprintf(format, args...)}
}

// invalidCause appends the cause to the message, which is all that survives into the
// CR's status condition.
func invalidCause(cause error, format string, args ...any) error {
	return invalidContribution{
		message: fmt.Sprintf(format, args...) + ": " + cause.Error(),
		cause:   cause,
	}
}

// renderSharedState renders the shared frontend from the contributing CRs. Per-signal
// backends (korrel8r, Perses, the health analyzer) and logging tenant permissions
// remain the caller's responsibility.
//
// The result is one of:
//   - (nil, nil): there are no effective contributors, so nothing shared is desired.
//   - (state, nil): apply the state.
//   - (state, placementConflict...): apply everything but the placement; the caller
//     keeps the live Deployment and reports the conflicts on their contributors.
//   - (nil, invalidContribution...): the contributions cannot be merged. The caller
//     must keep the last known good shared resources, never withdraw them: a nil
//     state with errors is not the same as "nothing desired".
func renderSharedState(signals []sharedSignal, namespace, image string) (*sharedState, []error) {
	contributors, errs := validateSharedSignals(signals)
	if len(errs) > 0 || len(contributors) == 0 {
		return nil, errs
	}
	info, errs := renderSharedInfo(contributors, namespace, image)
	if len(errs) > 0 {
		return nil, errs
	}
	rbac, errs := mergeSharedRBAC(contributors, namespace)
	if len(errs) > 0 {
		return nil, errs
	}

	placement, conflicts := mergeSharedPlacement(contributorPlugins(contributors))
	state := &sharedState{Info: *info, Placement: placement, RBAC: rbac}
	for _, conflict := range conflicts {
		errs = append(errs, conflict)
	}
	return state, errs
}

// renderSharedInfo builds the shared frontend: base flags plus the merged contributor
// arguments, the merged config.yaml, and the merged proxies.
func renderSharedInfo(contributors []sharedSignal, namespace, image string) (*UIPluginInfo, []error) {
	info := getBasePluginInfo(namespace, sharedPluginName, image)
	info.TLSMinVersion = contributors[0].Info.TLSMinVersion
	info.TLSCiphers = append([]string(nil), contributors[0].Info.TLSCiphers...)
	info.ExtraArgs = append(info.ExtraArgs, sharedPluginConfigArg)

	args, features, errs := mergeSharedArgs(contributors)
	if len(errs) > 0 {
		return nil, errs
	}
	info.ExtraArgs = append(info.ExtraArgs, args...)
	if flags := slices.Sorted(maps.Keys(features)); len(flags) > 0 {
		addFeatureFlags(info, flags)
	}

	config, errs := mergeSharedConfig(contributors)
	if len(errs) > 0 {
		return nil, errs
	}
	configMap, err := sharedPluginConfigMap(config, namespace)
	if err != nil {
		return nil, []error{invalidCause(err, "serialize shared plugin configuration")}
	}
	info.ConfigMap = configMap

	// getBasePluginInfo contributes exactly one proxy: the shared backend.
	proxies, errs := mergeSharedProxies(info.Proxies[0], contributors, namespace)
	if len(errs) > 0 {
		return nil, errs
	}
	info.Proxies = proxies
	return info, nil
}

func sharedPluginConfigMap(config map[string]any, namespace string) (*corev1.ConfigMap, error) {
	data, err := yaml.Marshal(config)
	if err != nil {
		return nil, err
	}
	return &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: corev1.SchemeGroupVersion.String(), Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: sharedConfigMapName, Namespace: namespace, Labels: componentLabels(sharedPluginName)},
		Data:       map[string]string{"config.yaml": string(data)},
	}, nil
}

func contributorPlugins(contributors []sharedSignal) []*uiv1alpha1.UIPlugin {
	plugins := make([]*uiv1alpha1.UIPlugin, 0, len(contributors))
	for _, contributor := range contributors {
		plugins = append(plugins, contributor.Plugin)
	}
	return plugins
}

// validateSharedSignals keeps the contributions that have something to contribute,
// sorted by CR name so that every later step is independent of the input order.
func validateSharedSignals(signals []sharedSignal) ([]sharedSignal, []error) {
	contributors, err := uniqueContributors(signals)
	if err != nil {
		return nil, []error{err}
	}
	slices.SortFunc(contributors, func(a, b sharedSignal) int { return cmp.Compare(a.Plugin.Name, b.Plugin.Name) })
	if err := agreeOnSharedTLS(contributors); err != nil {
		return nil, []error{err}
	}
	return contributors, nil
}

// uniqueContributors rejects signals that cannot be merged together, and drops the ones
// whose own features are all disabled: they would render a contributor without features.
func uniqueContributors(signals []sharedSignal) ([]sharedSignal, error) {
	seen := map[uiv1alpha1.UIPluginType]bool{}
	contributors := make([]sharedSignal, 0, len(signals))
	for _, signal := range signals {
		if signal.Plugin == nil || signal.Info == nil {
			return nil, invalid("shared signal requires a UIPlugin and resolved plugin info")
		}
		if seen[signal.Plugin.Spec.Type] {
			return nil, invalid("multiple contributors for shared signal %s", signal.Plugin.Spec.Type)
		}
		seen[signal.Plugin.Spec.Type] = true
		if !sharedSignalSupported(signal.Plugin.Spec.Type) {
			return nil, invalid("unsupported shared signal %s", signal.Plugin.Spec.Type)
		}
		if !signal.Info.AreMonitoringFeatsDisabled {
			contributors = append(contributors, signal)
		}
	}
	return contributors, nil
}

func sharedSignalSupported(signalType uiv1alpha1.UIPluginType) bool {
	switch signalType {
	case uiv1alpha1.TypeLogging, uiv1alpha1.TypeDistributedTracing, uiv1alpha1.TypeTroubleshootingPanel, uiv1alpha1.TypeMonitoring:
		return true
	}
	return false
}

// agreeOnSharedTLS rejects contributors whose TLS settings differ: they all come from
// the operator's single TLS profile, so a disagreement means the resolved infos were
// not produced by one configuration.
func agreeOnSharedTLS(contributors []sharedSignal) error {
	for _, signal := range contributors {
		if !sameSharedTLS(contributors[0].Info, signal.Info) {
			return invalid("UIPlugin %s has inconsistent shared TLS settings", signal.Plugin.Name)
		}
	}
	return nil
}

// sameSharedTLS compares TLS settings regardless of cipher order.
func sameSharedTLS(a, b *UIPluginInfo) bool {
	if a.TLSMinVersion != b.TLSMinVersion {
		return false
	}
	aCiphers := append([]string(nil), a.TLSCiphers...)
	bCiphers := append([]string(nil), b.TLSCiphers...)
	slices.Sort(aCiphers)
	slices.Sort(bCiphers)
	return slices.Equal(aCiphers, bCiphers)
}

// mergeSharedArgs unions the backend arguments of the contributors. Path flags are
// emitted once for the shared deployment, and anything unrecognized is rejected
// instead of being silently dropped.
func mergeSharedArgs(signals []sharedSignal) ([]string, map[string]bool, []error) {
	var args []string
	features := map[string]bool{}
	for _, signal := range signals {
		signalArgs, signalFeatures, err := sharedSignalArgs(signal)
		if err != nil {
			return nil, nil, []error{err}
		}
		args = append(args, signalArgs...)
		maps.Copy(features, signalFeatures)
	}
	return args, features, nil
}

// sharedSignalArgs splits one contributor's arguments into backend flags and the
// feature flags it needs.
func sharedSignalArgs(signal sharedSignal) ([]string, map[string]bool, error) {
	var args []string
	features := map[string]bool{}
	if feature, ok := sharedSignalFeatures[signal.Plugin.Spec.Type]; ok {
		features[feature] = true
	}
	for _, arg := range signal.Info.ExtraArgs {
		switch {
		case strings.HasPrefix(arg, "-features="):
			addFeatures(features, strings.TrimPrefix(arg, "-features="))
		case strings.HasPrefix(arg, "-alertmanager="), strings.HasPrefix(arg, "-thanos-querier="):
			args = append(args, arg)
		case strings.HasPrefix(arg, "-config-path="), strings.HasPrefix(arg, "-static-path="), strings.HasPrefix(arg, sharedPluginConfigFlag):
			// Shared path flags are set once by the caller.
		default:
			return nil, nil, invalid("UIPlugin %s has unsupported shared argument %q", signal.Plugin.Name, arg)
		}
	}
	return args, features, nil
}

func addFeatures(features map[string]bool, list string) {
	for _, feature := range strings.Split(list, ",") {
		if feature != "" {
			features[feature] = true
		}
	}
}

func mergeSharedConfig(signals []sharedSignal) (map[string]any, []error) {
	config := map[string]any{}
	for _, signal := range signals {
		section, ok := sharedConfigSections[signal.Plugin.Spec.Type]
		if !ok {
			continue
		}
		values, err := signalConfig(signal)
		if err != nil {
			return nil, []error{err}
		}
		config[section] = values
	}
	return config, nil
}

// signalConfig decodes a contributor's config.yaml, empty when it brings none.
func signalConfig(signal sharedSignal) (map[string]any, error) {
	values := map[string]any{}
	configMap := signal.Info.ConfigMap
	if configMap == nil {
		return values, nil
	}
	if err := yaml.Unmarshal([]byte(configMap.Data["config.yaml"]), &values); err != nil {
		return nil, invalidCause(err, "UIPlugin %s configuration", signal.Plugin.Name)
	}
	return values, nil
}

// mergeSharedProxies keeps every alias on one service; the shared frontend always
// serves the backend alias.
func mergeSharedProxies(backend PluginProxy, signals []sharedSignal, namespace string) ([]PluginProxy, []error) {
	proxies := map[string]PluginProxy{backend.Alias: backend}
	for _, signal := range signals {
		for _, proxy := range signal.Info.Proxies {
			proxy = retargetSharedProxy(proxy, signal, namespace, backend)
			if existing, ok := proxies[proxy.Alias]; ok && existing != proxy {
				return nil, []error{invalid("UIPlugin %s has conflicting proxy alias %q", signal.Plugin.Name, proxy.Alias)}
			}
			proxies[proxy.Alias] = proxy
		}
	}
	merged := make([]PluginProxy, 0, len(proxies))
	for _, alias := range slices.Sorted(maps.Keys(proxies)) {
		merged = append(merged, proxies[alias])
	}
	return merged, nil
}

// retargetSharedProxy points the proxies a contributor serves itself at the shared
// deployment. Logging's backend is its Loki gateway, so it keeps its target under the
// Loki alias; other proxies keep theirs unless they point at the CR's own service.
func retargetSharedProxy(proxy PluginProxy, signal sharedSignal, namespace string, backend PluginProxy) PluginProxy {
	switch proxy.Alias {
	case sharedBackendAlias:
		if signal.Plugin.Spec.Type == uiv1alpha1.TypeLogging {
			proxy.Alias = sharedLoggingAlias
			return proxy
		}
		return backend
	case alertmanagerProxyAlias, thanosProxyAlias:
		if proxy.ServiceNamespace == namespace && proxy.ServiceName == signal.Info.Name {
			proxy.ServiceName = backend.ServiceName
		}
	}
	return proxy
}

type rbacObjectKey struct {
	kind      string
	namespace string
	name      string
}

func (k rbacObjectKey) compare(other rbacObjectKey) int {
	return cmp.Or(
		cmp.Compare(k.kind, other.kind),
		cmp.Compare(k.namespace, other.namespace),
		cmp.Compare(k.name, other.name),
	)
}

// mergeSharedRBAC treats disagreeing desired objects as a conflict rather than a silent
// winner, and rebinds every subject to the shared frontend service account.
func mergeSharedRBAC(signals []sharedSignal, namespace string) ([]client.Object, []error) {
	objects := map[rbacObjectKey]client.Object{}
	for _, signal := range signals {
		for _, object := range contributorRBACObjects(signal) {
			key, desired, err := rebindSharedRBAC(object, signal, namespace)
			if err != nil {
				return nil, []error{err}
			}
			if existing, ok := objects[key]; ok && !equality.Semantic.DeepEqual(existing, desired) {
				return nil, []error{invalid("conflicting shared RBAC object %s %s/%s", key.kind, key.namespace, key.name)}
			}
			objects[key] = desired
		}
	}
	merged := make([]client.Object, 0, len(objects))
	for _, key := range slices.SortedFunc(maps.Keys(objects), rbacObjectKey.compare) {
		merged = append(merged, objects[key])
	}
	return merged, nil
}

func contributorRBACObjects(signal sharedSignal) []client.Object {
	info := signal.Info
	objects := make([]client.Object, 0, 2+len(info.ClusterRoles)+len(info.ClusterRoleBindings))
	if info.Role != nil {
		objects = append(objects, info.Role)
	}
	if info.RoleBinding != nil {
		objects = append(objects, info.RoleBinding)
	}
	for _, role := range info.ClusterRoles {
		// Tenant roles are independent of the shared frontend service account.
		if role != nil && signal.Plugin.Spec.Type != uiv1alpha1.TypeLogging {
			objects = append(objects, role)
		}
	}
	for _, binding := range info.ClusterRoleBindings {
		if binding != nil {
			objects = append(objects, binding)
		}
	}
	return objects
}

// rebindSharedRBAC deep copies one contributor's RBAC object and binds its service
// account subjects to the shared frontend.
func rebindSharedRBAC(object client.Object, signal sharedSignal, namespace string) (rbacObjectKey, client.Object, error) {
	desired := object.DeepCopyObject().(client.Object)
	kind, subjects, ok := rbacIdentity(desired)
	if !ok {
		return rbacObjectKey{}, nil, invalid("UIPlugin %s contributes unsupported shared RBAC object %T", signal.Plugin.Name, desired)
	}
	for i := range subjects {
		if subjects[i].Kind == "ServiceAccount" &&
			subjects[i].Namespace == namespace &&
			subjects[i].Name == signal.Info.Name+serviceAccountSuffix {
			subjects[i].Name = sharedServiceAccountName
		}
	}
	return rbacObjectKey{kind: kind, namespace: desired.GetNamespace(), name: desired.GetName()}, desired, nil
}

// rbacIdentity classifies a copied RBAC object, clearing the namespace of the cluster
// scoped kinds, and returns the subjects bound to the contributor's service account.
func rbacIdentity(object client.Object) (string, []rbacv1.Subject, bool) {
	switch typed := object.(type) {
	case *rbacv1.ClusterRole:
		typed.Namespace = ""
		return "ClusterRole", nil, true
	case *rbacv1.ClusterRoleBinding:
		typed.Namespace = ""
		return "ClusterRoleBinding", typed.Subjects, true
	case *rbacv1.Role:
		return "Role", nil, true
	case *rbacv1.RoleBinding:
		return "RoleBinding", typed.Subjects, true
	}
	return "", nil, false
}
