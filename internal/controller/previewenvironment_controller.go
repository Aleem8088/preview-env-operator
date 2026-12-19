// Package controller contains the PreviewEnvironment reconciler.
package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
	"github.com/Aleem8088/preview-env-operator/internal/config"
	"github.com/Aleem8088/preview-env-operator/internal/metrics"
	"github.com/Aleem8088/preview-env-operator/internal/resources"
)

const (
	// Finalizer makes sure the namespace is gone before the
	// PreviewEnvironment disappears, so a new preview with the same name
	// never collides with a namespace that is still terminating.
	Finalizer = "preview.aleem8088.github.io/cleanup"

	// namespaceRecheck is a fallback while waiting for a namespace to finish
	// terminating. Namespace delete events normally trigger the reconcile
	// first, because the namespace is an owned object.
	namespaceRecheck = 15 * time.Second
	// conflictRecheck is how often a preview blocked by a foreign namespace
	// looks again. Foreign namespaces are not in the (label-filtered) cache,
	// so there is no event to wait for.
	conflictRecheck = time.Minute
)

// Action names used in events.k8s.io/v1 Events.
const (
	actionReconcile = "Reconcile"
	actionCleanup   = "Cleanup"
)

// PreviewEnvironmentReconciler reconciles PreviewEnvironment objects.
type PreviewEnvironmentReconciler struct {
	client.Client
	// APIReader bypasses the cache. The cache only holds objects labelled as
	// managed by this operator, so namespace ownership checks must read
	// through to the API server to see namespaces created by someone else.
	APIReader client.Reader
	Recorder  events.EventRecorder
	Metrics   *metrics.Recorder
	Config    config.Config
	Clock     clock.PassiveClock
}

// +kubebuilder:rbac:groups=preview.aleem8088.github.io,resources=previewenvironments,verbs=get;list;watch;patch;delete
// +kubebuilder:rbac:groups=preview.aleem8088.github.io,resources=previewenvironments/status,verbs=get;patch
// +kubebuilder:rbac:groups=preview.aleem8088.github.io,resources=previewenvironments/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups="",resources=resourcequotas;limitranges;services,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingresses,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=rolebindings,verbs=get;list;watch;create;patch
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,verbs=bind,resourceNames=preview-env-team
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile drives one PreviewEnvironment towards its desired state.
func (r *PreviewEnvironmentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	pe := &previewv1alpha1.PreviewEnvironment{}
	if err := r.Get(ctx, req.NamespacedName, pe); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !pe.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, pe)
	}

	if !controllerutil.ContainsFinalizer(pe, Finalizer) {
		patch := client.MergeFromWithOptions(pe.DeepCopy(), client.MergeFromWithOptimisticLock{})
		controllerutil.AddFinalizer(pe, Finalizer)
		if err := r.Patch(ctx, pe, patch); err != nil {
			r.Metrics.Error("add_finalizer")
			return ctrl.Result{}, fmt.Errorf("adding finalizer: %w", err)
		}
	}

	now := r.Clock.Now()
	expiresAt := resources.ExpiresAt(pe)
	if !now.Before(expiresAt) {
		return r.expire(ctx, pe, expiresAt)
	}
	untilExpiry := expiresAt.Sub(now)

	base := pe.DeepCopy()
	pe.Status.Namespace = resources.NamespaceName(pe)
	pe.Status.ExpiresAt = &metav1.Time{Time: expiresAt}
	pe.Status.ObservedGeneration = pe.Generation

	outcome, err := r.ensureNamespace(ctx, pe)
	if err != nil {
		r.Metrics.Error("namespace")
		r.markFailed(pe, previewv1alpha1.ReasonApplyFailed, fmt.Sprintf("namespace: %v", err))
		return ctrl.Result{}, r.joinStatusErr(ctx, base, pe, err)
	}
	switch outcome {
	case nsConflict:
		msg := fmt.Sprintf("namespace %s already exists and is not owned by this PreviewEnvironment", pe.Status.Namespace)
		// Only warn on the transition, not on every recheck.
		if c := meta.FindStatusCondition(base.Status.Conditions, previewv1alpha1.ConditionReady); c == nil ||
			c.Reason != previewv1alpha1.ReasonNamespaceConflict {
			r.Recorder.Eventf(pe, nil, corev1.EventTypeWarning, previewv1alpha1.ReasonNamespaceConflict, actionReconcile, "%s", msg)
		}
		r.markFailed(pe, previewv1alpha1.ReasonNamespaceConflict, msg)
		return ctrl.Result{RequeueAfter: min(conflictRecheck, untilExpiry)}, r.patchStatus(ctx, base, pe)
	case nsTerminating:
		r.setPhase(pe, previewv1alpha1.PhaseProvisioning, metav1.ConditionFalse, previewv1alpha1.ReasonWaitingForNamespace,
			fmt.Sprintf("namespace %s is still terminating", pe.Status.Namespace))
		return ctrl.Result{RequeueAfter: min(namespaceRecheck, untilExpiry)}, r.patchStatus(ctx, base, pe)
	}

	for _, obj := range resources.NamespacedObjects(pe, r.Config) {
		if err := r.Apply(ctx, obj.Apply, client.FieldOwner(resources.FieldOwner), client.ForceOwnership); err != nil {
			r.Metrics.Error("apply")
			msg := fmt.Sprintf("applying %s %s/%s: %v", obj.Kind, pe.Status.Namespace, obj.Name, err)
			r.Recorder.Eventf(pe, nil, corev1.EventTypeWarning, previewv1alpha1.ReasonApplyFailed, actionReconcile, "%s", msg)
			r.markFailed(pe, previewv1alpha1.ReasonApplyFailed, msg)
			return ctrl.Result{}, r.joinStatusErr(ctx, base, pe, err)
		}
	}
	if err := r.pruneOptionalObjects(ctx, pe); err != nil {
		r.Metrics.Error("prune")
		return ctrl.Result{}, err
	}

	ready, detail, err := r.rolloutStatus(ctx, pe)
	if err != nil {
		r.Metrics.Error("rollout_status")
		return ctrl.Result{}, err
	}
	if ready {
		firstReady := base.Status.URL == ""
		pe.Status.URL = resources.URL(pe, r.Config)
		r.setPhase(pe, previewv1alpha1.PhaseReady, metav1.ConditionTrue, previewv1alpha1.ReasonProvisioned, detail)
		if base.Status.Phase != previewv1alpha1.PhaseReady {
			r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, previewv1alpha1.ReasonProvisioned, actionReconcile,
				"Preview is ready at %s", pe.Status.URL)
		}
		if firstReady {
			r.Metrics.TimeToReady.Observe(now.Sub(pe.CreationTimestamp.Time).Seconds())
		}
	} else {
		r.setPhase(pe, previewv1alpha1.PhaseProvisioning, metav1.ConditionFalse, previewv1alpha1.ReasonWaitingForRollout, detail)
	}

	if err := r.patchStatus(ctx, base, pe); err != nil {
		return ctrl.Result{}, err
	}

	// Wake up exactly when the TTL elapses instead of polling. Deployment
	// status changes arrive as watch events, so nothing else needs a timer.
	log.V(1).Info("reconciled", "phase", pe.Status.Phase, "requeueAfter", untilExpiry)
	return ctrl.Result{RequeueAfter: untilExpiry}, nil
}

