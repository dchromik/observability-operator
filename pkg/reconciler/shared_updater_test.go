package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	osv1 "github.com/openshift/api/console/v1"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	kubescheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func sharedUpdaterOwners() []metav1.OwnerReference {
	return []metav1.OwnerReference{
		{APIVersion: "v1", Kind: "Namespace", Name: "first", UID: "first-uid"},
		{APIVersion: "v1", Kind: "Namespace", Name: "second", UID: "second-uid"},
	}
}

func sharedUpdaterResources() []client.Object {
	meta := metav1.ObjectMeta{Name: "frontend", Namespace: "operator"}
	clusterMeta := metav1.ObjectMeta{Name: "frontend"}
	return []client.Object{
		&appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "retained"}},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "retained"}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "frontend", Image: "image"}}}},
		}},
		&corev1.Service{ObjectMeta: meta, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "https", Port: 9443}}}},
		&corev1.ServiceAccount{ObjectMeta: meta},
		&corev1.ConfigMap{ObjectMeta: meta, Data: map[string]string{"config.yaml": "{}"}},
		&rbacv1.Role{ObjectMeta: meta, Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get"}}}},
		&rbacv1.RoleBinding{ObjectMeta: meta, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "view"}},
		&rbacv1.ClusterRole{ObjectMeta: clusterMeta, Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get"}}}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: clusterMeta, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "view"}},
		&osv1.ConsolePlugin{ObjectMeta: clusterMeta, Spec: osv1.ConsolePluginSpec{DisplayName: "shared"}},
	}
}

func TestSharedUpdaterResourceLifecycle(t *testing.T) {
	for _, resource := range sharedUpdaterResources() {
		for _, legacy := range []bool{false, true} {
			t.Run(fmt.Sprintf("%T/legacy=%t", resource, legacy), func(t *testing.T) {
				scheme, base := sharedUpdaterTestClient(t)
				desired := resource.DeepCopyObject().(client.Object)
				owners := sharedUpdaterOwners()
				if legacy {
					current := desired.DeepCopyObject().(client.Object)
					controller := owners[0]
					controller.Controller, controller.BlockOwnerDeletion = ptr.To(true), ptr.To(true)
					current.SetOwnerReferences([]metav1.OwnerReference{controller})
					current.SetLabels(map[string]string{"user": "preserved"})
					if service, ok := current.(*corev1.Service); ok {
						service.Spec.ClusterIP = "10.0.0.1"
					}
					require.NoError(t, base.Create(t.Context(), current, client.FieldOwner("legacy-manager")))
				}
				var uid types.UID
				for step := range 3 {
					if step == 1 {
						owners[1].UID = "recreated-second"
					}
					if step == 2 {
						owners = owners[1:]
					}
					desired.SetOwnerReferences(append([]metav1.OwnerReference(nil), owners...))
					original := desired.DeepCopyObject()
					r := NewSharedUpdater(desired, "monitoring", base)
					require.NoError(t, r.Reconcile(t.Context(), base, scheme))
					require.NoError(t, r.Reconcile(t.Context(), base, scheme))
					current := resource.DeepCopyObject().(client.Object)
					require.NoError(t, base.Get(t.Context(), client.ObjectKeyFromObject(desired), current))
					require.ElementsMatch(t, owners, current.GetOwnerReferences())
					require.Nil(t, metav1.GetControllerOf(current))
					require.Equal(t, "observability-operator", current.GetLabels()["app.kubernetes.io/managed-by"])
					require.Equal(t, "monitoring", current.GetLabels()["app.kubernetes.io/part-of"])
					if uid != "" {
						require.Equal(t, uid, current.GetUID())
					}
					uid = current.GetUID()
					require.NotEmpty(t, uid)
					if legacy {
						require.Equal(t, "preserved", current.GetLabels()["user"])
					}
					if deployment, ok := current.(*appsv1.Deployment); ok {
						require.Equal(t, desired.(*appsv1.Deployment).Spec.Selector, deployment.Spec.Selector)
					}
					if service, ok := current.(*corev1.Service); ok && legacy {
						require.Equal(t, "10.0.0.1", service.Spec.ClusterIP)
					}
					require.Equal(t, original, desired)
				}
			})
		}
	}
}

