package uiplugin

import (
	"testing"

	"gotest.tools/v3/assert"

	uiv1alpha1 "github.com/rhobs/observability-operator/pkg/apis/uiplugin/v1alpha1"
)

func TestSharedDeploymentMatrixGating(t *testing.T) {
	for _, version := range []string{"4.22.0-0.nightly-2026-01-01", "4.22.0", "4.24.0"} {
		for _, pluginType := range []uiv1alpha1.UIPluginType{
			uiv1alpha1.TypeMonitoring, uiv1alpha1.TypeLogging,
			uiv1alpha1.TypeDistributedTracing, uiv1alpha1.TypeTroubleshootingPanel,
		} {
			t.Run(version+"/"+string(pluginType), func(t *testing.T) {
				entry, err := lookupImageAndFeatures(pluginType, version)
				assert.NilError(t, err)
				// First controller integration migrates Monitoring only; the other
				// signals remain on their legacy paths until cutover is supported.
				assert.Equal(t, entry.SharedDeployment, pluginType == uiv1alpha1.TypeMonitoring)
				if entry.SharedDeployment {
					assert.Equal(t, entry.ImageKey, "ui-monitoring")
				}
			})
		}
	}
	_, err := lookupImageAndFeatures(uiv1alpha1.TypeMonitoring, "4.21.0")
	assert.Assert(t, err != nil)
}

func TestSharedDeploymentMatrixUsesMergedImage(t *testing.T) {
	for _, entry := range compatibilityMatrix {
		if entry.SharedDeployment {
			assert.Equal(t, entry.ImageKey, "ui-monitoring")
		}
	}
}