type nsOutcome int

const (
	nsReady nsOutcome = iota
	nsConflict
	nsTerminating
)

// ensureNamespace creates the namespace if it is missing, refuses to adopt a
// namespace that belongs to someone else, and keeps labels and annotations
// up to date with server-side apply.
func (r *PreviewEnvironmentReconciler) ensureNamespace(ctx context.Context, pe *previewv1alpha1.PreviewEnvironment) (nsOutcome, error) {
	desired := resources.Namespace(pe)
	name := resources.NamespaceName(pe)

	existing := &corev1.Namespace{}
	err := r.APIReader.Get(ctx, types.NamespacedName{Name: name}, existing)
	switch {
	case apierrors.IsNotFound(err):
		// Create, not apply: a plain create fails if someone else creates
		// the namespace in the meantime, where an apply would silently
		// merge into it.
		ns := &corev1.Namespace{}
		if err := convert(desired, ns); err != nil {
			return nsReady, err
		}
		if err := r.Create(ctx, ns, client.FieldOwner(resources.FieldOwner)); err != nil {
			return nsReady, fmt.Errorf("creating namespace %s: %w", name, err)
		}
		r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, "NamespaceCreated", actionReconcile, "Created namespace %s", name)
		return nsReady, nil
	case err != nil:
		return nsReady, fmt.Errorf("reading namespace %s: %w", name, err)
	}

	if !metav1.IsControlledBy(existing, pe) {
		// A namespace left behind by an earlier PreviewEnvironment with the
		// same name is fine to wait for; anything else is a conflict.
		if existing.DeletionTimestamp != nil && existing.Labels[resources.ManagedByLabel] == resources.ManagedByValue &&
			existing.Labels[resources.NameLabel] == pe.Name {
			return nsTerminating, nil
		}
		return nsConflict, nil
	}
	if existing.DeletionTimestamp != nil {
		// Someone deleted our namespace by hand. Wait for it to go, then
		// recreate it on a later reconcile.
		return nsTerminating, nil
	}
	if err := r.Apply(ctx, desired, client.FieldOwner(resources.FieldOwner), client.ForceOwnership); err != nil {
		return nsReady, fmt.Errorf("applying namespace %s: %w", name, err)
	}
	return nsReady, nil
}

