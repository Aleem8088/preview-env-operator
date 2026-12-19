// Package metrics defines the operator's Prometheus metrics. They are
// registered on controller-runtime's registry so they are served from the
// same (authenticated) /metrics endpoint as the built-in controller metrics.
package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
)

// Phases and Tiers are the label values preview_env_environments always
// reports, mirroring the enums in the CRD.
var (
	Phases = []previewv1alpha1.Phase{
		previewv1alpha1.PhasePending, previewv1alpha1.PhaseProvisioning, previewv1alpha1.PhaseReady,
		previewv1alpha1.PhaseFailed, previewv1alpha1.PhaseTerminating,
	}
	Tiers = []previewv1alpha1.Tier{previewv1alpha1.TierSmall, previewv1alpha1.TierMedium, previewv1alpha1.TierLarge}
)

// Recorder groups the metrics the reconciler writes to.
type Recorder struct {
	ReconcileErrors *prometheus.CounterVec
	Expirations     prometheus.Counter
	TimeToReady     prometheus.Histogram
}

// NewRecorder creates the metrics without registering them.
func NewRecorder() *Recorder {
	return &Recorder{
		ReconcileErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "preview_env_reconcile_errors_total",
			Help: "Reconcile errors, by the step that failed.",
		}, []string{"step"}),
		Expirations: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "preview_env_expirations_total",
			Help: "Preview environments deleted because their TTL elapsed.",
		}),
		TimeToReady: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "preview_env_time_to_ready_seconds",
			Help:    "Seconds from PreviewEnvironment creation until it first became Ready.",
			Buckets: []float64{5, 10, 20, 30, 60, 90, 120, 180, 300, 600},
		}),
	}
}

// Collectors returns the collectors to register.
func (r *Recorder) Collectors() []prometheus.Collector {
	return []prometheus.Collector{r.ReconcileErrors, r.Expirations, r.TimeToReady}
}

// Error counts a failed reconcile step.
func (r *Recorder) Error(step string) {
	r.ReconcileErrors.WithLabelValues(step).Inc()
}

// EnvironmentsCollector reports the number of PreviewEnvironments by phase and
// tier. It reads from the informer cache at scrape time instead of keeping a
// gauge up to date from the reconciler, so the value cannot drift when
// objects are deleted while the operator is down or not the leader.
type EnvironmentsCollector struct {
	reader  client.Reader
	desc    *prometheus.Desc
	timeout time.Duration
}

// NewEnvironmentsCollector returns a collector backed by the given reader,
// normally the manager's cached client.
func NewEnvironmentsCollector(reader client.Reader) *EnvironmentsCollector {
	return &EnvironmentsCollector{
		reader: reader,
		desc: prometheus.NewDesc(
			"preview_env_environments",
			"PreviewEnvironments that currently exist, by phase and tier.",
			[]string{"phase", "tier"}, nil,
		),
		timeout: 5 * time.Second,
	}
}

// Describe implements prometheus.Collector.
func (c *EnvironmentsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.desc
}

// Collect implements prometheus.Collector.
func (c *EnvironmentsCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	var list previewv1alpha1.PreviewEnvironmentList
	if err := c.reader.List(ctx, &list); err != nil {
		ch <- prometheus.NewInvalidMetric(c.desc, err)
		return
	}

	type key struct{ phase, tier string }
	// Report every known phase/tier pair, zero included, so that "no
	// previews" is a 0 rather than a missing series in alerts and graphs.
	counts := map[key]int{}
	for _, p := range Phases {
		for _, t := range Tiers {
			counts[key{string(p), string(t)}] = 0
		}
	}
	for i := range list.Items {
		pe := &list.Items[i]
		phase := string(pe.Status.Phase)
		if phase == "" {
			phase = string(previewv1alpha1.PhasePending)
		}
		tier := string(pe.Spec.Tier)
		if tier == "" {
			tier = string(previewv1alpha1.TierSmall)
		}
		counts[key{phase, tier}]++
	}
	for k, n := range counts {
		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(n), k.phase, k.tier)
	}
}