func TestSharedUpdaterRejectsOwnershipCollisions(t *testing.T) {
	for _, mutate := range []func(client.Object){
		func(o client.Object) { o.SetOwnerReferences(nil) },
		func(o client.Object) { o.GetOwnerReferences()[0].UID = "old-incarnation" },
		func(o client.Object) { o.GetOwnerReferences()[0].Name = "foreign" },
		func(o client.Object) { o.GetOwnerReferences()[0].Kind = "Secret" },
		func(o client.Object) { o.GetOwnerReferences()[0].APIVersion = "foreign/v1" },
		func(o client.Object) {
			ref := o.GetOwnerReferences()[0]
			ref.UID, ref.Controller = "foreign", ptr.To(true)
			o.SetOwnerReferences(append(o.GetOwnerReferences(), ref))
		},
	} {
		scheme, base := sharedUpdaterTestClient(t)
		desired := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "operator", OwnerReferences: sharedUpdaterOwners()[:1]}}
		current := desired.DeepCopy()
		current.Labels = map[string]string{"app.kubernetes.io/managed-by": "observability-operator"}
		mutate(current)
		require.NoError(t, base.Create(t.Context(), current))
		c := interceptor.NewClient(base, interceptor.Funcs{
			Apply: func(context.Context, client.WithWatch, runtime.ApplyConfiguration, ...client.ApplyOption) error {
				t.Fatal("must not apply a colliding resource")
				return nil
			},
			Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
				t.Fatal("must not patch a colliding resource")
				return nil
			},
		})
		err := NewSharedUpdater(desired, "monitoring", base).Reconcile(t.Context(), c, scheme)
		require.ErrorContains(t, err, "ownership conflict")
	}
}

func TestSharedUpdaterWriteGuards(t *testing.T) {
	for _, operation := range []string{"create race", "create admission", "patch ownership", "patch replacement", "patch admission", "apply ownership", "apply replacement", "apply deletion"} {
		t.Run(operation, func(t *testing.T) {
			scheme, base := sharedUpdaterTestClient(t)
			desired := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "operator", OwnerReferences: sharedUpdaterOwners()}, Data: map[string]string{"config": "new"}}
			if !strings.HasPrefix(operation, "create") {
				current := desired.DeepCopy()
				current.Data = map[string]string{"sentinel": "retained"}
				require.NoError(t, base.Create(t.Context(), current))
			}
			if strings.HasPrefix(operation, "patch") {
				desired.OwnerReferences = desired.OwnerReferences[1:]
			}
			c := interceptor.NewClient(base, interceptor.Funcs{
				Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
					t.Fatal("shared updater must read via the uncached reader")
					return nil
				},
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if operation == "create race" {
						foreign := desired.DeepCopy()
						foreign.OwnerReferences = nil
						require.NoError(t, c.Create(ctx, foreign))
					} else {
						obj.SetOwnerReferences(nil)
					}
					return c.Create(ctx, obj, opts...)
				},
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if operation == "patch admission" {
						require.NoError(t, c.Patch(ctx, obj, patch, opts...))
						obj.SetOwnerReferences(nil)
						return c.Update(ctx, obj)
					}
					mutateSharedUpdaterResource(t, c, operation)
					return c.Patch(ctx, obj, patch, opts...)
				},
				Apply: func(ctx context.Context, c client.WithWatch, config runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
					require.True(t, strings.HasPrefix(operation, "apply"), "must stop before applying: %s", operation)
					mutateSharedUpdaterResource(t, c, operation)
					return c.Apply(ctx, config, opts...)
				},
			})
			err := NewSharedUpdater(desired, "monitoring", base).Reconcile(t.Context(), c, scheme)
			require.Error(t, err)
			current := &corev1.ConfigMap{}
			getErr := base.Get(t.Context(), client.ObjectKeyFromObject(desired), current)
			if operation == "apply deletion" {
				require.True(t, apierrors.IsNotFound(getErr), "%v", getErr)
				return
			}
			require.NoError(t, getErr)
			if strings.Contains(operation, "admission") || operation == "create race" {
				require.Empty(t, current.OwnerReferences)
				return
			}
			require.True(t, apierrors.IsConflict(err), "%v", err)
			require.Equal(t, "retained", current.Data["sentinel"])
		})
	}
}