// pruneOptionalObjects removes objects that are only rendered under some
// configurations, for when the operator is restarted with different flags.
func (r *PreviewEnvironmentReconciler) pruneOptionalObjects(ctx context.Context, pe *previewv1alpha1.PreviewEnvironment) error {
	if r.Config.AllowPublicEgress {
		return nil
	}
	np := &networkingv1.NetworkPolicy{}
	key := types.NamespacedName{Namespace: resources.NamespaceName(pe), Name: resources.PublicEgressPolicyName}
	if err := r.Get(ctx, key, np); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(np, pe) {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, np))
}

// rolloutStatus mirrors `kubectl rollout status`: the latest spec has been
// observed, every replica is updated and available, and no old ones remain.
func (r *PreviewEnvironmentReconciler) rolloutStatus(ctx context.Context, pe *previewv1alpha1.PreviewEnvironment) (bool, string, error) {
	dep := &appsv1.Deployment{}
	key := types.NamespacedName{Namespace: resources.NamespaceName(pe), Name: resources.AppName}
	if err := r.Get(ctx, key, dep); err != nil {
		if apierrors.IsNotFound(err) {
			// Applied a moment ago and not in the cache yet; the watch
			// event will bring us back.
			return false, "waiting for the Deployment to appear", nil
		}
		return false, "", err
	}
	ready, detail := DeploymentReady(dep)
	return ready, detail, nil
}

// DeploymentReady reports whether a Deployment has fully rolled out, with a
// short human-readable explanation.
func DeploymentReady(dep *appsv1.Deployment) (bool, string) {
	want := int32(1)
	if dep.Spec.Replicas != nil {
		want = *dep.Spec.Replicas
	}
	s := dep.Status
	switch {
	case s.ObservedGeneration < dep.Generation:
		return false, "waiting for the Deployment controller to observe the latest spec"
	case s.UpdatedReplicas < want:
		return false, fmt.Sprintf("%d of %d replicas updated", s.UpdatedReplicas, want)
	case s.Replicas > s.UpdatedReplicas:
		return false, fmt.Sprintf("%d old replicas pending termination", s.Replicas-s.UpdatedReplicas)
	case s.AvailableReplicas < s.UpdatedReplicas:
		return false, fmt.Sprintf("%d of %d updated replicas available", s.AvailableReplicas, s.UpdatedReplicas)
	}
	return true, fmt.Sprintf("%d of %d replicas available", s.AvailableReplicas, want)
}

// expire deletes a PreviewEnvironment whose TTL has elapsed. The finalizer
// then removes the namespace.
func (r *PreviewEnvironmentReconciler) expire(ctx context.Context, pe *previewv1alpha1.PreviewEnvironment, expiresAt time.Time) (ctrl.Result, error) {
	// The resourceVersion precondition makes the delete count exactly once:
	// a second reconcile working from a stale cache copy (one that does not
	// show the deletionTimestamp yet) gets a Conflict instead of a repeated,
	// successful delete of an object that is already terminating.
	uid, rv := pe.UID, pe.ResourceVersion
	if err := r.Delete(ctx, pe, client.Preconditions{UID: &uid, ResourceVersion: &rv}); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		if apierrors.IsConflict(err) {
			// Our copy was stale. The newer version may differ only in
			// status, which the predicates filter out, so do not wait for
			// a watch event: look again shortly with a fresh copy.
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		r.Metrics.Error("expire")
		return ctrl.Result{}, fmt.Errorf("deleting expired PreviewEnvironment: %w", err)
	}
	r.Metrics.Expirations.Inc()
	r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, previewv1alpha1.ReasonExpired, actionCleanup,
		"TTL %s elapsed at %s, deleting", resources.TTL(pe), expiresAt.UTC().Format(time.RFC3339))
	logf.FromContext(ctx).Info("expired", "expiresAt", expiresAt)
	return ctrl.Result{}, nil
}

