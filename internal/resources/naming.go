// Package resources renders the Kubernetes objects that make up a preview
// environment as server-side-apply configurations. Everything here is a pure
// function of the PreviewEnvironment and the operator config, which keeps the
// controller small and makes the output easy to unit test.
package resources

import (
	"strconv"
	"time"

	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
	"github.com/Aleem8088/preview-env-operator/internal/config"
)

const (
	// FieldOwner is the server-side apply field manager for every object.
	FieldOwner = "preview-env-operator"

	// ManagedByLabel marks every object the operator creates. The manager's
	// informer cache is filtered on it.
	ManagedByLabel = "app.kubernetes.io/managed-by"
	// ManagedByValue is the value of ManagedByLabel.
	ManagedByValue = "preview-env-operator"

	// NameLabel carries the owning PreviewEnvironment name.
	NameLabel = "preview.aleem8088.github.io/name"
	// PullRequestLabel carries the pull request number, when known.
	PullRequestLabel = "preview.aleem8088.github.io/pull-request"
	// ComponentLabel selects the application pods.
	ComponentLabel = "app.kubernetes.io/component"

	// TeamAnnotation records spec.team. Team names may contain characters
	// that are not valid in label values, so provenance lives in annotations.
	TeamAnnotation = "preview.aleem8088.github.io/team"
	// RepositoryAnnotation records spec.git.repository.
	RepositoryAnnotation = "preview.aleem8088.github.io/repository"
	// RefAnnotation records spec.git.ref.
	RefAnnotation = "preview.aleem8088.github.io/ref"
	// SHAAnnotation records spec.git.sha.
	SHAAnnotation = "preview.aleem8088.github.io/sha"
	// RequestedByAnno records spec.requestedBy.
	RequestedByAnno = "preview.aleem8088.github.io/requested-by"

	// AppName is the name of the Deployment, Service and Ingress.
	AppName = "app"
	// ServicePort is the port the Service exposes inside the namespace.
	ServicePort = 80
)

// NamespaceName returns the namespace that holds a preview's resources.
func NamespaceName(pe *previewv1alpha1.PreviewEnvironment) string {
	return config.NamespacePrefix + pe.Name
}

// Host returns the Ingress host for a preview.
func Host(pe *previewv1alpha1.PreviewEnvironment, cfg config.Config) string {
	return pe.Name + "." + cfg.IngressDomain
}

// URL returns the externally visible URL of a preview.
func URL(pe *previewv1alpha1.PreviewEnvironment, cfg config.Config) string {
	scheme := "http"
	if cfg.ClusterIssuer != "" {
		scheme = "https"
	}
	return scheme + "://" + Host(pe, cfg)
}

// TTL returns the effective TTL, applying the API default if the object was
// created without one (for example by a client that bypassed defaulting).
func TTL(pe *previewv1alpha1.PreviewEnvironment) time.Duration {
	if pe.Spec.TTL == nil || pe.Spec.TTL.Duration <= 0 {
		return 24 * time.Hour
	}
	return pe.Spec.TTL.Duration
}

// ExpiresAt is creationTimestamp + TTL. Raising spec.ttl extends a preview.
func ExpiresAt(pe *previewv1alpha1.PreviewEnvironment) time.Time {
	return pe.CreationTimestamp.Add(TTL(pe))
}

// Labels returns the labels shared by every object of a preview.
func Labels(pe *previewv1alpha1.PreviewEnvironment) map[string]string {
	l := map[string]string{
		ManagedByLabel: ManagedByValue,
		NameLabel:      pe.Name,
	}
	if pe.Spec.Git.PullRequest > 0 {
		l[PullRequestLabel] = strconv.FormatInt(pe.Spec.Git.PullRequest, 10)
	}
	return l
}

// SelectorLabels selects the application pods. They must never change for
// the life of a Deployment because spec.selector is immutable.
func SelectorLabels(pe *previewv1alpha1.PreviewEnvironment) map[string]string {
	return map[string]string{
		NameLabel:      pe.Name,
		ComponentLabel: AppName,
	}
}

// Annotations returns provenance annotations for the namespace and pods.
func Annotations(pe *previewv1alpha1.PreviewEnvironment) map[string]string {
	a := map[string]string{
		TeamAnnotation:       pe.Spec.Team,
		RepositoryAnnotation: pe.Spec.Git.Repository,
		RefAnnotation:        pe.Spec.Git.Ref,
	}
	if pe.Spec.Git.SHA != "" {
		a[SHAAnnotation] = pe.Spec.Git.SHA
	}
	if pe.Spec.RequestedBy != "" {
		a[RequestedByAnno] = pe.Spec.RequestedBy
	}
	return a
}

// OwnerReference makes the PreviewEnvironment the controller of an object.
// The PreviewEnvironment is cluster scoped, so it can own both the namespace
// and the namespaced objects inside it; the garbage collector is the safety
// net if the finalizer is ever removed by hand.
func OwnerReference(pe *previewv1alpha1.PreviewEnvironment) *metav1ac.OwnerReferenceApplyConfiguration {
	return metav1ac.OwnerReference().
		WithAPIVersion(previewv1alpha1.GroupVersion.String()).
		WithKind("PreviewEnvironment").
		WithName(pe.Name).
		WithUID(pe.UID).
		WithController(true).
		WithBlockOwnerDeletion(true)
}
