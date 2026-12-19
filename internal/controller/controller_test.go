package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
	"github.com/Aleem8088/preview-env-operator/internal/resources"
)

const timeout = 20 * time.Second

func eventually(t *testing.T, what string, f func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := f()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not true within %s: %v", what, timeout, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func newPE(name string) *previewv1alpha1.PreviewEnvironment {
	return &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			Team: "payments",
			Git: previewv1alpha1.GitSource{
				Repository:  "acme/checkout",
				Ref:         "feature/x",
				SHA:         "abcdef1",
				PullRequest: 7,
			},
			Image: "ghcr.io/acme/checkout:pr-7",
			TTL:   &metav1.Duration{Duration: time.Hour},
		},
	}
}

func getPE(name string) (*previewv1alpha1.PreviewEnvironment, error) {
	pe := &previewv1alpha1.PreviewEnvironment{}
	err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, pe)
	return pe, err
}

func nsKey(pe string, name string) types.NamespacedName {
	return types.NamespacedName{Namespace: "preview-" + pe, Name: name}
}

// markRolledOut plays the Deployment controller: it reports every replica
// as updated and available for the current generation.
func markRolledOut(t *testing.T, peName string) {
	t.Helper()
	eventually(t, "deployment status update", func() error {
		dep := &appsv1.Deployment{}
		if err := k8sClient.Get(context.Background(), nsKey(peName, resources.AppName), dep); err != nil {
			return err
		}
		n := ptr.Deref(dep.Spec.Replicas, 1)
		dep.Status = appsv1.DeploymentStatus{
			ObservedGeneration: dep.Generation,
			Replicas:           n,
			UpdatedReplicas:    n,
			ReadyReplicas:      n,
			AvailableReplicas:  n,
		}
		return k8sClient.Status().Update(context.Background(), dep)
	})
}

