package uiplugin

import (
	"testing"

	"gotest.tools/v3/assert"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
)

func korrel8rTestSignals(t *testing.T) (sharedSignal, sharedSignal) {
	t.Helper()
	signals := sharedTestSignals(t)
	logging, troubleshooting := signals[1], signals[3]
	logging.Plugin.UID, troubleshooting.Plugin.UID = "logging-uid", "troubleshooting-uid"
	logging.Info.Korrel8rImage = "korrel8r-image"
	troubleshooting.Info.Korrel8rImage = "korrel8r-image"
	return logging, troubleshooting
}

func applyKorrel8r(t *testing.T, rm resourceManager, signals []sharedSignal, legacy ...*uiv1alpha1.UIPlugin) error {
	t.Helper()
	return rm.applySharedKorrel8r(t.Context(), &sharedPlan{Signals: signals, Legacy: legacy})
}

func getKorrel8rDeployment(t *testing.T, rm resourceManager) *appsv1.Deployment {
	t.Helper()
	deployment := &appsv1.Deployment{}
	assert.NilError(t, rm.apiReader.Get(t.Context(), client.ObjectKey{Namespace: "operator", Name: korrel8rName}, deployment))
	return deployment
}

func TestSharedKorrel8rIsOwnedByEveryUser(t *testing.T) {
	logging, troubleshooting := korrel8rTestSignals(t)
	rm := sharedReconcileTestManager(t)
	assert.NilError(t, applyKorrel8r(t, rm, []sharedSignal{troubleshooting, logging}))

	deployment := getKorrel8rDeployment(t, rm)
	// One workload, so it cannot run as a per-CR account that a deletion removes.
	assert.Equal(t, deployment.Spec.Template.Spec.ServiceAccountName, sharedServiceAccountName)
	assert.Equal(t, len(deployment.OwnerReferences), 2)
	for _, owner := range deployment.OwnerReferences {
		assert.Assert(t, owner.Controller == nil, "owner %s must not control the shared workload", owner.Name)
	}
	policy := &networkingv1.NetworkPolicy{}
	assert.NilError(t, rm.apiReader.Get(t.Context(), client.ObjectKey{Namespace: "operator", Name: korrel8rName + networkPolicyNameSuffix}, policy))
	assert.Equal(t, len(policy.OwnerReferences), 2)
	config := &corev1.ConfigMap{}
	assert.NilError(t, rm.apiReader.Get(t.Context(), client.ObjectKey{Namespace: "operator", Name: korrel8rName}, config))
	assert.Assert(t, config.Data[Korrel8rConfigFileName] != "")
}

func TestSharedKorrel8rSurvivesARemovedUser(t *testing.T) {
	logging, troubleshooting := korrel8rTestSignals(t)
	rm := sharedReconcileTestManager(t, troubleshooting.Plugin, logging.Plugin)
	assert.NilError(t, applyKorrel8r(t, rm, []sharedSignal{troubleshooting, logging}))
	assert.NilError(t, rm.k8sClient.Delete(t.Context(), logging.Plugin))
	// A Logging-only plan re-renders nothing, so the deleted owner must be gone.
	assert.NilError(t, applyKorrel8r(t, rm, []sharedSignal{troubleshooting}))
	deployment := getKorrel8rDeployment(t, rm)
	assert.Equal(t, len(deployment.OwnerReferences), 1)
	assert.Equal(t, deployment.OwnerReferences[0].UID, troubleshooting.Plugin.UID)
}

func TestSharedKorrel8rRequiresATroubleshootingPanelContributor(t *testing.T) {
	logging, troubleshooting := korrel8rTestSignals(t)
	for _, tc := range []struct {
		name    string
		signals []sharedSignal
		legacy  []*uiv1alpha1.UIPlugin
	}{
		{name: "logging only", signals: []sharedSignal{logging}},
		{name: "legacy troubleshooting panel", signals: []sharedSignal{troubleshooting, logging}, legacy: []*uiv1alpha1.UIPlugin{troubleshooting.Plugin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rm := sharedReconcileTestManager(t)
			assert.NilError(t, applyKorrel8r(t, rm, tc.signals, tc.legacy...))
			err := rm.apiReader.Get(t.Context(), client.ObjectKey{Namespace: "operator", Name: korrel8rName}, &appsv1.Deployment{})
			assert.Assert(t, err != nil, "the shared path must not create a Korrel8r it cannot configure")
		})
	}
}

func TestSharedKorrel8rRejectsDisagreeingConfiguration(t *testing.T) {
	logging, troubleshooting := korrel8rTestSignals(t)
	// Discovery feeds the Cortext configuration, so users can disagree.
	troubleshooting.Info.LokiServiceNames = map[string]string{OpenshiftLoggingNs: "custom-gateway-http"}
	rm := sharedReconcileTestManager(t)
	err := applyKorrel8r(t, rm, []sharedSignal{troubleshooting, logging})
	assert.ErrorContains(t, err, "disagree on the shared Korrel8r configuration")
}

func TestLegacyTroubleshootingPanelStillControlsItsOwnKorrel8r(t *testing.T) {
	_, troubleshooting := korrel8rTestSignals(t)
	rm := sharedReconcileTestManager(t)
	components := pluginBackendReconcilers(troubleshooting.Plugin, *troubleshooting.Info, rm.logger, rm.apiReader)
	assert.NilError(t, rm.applyComponents(t.Context(), components))
	deployment := getKorrel8rDeployment(t, rm)
	assert.Equal(t, deployment.Spec.Template.Spec.ServiceAccountName, troubleshooting.Info.Name+serviceAccountSuffix)
	controller := metav1.GetControllerOf(deployment)
	assert.Assert(t, controller != nil)
	assert.Equal(t, controller.UID, troubleshooting.Plugin.UID)
}

func TestLiveSharedTroubleshootingPanelReconcilesOneKorrel8r(t *testing.T) {
	enableSharedSignalForTest(t, uiv1alpha1.TypeTroubleshootingPanel)
	monitoring := reconcileTestMonitoring("monitoring")
	troubleshooting := cleanupTestSignalPlugin("troubleshooting-panel", uiv1alpha1.TypeTroubleshootingPanel)
	rm := sharedReconcileTestManager(t, monitoring, troubleshooting)
	rm.pluginConf.Images["ui-troubleshooting-panel"] = "troubleshooting-image"
	rm.pluginConf.Images["korrel8r"] = "korrel8r-image"
	plan, err := rm.planSharedReconciliation(t.Context())
	assert.NilError(t, err)
	assert.Assert(t, plan.State != nil)
	_, err = rm.reconcileSharedPlan(t.Context(), plan)
	assert.NilError(t, err)

	deployment := getKorrel8rDeployment(t, rm)
	assert.Equal(t, deployment.Spec.Template.Spec.ServiceAccountName, sharedServiceAccountName)
	assert.Assert(t, metav1.GetControllerOf(deployment) == nil)
	assert.Equal(t, len(deployment.OwnerReferences), 1)
	assert.Equal(t, deployment.OwnerReferences[0].UID, troubleshooting.UID)
}
