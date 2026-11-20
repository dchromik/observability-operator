package uiplugin

import (
	"testing"

	"gotest.tools/v3/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestSharedOwnerRecomputation(t *testing.T) {
	signals := sharedTestSignals(t)
	for _, signal := range signals {
		signal.Plugin.UID = types.UID(signal.Plugin.Name + "-uid")
	}
	desired := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name:            sharedConfigMapName,
		OwnerReferences: []metav1.OwnerReference{{Name: "obsolete", UID: "obsolete-uid"}},
	}}
	original := desired.DeepCopy()
	withOwners, err := withSharedOwners(desired, signals)
	assert.NilError(t, err)
	refs := withOwners.GetOwnerReferences()
	assert.Equal(t, len(refs), 4)
	for i, name := range []string{"custom-monitoring", "distributed-tracing", "logging", "troubleshooting-panel"} {
		assert.Equal(t, refs[i].Name, name)
		assert.Equal(t, refs[i].UID, types.UID(name+"-uid"))
		assert.Equal(t, refs[i].APIVersion, "observability.openshift.io/v1alpha1")
		assert.Equal(t, refs[i].Kind, "UIPlugin")
		assert.Assert(t, refs[i].Controller == nil)
		assert.Assert(t, refs[i].BlockOwnerDeletion == nil)
	}
	assert.DeepEqual(t, desired, original)

	// Recreating one contributor and deleting two must replace, not append to,
	// references from the preceding desired state.
	signals[0].Plugin.UID = "recreated-monitoring-uid"
	updated, err := withSharedOwners(withOwners, signals[:2])
	assert.NilError(t, err)
	assert.Equal(t, len(updated.GetOwnerReferences()), 2)
	assert.Equal(t, updated.GetOwnerReferences()[0].UID, types.UID("recreated-monitoring-uid"))
	assert.Equal(t, len(withOwners.GetOwnerReferences()), 4)

	reversed, err := withSharedOwners(desired, []sharedSignal{signals[1], signals[0]})
	assert.NilError(t, err)
	assert.DeepEqual(t, reversed.GetOwnerReferences(), updated.GetOwnerReferences())
}

func TestSharedOwnersRejectUnsafeInput(t *testing.T) {
	for _, name := range []string{"no owners", "missing UID", "duplicate UID", "deleting owner", "invalid signal", "disabled only"} {
		t.Run(name, func(t *testing.T) {
			signals := sharedTestSignals(t)
			for _, signal := range signals {
				signal.Plugin.UID = types.UID(signal.Plugin.Name)
			}
			switch name {
			case "no owners":
				signals = nil
			case "missing UID":
				signals[0].Plugin.UID = ""
			case "duplicate UID":
				signals[1].Plugin.UID = signals[0].Plugin.UID
			case "deleting owner":
				now := metav1.Now()
				signals[0].Plugin.DeletionTimestamp = &now
			case "invalid signal":
				signals[0].Info = nil
			case "disabled only":
				signals = signals[:1]
				signals[0].Info.AreMonitoringFeatsDisabled = true
			}
			desired := &corev1.ConfigMap{}
			result, err := withSharedOwners(desired, signals)
			assert.Assert(t, err != nil)
			assert.Assert(t, result == nil)
			assert.Equal(t, len(desired.OwnerReferences), 0)
		})
	}
}
