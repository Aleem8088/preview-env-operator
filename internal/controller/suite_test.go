package controller

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
	"github.com/Aleem8088/preview-env-operator/internal/config"
	"github.com/Aleem8088/preview-env-operator/internal/metrics"
)

// Shared envtest state. envtest runs a real kube-apiserver and etcd but no
// controller-manager, so there is no garbage collector, no namespace
// lifecycle controller and no Deployment controller. Tests play those parts
// where they matter (see finalizeNamespace and markRolledOut).
var (
	envtestReady bool
	k8sClient    client.Client
	clientset    *kubernetes.Clientset
	testClock    = &offsetClock{}
	testMetrics  = metrics.NewRecorder()
)

// offsetClock is real time plus an adjustable offset, so tests can jump past
// a TTL without the clock otherwise standing still.
type offsetClock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *offsetClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

func (c *offsetClock) Since(t time.Time) time.Duration { return c.Now().Sub(t) }

func (c *offsetClock) Set(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset = d
}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		if os.Getenv("REQUIRE_ENVTEST") != "" {
			fmt.Fprintln(os.Stderr, "REQUIRE_ENVTEST is set but KUBEBUILDER_ASSETS is empty; run `make test`")
			return 1
		}
		fmt.Fprintln(os.Stderr, "KUBEBUILDER_ASSETS not set: envtest tests will be skipped (use `make test`)")
		return m.Run()
	}

	logf.SetLogger(zap.New(zap.WriteTo(os.Stderr), zap.UseDevMode(true)))

	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := testEnv.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "starting envtest: %v\n", err)
		return 1
	}
	defer func() {
		if err := testEnv.Stop(); err != nil {
			fmt.Fprintf(os.Stderr, "stopping envtest: %v\n", err)
		}
	}()

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := previewv1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}

	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		panic(err)
	}
	clientset = kubernetes.NewForConfigOrDie(cfg)

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Cache:                  CacheOptions(),
	})
	if err != nil {
		panic(err)
	}

	opCfg := config.Default()
	opCfg.IngressClassName = "nginx"
	r := &PreviewEnvironmentReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Recorder:  mgr.GetEventRecorder("preview-env-operator"),
		Metrics:   testMetrics,
		Config:    opCfg,
		Clock:     testClock,
	}
	if err := r.SetupWithManager(mgr, 2); err != nil {
		panic(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			fmt.Fprintf(os.Stderr, "manager exited with error: %v\n", err)
		}
	}()

	envtestReady = true
	return m.Run()
}

func requireEnvtest(t *testing.T) {
	t.Helper()
	if !envtestReady {
		t.Skip("envtest not available (KUBEBUILDER_ASSETS unset)")
	}
}
