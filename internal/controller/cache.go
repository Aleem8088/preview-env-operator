package controller

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Aleem8088/preview-env-operator/internal/resources"
)

// CacheOptions restricts the informer cache for every owned type to objects
// labelled as managed by this operator. Without it the manager would hold
// every Deployment, Service and Namespace in the cluster in memory.
//
// The flip side is that the cached client cannot see objects created by
// anyone else, which is why namespace ownership checks use the APIReader.
func CacheOptions() cache.Options {
	managed := cache.ByObject{
		Label: labels.SelectorFromSet(labels.Set{resources.ManagedByLabel: resources.ManagedByValue}),
	}
	return cache.Options{ByObject: map[client.Object]cache.ByObject{
		&corev1.Namespace{}:           managed,
		&corev1.Service{}:             managed,
		&corev1.ResourceQuota{}:       managed,
		&corev1.LimitRange{}:          managed,
		&appsv1.Deployment{}:          managed,
		&networkingv1.Ingress{}:       managed,
		&networkingv1.NetworkPolicy{}: managed,
		&rbacv1.RoleBinding{}:         managed,
	}}
}