// finalizeNamespace plays the namespace lifecycle controller, which envtest
// does not run: it clears spec.finalizers so the namespace can go away.
func finalizeNamespace(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	eventually(t, "namespace "+name+" finalized and gone", func() error {
		ns, err := clientset.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if ns.DeletionTimestamp == nil {
			return fmt.Errorf("namespace not being deleted yet")
		}
		ns.Spec.Finalizers = nil
		if _, err := clientset.CoreV1().Namespaces().Finalize(ctx, ns, metav1.UpdateOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		if err := clientset.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return fmt.Errorf("namespace still present, retrying")
	})
}

// deleteAndWait removes a PreviewEnvironment and drives its cleanup to the
// end, so tests do not leak objects into each other.
func deleteAndWait(t *testing.T, name string) {
	t.Helper()
	pe, err := getPE(name)
	if apierrors.IsNotFound(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Delete(context.Background(), pe); err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	if _, err := clientset.CoreV1().Namespaces().Get(context.Background(), "preview-"+name, metav1.GetOptions{}); err == nil {
		finalizeNamespace(t, "preview-"+name)
	}
	eventually(t, "PreviewEnvironment "+name+" gone", func() error {
		if _, err := getPE(name); !apierrors.IsNotFound(err) {
			return fmt.Errorf("still present (err=%w)", err)
		}
		return nil
	})
}

func readyCondition(pe *previewv1alpha1.PreviewEnvironment) *metav1.Condition {
	return meta.FindStatusCondition(pe.Status.Conditions, previewv1alpha1.ConditionReady)
}

func hasEvent(name, reason string) error {
	var list eventsv1.EventList
	if err := k8sClient.List(context.Background(), &list); err != nil {
		return err
	}
	for i := range list.Items {
		if e := &list.Items[i]; e.Regarding.Name == name && e.Reason == reason {
			return nil
		}
	}
	return fmt.Errorf("no %s event for %s among %d events", reason, name, len(list.Items))
}

func TestProvisionCreatesEverything(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	name := "provision"

	if err := k8sClient.Create(ctx, newPE(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteAndWait(t, name) })

	var pe *previewv1alpha1.PreviewEnvironment
	eventually(t, "status populated", func() error {
		var err error
		pe, err = getPE(name)
		if err != nil {
			return err
		}
		if pe.Status.Phase != previewv1alpha1.PhaseProvisioning {
			return fmt.Errorf("phase %q", pe.Status.Phase)
		}
		return nil
	})

	if !strings.Contains(strings.Join(pe.Finalizers, ","), Finalizer) {
		t.Errorf("finalizer missing: %v", pe.Finalizers)
	}
	if pe.Status.Namespace != "preview-provision" {
		t.Errorf("status.namespace %q", pe.Status.Namespace)
	}
	wantExpiry := pe.CreationTimestamp.Add(time.Hour)
	if pe.Status.ExpiresAt == nil || !pe.Status.ExpiresAt.Time.Equal(wantExpiry) {
		t.Errorf("status.expiresAt %v, want %v", pe.Status.ExpiresAt, wantExpiry)
	}
	if c := readyCondition(pe); c == nil || c.Status != metav1.ConditionFalse || c.Reason != previewv1alpha1.ReasonWaitingForRollout {
		t.Errorf("ready condition %+v", c)
	}
	if pe.Status.URL != "" {
		t.Errorf("url must stay empty until ready, got %q", pe.Status.URL)
	}

	ns := &corev1.Namespace{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: "preview-provision"}, ns); err != nil {
		t.Fatal(err)
	}
	if !metav1.IsControlledBy(ns, pe) {
		t.Error("namespace is not controlled by the PreviewEnvironment")
	}
	if ns.Labels["pod-security.kubernetes.io/enforce"] != "restricted" {
		t.Error("namespace not labelled for restricted pod security")
	}
	if ns.Annotations[resources.TeamAnnotation] != "payments" {
		t.Errorf("team annotation %q", ns.Annotations[resources.TeamAnnotation])
	}

	objects := map[string]client.Object{
		resources.QuotaName:              &corev1.ResourceQuota{},
		resources.LimitRangeName:         &corev1.LimitRange{},
		resources.DefaultDenyPolicyName:  &networkingv1.NetworkPolicy{},
		resources.AllowIngressPolicyName: &networkingv1.NetworkPolicy{},
		resources.AllowSameNSPolicyName:  &networkingv1.NetworkPolicy{},
		resources.AllowDNSPolicyName:     &networkingv1.NetworkPolicy{},
		resources.TeamRoleBindingName:    &rbacv1.RoleBinding{},
		resources.AppName + "/svc":       &corev1.Service{},
		resources.AppName + "/ing":       &networkingv1.Ingress{},
		resources.AppName + "/dep":       &appsv1.Deployment{},
	}
	for key, obj := range objects {
		objName := strings.SplitN(key, "/", 2)[0]
		if err := k8sClient.Get(ctx, nsKey(name, objName), obj); err != nil {
			t.Errorf("%T %s: %v", obj, objName, err)
			continue
		}
		if !metav1.IsControlledBy(obj, pe) {
			t.Errorf("%T %s not controlled by the PreviewEnvironment", obj, objName)
		}
		if obj.GetLabels()[resources.ManagedByLabel] != resources.ManagedByValue {
			t.Errorf("%T %s missing managed-by label", obj, objName)
		}
		managedBySSA := false
		for _, mf := range obj.GetManagedFields() {
			if mf.Manager == resources.FieldOwner && mf.Operation == metav1.ManagedFieldsOperationApply {
				managedBySSA = true
			}
		}
		if !managedBySSA {
			t.Errorf("%T %s not applied with server-side apply", obj, objName)
		}
	}
	if _, err := clientset.NetworkingV1().NetworkPolicies("preview-provision").Get(ctx, resources.PublicEgressPolicyName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("public egress policy must not exist by default (err=%v)", err)
	}
	ing := objects[resources.AppName+"/ing"].(*networkingv1.Ingress)
	if ptr.Deref(ing.Spec.IngressClassName, "") != "nginx" || ing.Spec.Rules[0].Host != "provision.preview.localtest.me" {
		t.Errorf("ingress spec %+v", ing.Spec)
	}

	markRolledOut(t, name)
	eventually(t, "ready", func() error {
		pe, _ = getPE(name)
		if pe.Status.Phase != previewv1alpha1.PhaseReady {
			return fmt.Errorf("phase %q", pe.Status.Phase)
		}
		return nil
	})
	if pe.Status.URL != "http://provision.preview.localtest.me" {
		t.Errorf("url %q", pe.Status.URL)
	}
	if c := readyCondition(pe); c.Status != metav1.ConditionTrue || c.Reason != previewv1alpha1.ReasonProvisioned {
		t.Errorf("ready condition %+v", c)
	}
	eventually(t, "Provisioned event", func() error { return hasEvent(name, previewv1alpha1.ReasonProvisioned) })
	eventually(t, "NamespaceCreated event", func() error { return hasEvent(name, "NamespaceCreated") })
}

func TestSpecChangesAreApplied(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	name := "update"

	if err := k8sClient.Create(ctx, newPE(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteAndWait(t, name) })
	eventually(t, "deployment exists", func() error {
		return k8sClient.Get(ctx, nsKey(name, resources.AppName), &appsv1.Deployment{})
	})

	pe, err := getPE(name)
	if err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(pe.DeepCopy())
	pe.Spec.Image = "ghcr.io/acme/checkout:pr-7-b"
	pe.Spec.Tier = previewv1alpha1.TierLarge
	pe.Spec.TTL = &metav1.Duration{Duration: 3 * time.Hour}
	if err := k8sClient.Patch(ctx, pe, patch); err != nil {
		t.Fatal(err)
	}

	eventually(t, "deployment updated", func() error {
		dep := &appsv1.Deployment{}
		if err := k8sClient.Get(ctx, nsKey(name, resources.AppName), dep); err != nil {
			return err
		}
		if img := dep.Spec.Template.Spec.Containers[0].Image; img != "ghcr.io/acme/checkout:pr-7-b" {
			return fmt.Errorf("image %q", img)
		}
		if r := ptr.Deref(dep.Spec.Replicas, 0); r != 3 {
			return fmt.Errorf("replicas %d", r)
		}
		return nil
	})
	eventually(t, "quota resized", func() error {
		q := &corev1.ResourceQuota{}
		if err := k8sClient.Get(ctx, nsKey(name, resources.QuotaName), q); err != nil {
			return err
		}
		if got := q.Spec.Hard["limits.cpu"]; got.String() != "8" {
			return fmt.Errorf("limits.cpu %s", got.String())
		}
		return nil
	})
	eventually(t, "ttl extended", func() error {
		pe, err := getPE(name)
		if err != nil {
			return err
		}
		want := pe.CreationTimestamp.Add(3 * time.Hour)
		if pe.Status.ExpiresAt == nil || !pe.Status.ExpiresAt.Time.Equal(want) {
			return fmt.Errorf("expiresAt %v, want %v", pe.Status.ExpiresAt, want)
		}
		return nil
	})
}

func TestDriftIsRepaired(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	name := "drift"

	if err := k8sClient.Create(ctx, newPE(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteAndWait(t, name) })

	np := &networkingv1.NetworkPolicy{}
	eventually(t, "default-deny exists", func() error {
		return k8sClient.Get(ctx, nsKey(name, resources.DefaultDenyPolicyName), np)
	})
	oldUID := np.UID
	if err := k8sClient.Delete(ctx, np); err != nil {
		t.Fatal(err)
	}
	eventually(t, "default-deny recreated", func() error {
		fresh := &networkingv1.NetworkPolicy{}
		if err := k8sClient.Get(ctx, nsKey(name, resources.DefaultDenyPolicyName), fresh); err != nil {
			return err
		}
		if fresh.UID == oldUID {
			return errors.New("still the old object")
		}
		return nil
	})

	// Someone edits the Deployment by hand; the operator takes it back.
	dep := &appsv1.Deployment{}
	if err := k8sClient.Get(ctx, nsKey(name, resources.AppName), dep); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(dep.DeepCopy())
	dep.Spec.Template.Spec.Containers[0].Image = "evil.example.com/miner:1"
	if err := k8sClient.Patch(ctx, dep, patch, client.FieldOwner("kubectl-edit")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "deployment image reverted", func() error {
		fresh := &appsv1.Deployment{}
		if err := k8sClient.Get(ctx, nsKey(name, resources.AppName), fresh); err != nil {
			return err
		}
		if img := fresh.Spec.Template.Spec.Containers[0].Image; img != "ghcr.io/acme/checkout:pr-7" {
			return fmt.Errorf("image %q", img)
		}
		return nil
	})
}

func TestForeignNamespaceIsNotAdopted(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	name := "conflict"

	foreign := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "preview-" + name}}
	if err := k8sClient.Create(ctx, foreign); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	if err := k8sClient.Create(ctx, newPE(name)); err != nil {
		t.Fatal(err)
	}

	eventually(t, "conflict reported", func() error {
		pe, err := getPE(name)
		if err != nil {
			return err
		}
		c := readyCondition(pe)
		if pe.Status.Phase != previewv1alpha1.PhaseFailed || c == nil || c.Reason != previewv1alpha1.ReasonNamespaceConflict {
			return fmt.Errorf("phase %q condition %+v", pe.Status.Phase, c)
		}
		return nil
	})
	eventually(t, "NamespaceConflict event", func() error { return hasEvent(name, previewv1alpha1.ReasonNamespaceConflict) })

	var rbs rbacv1.RoleBindingList
	if err := k8sClient.List(ctx, &rbs, client.InNamespace("preview-"+name)); err != nil {
		t.Fatal(err)
	}
	if len(rbs.Items) != 0 {
		t.Fatalf("operator wrote into a namespace it does not own: %d rolebindings", len(rbs.Items))
	}

	// Deleting the PreviewEnvironment must leave the foreign namespace alone.
	pe, _ := getPE(name)
	if err := k8sClient.Delete(ctx, pe); err != nil {
		t.Fatal(err)
	}
	eventually(t, "PreviewEnvironment gone", func() error {
		if _, err := getPE(name); !apierrors.IsNotFound(err) {
			return fmt.Errorf("still present (err=%w)", err)
		}
		return nil
	})
	ns := &corev1.Namespace{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: "preview-" + name}, ns); err != nil {
		t.Fatal(err)
	}
	if ns.DeletionTimestamp != nil {
		t.Fatal("foreign namespace was deleted")
	}
}

