// Command manager runs the preview environment operator.
package main

import (
	"crypto/tls"
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
	"github.com/Aleem8088/preview-env-operator/internal/config"
	"github.com/Aleem8088/preview-env-operator/internal/controller"
	"github.com/Aleem8088/preview-env-operator/internal/metrics"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(previewv1alpha1.AddToScheme(scheme))
}

func main() {
	var (
		metricsAddr   string
		probeAddr     string
		secureMetrics bool
		leaderElect   bool
		enableHTTP2   bool
		maxConcurrent int
	)
	cfg := config.Default()

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8443",
		"Address the metrics endpoint binds to. Use :8080 with --metrics-secure=false for plain HTTP, or 0 to disable.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"Serve metrics over HTTPS and require a bearer token authorised for GET /metrics.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address the liveness and readiness probes bind to.")
	flag.BoolVar(&leaderElect, "leader-elect", false,
		"Enable leader election so that only one replica reconciles at a time.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"Allow HTTP/2 on the metrics server. Off by default because of the HTTP/2 rapid reset and stream cancellation CVEs.")
	flag.IntVar(&maxConcurrent, "max-concurrent-reconciles", 4, "How many PreviewEnvironments are reconciled in parallel.")

	flag.StringVar(&cfg.IngressDomain, "ingress-domain", cfg.IngressDomain, "Parent domain for preview hosts (<name>.<domain>).")
	flag.StringVar(&cfg.IngressClassName, "ingress-class", cfg.IngressClassName, "IngressClass for preview Ingresses. Empty uses the cluster default.")
	flag.StringVar(&cfg.IngressNamespace, "ingress-namespace", cfg.IngressNamespace,
		"Namespace of the ingress controller; the allow-from-ingress NetworkPolicy admits traffic from it.")
	flag.StringVar(&cfg.ClusterIssuer, "cluster-issuer", cfg.ClusterIssuer,
		"cert-manager ClusterIssuer for preview TLS certificates. Empty disables TLS.")
	flag.StringVar(&cfg.TeamClusterRole, "team-cluster-role", cfg.TeamClusterRole,
		"ClusterRole bound to spec.team in each preview namespace. The operator needs the bind verb on it.")
	flag.BoolVar(&cfg.AllowPublicEgress, "allow-public-egress", cfg.AllowPublicEgress,
		"Allow preview pods to reach public IPs. Private, CGNAT and link-local ranges stay blocked.")

	zapOpts := zap.Options{}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts)))

	if err := cfg.Validate(); err != nil {
		setupLog.Error(err, "invalid configuration")
		os.Exit(2)
	}
	if maxConcurrent < 1 {
		setupLog.Info("invalid --max-concurrent-reconciles, must be at least 1", "value", maxConcurrent)
		os.Exit(2)
	}

	var tlsOpts []func(*tls.Config)
	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, func(c *tls.Config) { c.NextProtos = []string{"http/1.1"} })
	}
	metricsOpts := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}
	if secureMetrics {
		metricsOpts.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                        scheme,
		Metrics:                       metricsOpts,
		HealthProbeBindAddress:        probeAddr,
		LeaderElection:                leaderElect,
		LeaderElectionID:              "preview-env-operator.preview.aleem8088.github.io",
		LeaderElectionReleaseOnCancel: true,
		Cache:                         controller.CacheOptions(),
	})
	if err != nil {
		setupLog.Error(err, "unable to create manager")
		os.Exit(1)
	}

	rec := metrics.NewRecorder()
	ctrlmetrics.Registry.MustRegister(rec.Collectors()...)
	ctrlmetrics.Registry.MustRegister(metrics.NewEnvironmentsCollector(mgr.GetClient()))

	r := &controller.PreviewEnvironmentReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Recorder:  mgr.GetEventRecorder("preview-env-operator"),
		Metrics:   rec,
		Config:    cfg,
		Clock:     clock.RealClock{},
	}
	if err := r.SetupWithManager(mgr, maxConcurrent); err != nil {
		setupLog.Error(err, "unable to create controller")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager", "ingressDomain", cfg.IngressDomain, "teamClusterRole", cfg.TeamClusterRole)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