// finalize deletes the namespace and waits for it to disappear before
// releasing the PreviewEnvironment.
func (r *PreviewEnvironmentReconciler) finalize(ctx context.Context, pe *previewv1alpha1.PreviewEnvironment) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(pe, Finalizer) {
		return ctrl.Result{}, nil
	}
	name := resources.NamespaceName(pe)

	ns := &corev1.Namespace{}
	err := r.APIReader.Get(ctx, types.NamespacedName{Name: name}, ns)
	if err != nil && !apierrors.IsNotFound(err) {
		r.Metrics.Error("finalize")
		return ctrl.Result{}, fmt.Errorf("reading namespace %s: %w", name, err)
	}
	if err == nil && metav1.IsControlledBy(ns, pe) {
		if ns.DeletionTimestamp == nil {
			uid := ns.UID
			err := r.Delete(ctx, ns, client.Preconditions{UID: &uid}, client.PropagationPolicy(metav1.DeletePropagationBackground))
			if err != nil && !apierrors.IsNotFound(err) {
				r.Metrics.Error("finalize")
				return ctrl.Result{}, fmt.Errorf("deleting namespace %s: %w", name, err)
			}
			r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, previewv1alpha1.ReasonDeleting, actionCleanup, "Deleting namespace %s", name)
		}
		base := pe.DeepCopy()
		r.setPhase(pe, previewv1alpha1.PhaseTerminating, metav1.ConditionFalse, previewv1alpha1.ReasonDeleting,
			fmt.Sprintf("waiting for namespace %s to be deleted", name))
		if err := r.patchStatus(ctx, base, pe); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: namespaceRecheck}, nil
	}

	patch := client.MergeFromWithOptions(pe.DeepCopy(), client.MergeFromWithOptimisticLock{})
	controllerutil.RemoveFinalizer(pe, Finalizer)
	if err := r.Patch(ctx, pe, patch); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		r.Metrics.Error("finalize")
		return ctrl.Result{}, fmt.Errorf("removing finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

func (r *PreviewEnvironmentReconciler) setPhase(pe *previewv1alpha1.PreviewEnvironment, phase previewv1alpha1.Phase,
	status metav1.ConditionStatus, reason, msg string) {
	pe.Status.Phase = phase
	meta.SetStatusCondition(&pe.Status.Conditions, metav1.Condition{
		Type:               previewv1alpha1.ConditionReady,
		Status:             status,
		Reason:             reason,
		Message:            truncate(msg, 1024),
		ObservedGeneration: pe.Generation,
	})
}

func (r *PreviewEnvironmentReconciler) markFailed(pe *previewv1alpha1.PreviewEnvironment, reason, msg string) {
	r.setPhase(pe, previewv1alpha1.PhaseFailed, metav1.ConditionFalse, reason, msg)
}

// patchStatus writes status only if it changed, to avoid useless writes.
func (r *PreviewEnvironmentReconciler) patchStatus(ctx context.Context, base, pe *previewv1alpha1.PreviewEnvironment) error {
	if equality.Semantic.DeepEqual(base.Status, pe.Status) {
		return nil
	}
	if err := r.Status().Patch(ctx, pe, client.MergeFrom(base)); err != nil {
		r.Metrics.Error("status")
		return fmt.Errorf("patching status: %w", err)
	}
	return nil
}

// joinStatusErr records the failure in status and still returns the original
// error so the request is retried with backoff.
func (r *PreviewEnvironmentReconciler) joinStatusErr(ctx context.Context, base, pe *previewv1alpha1.PreviewEnvironment, err error) error {
	if serr := r.patchStatus(ctx, base, pe); serr != nil {
		logf.FromContext(ctx).Error(serr, "could not record failure in status")
	}
	return err
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}

// convert turns an apply configuration into its typed object.
func convert(in any, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// deletingPredicate lets updates through when an object is being deleted,
// which GenerationChangedPredicate alone does not guarantee.
var deletingPredicate = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	DeleteFunc:  func(event.DeleteEvent) bool { return false },
	GenericFunc: func(event.GenericEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		return e.ObjectNew != nil && !e.ObjectNew.GetDeletionTimestamp().IsZero()
	},
}

// deleteOnly ignores create/update noise from objects whose status changes
// often (ResourceQuota usage), while still reacting if they are removed.
var deleteOnly = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	UpdateFunc:  func(event.UpdateEvent) bool { return false },
	GenericFunc: func(event.GenericEvent) bool { return false },
	DeleteFunc:  func(event.DeleteEvent) bool { return true },
}

// SetupWithManager registers the controller and its watches.
func (r *PreviewEnvironmentReconciler) SetupWithManager(mgr ctrl.Manager, maxConcurrent int) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&previewv1alpha1.PreviewEnvironment{}, builder.WithPredicates(predicate.Or(
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{},
			deletingPredicate,
		))).
		Owns(&corev1.Namespace{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&networkingv1.Ingress{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Owns(&rbacv1.RoleBinding{}).
		Owns(&corev1.LimitRange{}).
		Owns(&corev1.ResourceQuota{}, builder.WithPredicates(deleteOnly)).
		WithOptions(controller.Options{MaxConcurrentReconciles: maxConcurrent}).
		Named("previewenvironment").
		Complete(r)
}