func TestTTLExpiryDeletesEverything(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	name := "expiry"

	if err := k8sClient.Create(ctx, newPE(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testClock.Set(0)
		deleteAndWait(t, name)
	})
	eventually(t, "namespace created", func() error {
		return k8sClient.Get(ctx, types.NamespacedName{Name: "preview-" + name}, &corev1.Namespace{})
	})
	before := testutil.ToFloat64(testMetrics.Expirations)

	// Jump past the one hour TTL and nudge the object so it is reconciled
	// now instead of when the real-time requeue fires.
	testClock.Set(2 * time.Hour)
	pe, err := getPE(name)
	if err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(pe.DeepCopy())
	if pe.Annotations == nil {
		pe.Annotations = map[string]string{}
	}
	pe.Annotations["test/nudge"] = "1"
	if err := k8sClient.Patch(ctx, pe, patch); err != nil {
		t.Fatal(err)
	}

	eventually(t, "namespace deletion started and finalizer holding", func() error {
		ns := &corev1.Namespace{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: "preview-" + name}, ns); err != nil {
			return err
		}
		if ns.DeletionTimestamp == nil {
			return errors.New("namespace not being deleted")
		}
		pe, err := getPE(name)
		if err != nil {
			return fmt.Errorf("PreviewEnvironment must wait for the namespace: %w", err)
		}
		if pe.DeletionTimestamp == nil || pe.Status.Phase != previewv1alpha1.PhaseTerminating {
			return fmt.Errorf("phase %q", pe.Status.Phase)
		}
		return nil
	})
	eventually(t, "Expired event", func() error { return hasEvent(name, previewv1alpha1.ReasonExpired) })

	finalizeNamespace(t, "preview-"+name)
	eventually(t, "PreviewEnvironment released", func() error {
		if _, err := getPE(name); !apierrors.IsNotFound(err) {
			return fmt.Errorf("still present (err=%w)", err)
		}
		return nil
	})
	if got := testutil.ToFloat64(testMetrics.Expirations); got != before+1 {
		t.Errorf("expirations metric %v, want %v", got, before+1)
	}
}
