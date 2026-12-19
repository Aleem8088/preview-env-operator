package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
)

func pe(name string, phase previewv1alpha1.Phase, tier previewv1alpha1.Tier) *previewv1alpha1.PreviewEnvironment {
	return &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       previewv1alpha1.PreviewEnvironmentSpec{Tier: tier},
		Status:     previewv1alpha1.PreviewEnvironmentStatus{Phase: phase},
	}
}

func TestEnvironmentsCollector(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := previewv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		pe("a", previewv1alpha1.PhaseReady, previewv1alpha1.TierSmall),
		pe("b", previewv1alpha1.PhaseReady, previewv1alpha1.TierSmall),
		pe("c", previewv1alpha1.PhaseProvisioning, previewv1alpha1.TierLarge),
		pe("d", "", ""),
	).Build()

	collector := NewEnvironmentsCollector(c)
	want := `
# HELP preview_env_environments PreviewEnvironments that currently exist, by phase and tier.
# TYPE preview_env_environments gauge
preview_env_environments{phase="Failed",tier="large"} 0
preview_env_environments{phase="Failed",tier="medium"} 0
preview_env_environments{phase="Failed",tier="small"} 0
preview_env_environments{phase="Pending",tier="large"} 0
preview_env_environments{phase="Pending",tier="medium"} 0
preview_env_environments{phase="Pending",tier="small"} 1
preview_env_environments{phase="Provisioning",tier="large"} 1
preview_env_environments{phase="Provisioning",tier="medium"} 0
preview_env_environments{phase="Provisioning",tier="small"} 0
preview_env_environments{phase="Ready",tier="large"} 0
preview_env_environments{phase="Ready",tier="medium"} 0
preview_env_environments{phase="Ready",tier="small"} 2
preview_env_environments{phase="Terminating",tier="large"} 0
preview_env_environments{phase="Terminating",tier="medium"} 0
preview_env_environments{phase="Terminating",tier="small"} 0
`
	if err := testutil.CollectAndCompare(collector, strings.NewReader(want)); err != nil {
		t.Fatal(err)
	}
}

func TestEnvironmentsCollectorListError(t *testing.T) {
	// A client whose scheme lacks the type fails to List; the collector must
	// surface that as an invalid metric instead of panicking or hiding it.
	c := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(NewEnvironmentsCollector(c))
	if _, err := reg.Gather(); err == nil {
		t.Fatal("expected gather error when listing fails")
	}
}

func TestRecorder(t *testing.T) {
	r := NewRecorder()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(r.Collectors()...)

	r.Error("apply")
	r.Error("apply")
	r.Error("status")
	r.Expirations.Inc()
	r.TimeToReady.Observe(42)

	if got := testutil.ToFloat64(r.ReconcileErrors.WithLabelValues("apply")); got != 2 {
		t.Errorf("apply errors = %v", got)
	}
	if got := testutil.ToFloat64(r.Expirations); got != 1 {
		t.Errorf("expirations = %v", got)
	}
	if n := testutil.CollectAndCount(r.TimeToReady); n != 1 {
		t.Errorf("time to ready series = %d", n)
	}
}
