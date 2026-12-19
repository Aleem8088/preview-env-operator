package resources

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
)

// Sizing is the resource envelope of a tier.
type Sizing struct {
	Replicas int32
	// Requests and Limits apply to the application container and are also
	// the LimitRange defaults for anything else started in the namespace.
	Requests corev1.ResourceList
	Limits   corev1.ResourceList
	// Quota is the namespace ResourceQuota. It leaves headroom for one
	// surge pod during a rolling update.
	Quota corev1.ResourceList
}

func rl(pairs ...string) corev1.ResourceList {
	out := corev1.ResourceList{}
	for i := 0; i+1 < len(pairs); i += 2 {
		out[corev1.ResourceName(pairs[i])] = resource.MustParse(pairs[i+1])
	}
	return out
}

// quota builds a ResourceQuota hard list. Load balancers and node ports are
// always zero: a preview is only reachable through the shared Ingress.
func quota(reqCPU, reqMem, limCPU, limMem, pods string) corev1.ResourceList {
	return rl(
		"requests.cpu", reqCPU,
		"requests.memory", reqMem,
		"limits.cpu", limCPU,
		"limits.memory", limMem,
		"pods", pods,
		"services", "5",
		"services.loadbalancers", "0",
		"services.nodeports", "0",
		"persistentvolumeclaims", "2",
		"requests.storage", "10Gi",
	)
}

// SizingFor returns the sizing of a tier. Unknown values fall back to small;
// the CRD enum makes that unreachable through the API server.
func SizingFor(t previewv1alpha1.Tier) Sizing {
	switch t {
	case previewv1alpha1.TierMedium:
		return Sizing{
			Replicas: 2,
			Requests: rl("cpu", "100m", "memory", "128Mi"),
			Limits:   rl("cpu", "1", "memory", "512Mi"),
			Quota:    quota("2", "2Gi", "4", "4Gi", "20"),
		}
	case previewv1alpha1.TierLarge:
		return Sizing{
			Replicas: 3,
			Requests: rl("cpu", "250m", "memory", "256Mi"),
			Limits:   rl("cpu", "2", "memory", "1Gi"),
			Quota:    quota("4", "4Gi", "8", "8Gi", "30"),
		}
	default:
		return Sizing{
			Replicas: 1,
			Requests: rl("cpu", "50m", "memory", "64Mi"),
			Limits:   rl("cpu", "500m", "memory", "256Mi"),
			Quota:    quota("1", "1Gi", "2", "2Gi", "10"),
		}
	}
}