func mutateSharedUpdaterResource(t *testing.T, c client.WithWatch, operation string) {
	t.Helper()
	current := &corev1.ConfigMap{}
	require.NoError(t, c.Get(t.Context(), client.ObjectKey{Name: "frontend", Namespace: "operator"}, current))
	if strings.Contains(operation, "ownership") {
		current.OwnerReferences[0].UID = "foreign"
		require.NoError(t, c.Update(t.Context(), current))
		return
	}
	require.NoError(t, c.Delete(t.Context(), current))
	if strings.Contains(operation, "replacement") {
		current.UID, current.ResourceVersion = "replacement", ""
		require.NoError(t, c.Create(t.Context(), current))
	}
}

func sharedUpdaterTestClient(t *testing.T) (*runtime.Scheme, client.WithWatch) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, kubescheme.AddToScheme(scheme))
	require.NoError(t, osv1.AddToScheme(scheme))
	creates := 0
	c := fake.NewClientBuilder().WithScheme(scheme).WithGlobalResourceVersionCounter().WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, object client.Object, opts ...client.CreateOption) error {
			if object.GetUID() == "" {
				creates++
				object.SetUID(types.UID(fmt.Sprintf("created-%d", creates)))
			}
			return c.Create(ctx, object, opts...)
		},
		Apply: func(ctx context.Context, c client.WithWatch, config runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			// The fake client zeroes custom wrappers before decoding the SSA
			// response. Its built-in unstructured wrapper has special handling.
			raw, err := json.Marshal(config)
			if err != nil {
				return err
			}
			object := &unstructured.Unstructured{}
			if err := json.Unmarshal(raw, object); err != nil {
				return err
			}
			return c.Apply(ctx, client.ApplyConfigurationFromUnstructured(object), opts...)
		},
	}).Build()
	return scheme, c
}

func TestSharedUpdaterAPIErrors(t *testing.T) {
	for _, operation := range []string{"get", "create", "patch", "apply"} {
		t.Run(operation, func(t *testing.T) {
			scheme, base := sharedUpdaterTestClient(t)
			desired := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "operator", OwnerReferences: sharedUpdaterOwners()}}
			if operation != "create" {
				require.NoError(t, base.Create(t.Context(), desired.DeepCopy()))
			}
			if operation == "patch" {
				desired.OwnerReferences = desired.OwnerReferences[1:]
			}
			failure := apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, desired.Name, errors.New("denied"))
			funcs := interceptor.Funcs{}
			switch operation {
			case "get":
				funcs.Get = func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
					return failure
				}
			case "create":
				funcs.Create = func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error { return failure }
			case "patch":
				funcs.Patch = func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
					return failure
				}
			case "apply":
				funcs.Apply = func(context.Context, client.WithWatch, runtime.ApplyConfiguration, ...client.ApplyOption) error {
					return failure
				}
			}
			c := interceptor.NewClient(base, funcs)
			err := NewSharedUpdater(desired, "monitoring", c).Reconcile(t.Context(), c, scheme)
			require.ErrorIs(t, err, failure)
			require.True(t, apierrors.IsForbidden(err))
		})
	}
}

func TestSharedUpdaterInvalidDesiredOwners(t *testing.T) {
	scheme, c := sharedUpdaterTestClient(t)
	desired := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "operator"}}
	err := NewSharedUpdater(desired, "monitoring", c).Reconcile(t.Context(), c, scheme)
	require.Error(t, err)
	require.True(t, apierrors.IsNotFound(c.Get(t.Context(), client.ObjectKeyFromObject(desired), &corev1.ConfigMap{})))
}
