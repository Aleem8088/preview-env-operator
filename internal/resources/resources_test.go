package resources

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
	"github.com/Aleem8088/preview-env-operator/internal/config"
)

func samplePE() *previewv1alpha1.PreviewEnvironment {
	return &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "checkout-pr-42",
			UID:               types.UID("1b4e28ba-2fa1-11d2-883f-0016d3cca427"),
			CreationTimestamp: metav1.NewTime(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)),
		},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			Team:        "github:acme/payments",
			RequestedBy: "octocat",
			Git: previewv1alpha1.GitSource{
				Repository:  "acme/checkout",
				Ref:         "feature/faster-cart",
				SHA:         "3f2c1e9",
				PullRequest: 42,
			},
			Image:         "ghcr.io/acme/checkout:pr-42",
			Port:          9090,
			ReadinessPath: "/healthz",
			TTL:           &metav1.Duration{Duration: 4 * time.Hour},
			Tier:          previewv1alpha1.TierMedium,
			Env:           []previewv1alpha1.EnvVar{{Name: "GREETING", Value: "hi"}},
		},
	}
}

func assertOwned(t *testing.T, kind string, refs []metav1ac.OwnerReferenceApplyConfiguration, pe *previewv1alpha1.PreviewEnvironment) {
	t.Helper()
	if len(refs) != 1 {
		t.Fatalf("%s: want 1 owner reference, got %d", kind, len(refs))
	}
	r := refs[0]
	if *r.UID != pe.UID || *r.Kind != "PreviewEnvironment" || !*r.Controller || !*r.BlockOwnerDeletion {
		t.Errorf("%s: unexpected owner reference %+v", kind, r)
	}
	if *r.APIVersion != previewv1alpha1.GroupVersion.String() {
		t.Errorf("%s: owner apiVersion %q", kind, *r.APIVersion)
	}
}

func TestNaming(t *testing.T) {
	pe := samplePE()
	cfg := config.Default()

	if got := NamespaceName(pe); got != "preview-checkout-pr-42" {
		t.Errorf("NamespaceName = %q", got)
	}
	if got := URL(pe, cfg); got != "http://checkout-pr-42.preview.localtest.me" {
		t.Errorf("URL = %q", got)
	}
	cfg.ClusterIssuer = "letsencrypt"
	if got := URL(pe, cfg); got != "https://checkout-pr-42.preview.localtest.me" {
		t.Errorf("URL with TLS = %q", got)
	}
}

func TestExpiresAt(t *testing.T) {
	pe := samplePE()
	want := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	if got := ExpiresAt(pe); !got.Equal(want) {
		t.Errorf("ExpiresAt = %s, want %s", got, want)
	}

	pe.Spec.TTL = nil
	want = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if got := ExpiresAt(pe); !got.Equal(want) {
		t.Errorf("ExpiresAt with zero TTL = %s, want default 24h -> %s", got, want)
	}
}

func TestLabelsAndAnnotations(t *testing.T) {
	pe := samplePE()
	l := Labels(pe)
	if l[ManagedByLabel] != ManagedByValue || l[NameLabel] != pe.Name || l[PullRequestLabel] != "42" {
		t.Errorf("unexpected labels %v", l)
	}
	if _, ok := l[TeamAnnotation]; ok {
		t.Error("team must not be a label: group names are not valid label values")
	}
	a := Annotations(pe)
	if a[TeamAnnotation] != "github:acme/payments" || a[SHAAnnotation] != "3f2c1e9" || a[RequestedByAnno] != "octocat" {
		t.Errorf("unexpected annotations %v", a)
	}

	pe.Spec.Git.PullRequest = 0
	pe.Spec.Git.SHA = ""
	if _, ok := Labels(pe)[PullRequestLabel]; ok {
		t.Error("pull-request label must be omitted when unknown")
	}
	if _, ok := Annotations(pe)[SHAAnnotation]; ok {
		t.Error("sha annotation must be omitted when unknown")
	}
}

func TestSizingQuotaHasRoomForRollingUpdate(t *testing.T) {
	for _, tier := range []previewv1alpha1.Tier{previewv1alpha1.TierSmall, previewv1alpha1.TierMedium, previewv1alpha1.TierLarge} {
		s := SizingFor(tier)
		// Default RollingUpdate surge is 25% rounded up, i.e. one extra pod.
		pods := int64(s.Replicas + 1)
		for _, res := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			lim := s.Limits[res]
			need := lim.DeepCopy()
			need.Mul(pods)
			hard := s.Quota[corev1.ResourceName("limits."+string(res))]
			if need.Cmp(hard) > 0 {
				t.Errorf("%s: %d pods x %s %s = %s exceeds quota %s", tier, pods, lim.String(), res, need.String(), hard.String())
			}
			req := s.Requests[res]
			if req.Cmp(lim) > 0 {
				t.Errorf("%s: request %s above limit %s", tier, req.String(), lim.String())
			}
		}
		if q := s.Quota["services.loadbalancers"]; !q.IsZero() {
			t.Errorf("%s: load balancers must be forbidden, quota is %s", tier, q.String())
		}
		if q := s.Quota["services.nodeports"]; !q.IsZero() {
			t.Errorf("%s: node ports must be forbidden, quota is %s", tier, q.String())
		}
	}
	if SizingFor("bogus").Replicas != SizingFor(previewv1alpha1.TierSmall).Replicas {
		t.Error("unknown tier should fall back to small")
	}
}

func TestNamespace(t *testing.T) {
	pe := samplePE()
	ns := Namespace(pe)
	if *ns.Name != "preview-checkout-pr-42" {
		t.Errorf("name %q", *ns.Name)
	}
	if ns.Labels["pod-security.kubernetes.io/enforce"] != "restricted" {
		t.Error("namespace must enforce the restricted Pod Security Standard")
	}
	assertOwned(t, "Namespace", ns.OwnerReferences, pe)
}

func TestNamespacedObjectsOrderAndOwnership(t *testing.T) {
	pe := samplePE()
	objs := NamespacedObjects(pe, config.Default())

	var kinds []string
	for _, o := range objs {
		kinds = append(kinds, o.Kind+"/"+o.Name)
	}
	if kinds[0] != "ResourceQuota/"+QuotaName || kinds[len(kinds)-3] != "Deployment/"+AppName {
		t.Errorf("guard rails must be applied before the workload, got %v", kinds)
	}
	for _, k := range kinds {
		if k == "NetworkPolicy/"+PublicEgressPolicyName {
			t.Error("public egress policy must be off by default")
		}
	}

	cfg := config.Default()
	cfg.AllowPublicEgress = true
	found := false
	for _, o := range NamespacedObjects(pe, cfg) {
		if o.Name == PublicEgressPolicyName {
			found = true
		}
	}
	if !found {
		t.Error("public egress policy missing when enabled")
	}

	assertOwned(t, "ResourceQuota", ResourceQuota(pe).OwnerReferences, pe)
	assertOwned(t, "LimitRange", LimitRange(pe).OwnerReferences, pe)
	assertOwned(t, "NetworkPolicy", DefaultDenyPolicy(pe).OwnerReferences, pe)
	assertOwned(t, "RoleBinding", TeamRoleBinding(pe, cfg).OwnerReferences, pe)
	assertOwned(t, "Deployment", Deployment(pe).OwnerReferences, pe)
	assertOwned(t, "Service", Service(pe).OwnerReferences, pe)
	assertOwned(t, "Ingress", Ingress(pe, cfg).OwnerReferences, pe)
}

func TestNetworkPolicies(t *testing.T) {
	pe := samplePE()
	cfg := config.Default()

	deny := DefaultDenyPolicy(pe)
	if len(deny.Spec.PodSelector.MatchLabels) != 0 || len(deny.Spec.Ingress) != 0 || len(deny.Spec.Egress) != 0 {
		t.Error("default-deny must select all pods and allow nothing")
	}
	if len(deny.Spec.PolicyTypes) != 2 {
		t.Errorf("default-deny must cover ingress and egress, got %v", deny.Spec.PolicyTypes)
	}

	allow := AllowIngressPolicy(pe, cfg)
	rule := allow.Spec.Ingress[0]
	if got := rule.From[0].NamespaceSelector.MatchLabels[corev1.LabelMetadataName]; got != "ingress-nginx" {
		t.Errorf("allow-from-ingress admits namespace %q", got)
	}
	if rule.Ports[0].Port.IntValue() != 9090 {
		t.Errorf("allow-from-ingress port %v, want 9090", rule.Ports[0].Port)
	}
	if allow.Spec.PolicyTypes[0] != networkingv1.PolicyTypeIngress {
		t.Errorf("allow-from-ingress types %v", allow.Spec.PolicyTypes)
	}

	egress := PublicEgressPolicy(pe)
	block := egress.Spec.Egress[0].To[0].IPBlock
	if *block.CIDR != "0.0.0.0/0" {
		t.Errorf("public egress CIDR %q", *block.CIDR)
	}
	excluded := map[string]bool{}
	for _, e := range block.Except {
		excluded[e] = true
	}
	for _, must := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16"} {
		if !excluded[must] {
			t.Errorf("public egress must exclude %s", must)
		}
	}
}

func TestTeamRoleBinding(t *testing.T) {
	pe := samplePE()
	cfg := config.Default()
	rb := TeamRoleBinding(pe, cfg)
	if *rb.RoleRef.Kind != "ClusterRole" || *rb.RoleRef.Name != "preview-env-team" {
		t.Errorf("roleRef %+v", rb.RoleRef)
	}
	if len(rb.Subjects) != 1 || *rb.Subjects[0].Kind != "Group" || *rb.Subjects[0].Name != pe.Spec.Team {
		t.Errorf("subjects %+v", rb.Subjects)
	}
	if *rb.Namespace != NamespaceName(pe) {
		t.Errorf("rolebinding must live in the preview namespace, got %q", *rb.Namespace)
	}
}

func TestDeployment(t *testing.T) {
	pe := samplePE()
	d := Deployment(pe)
	if *d.Spec.Replicas != 2 {
		t.Errorf("medium tier replicas = %d", *d.Spec.Replicas)
	}
	pod := d.Spec.Template.Spec
	if *pod.AutomountServiceAccountToken {
		t.Error("service account token must not be mounted into preview pods")
	}
	if !*pod.SecurityContext.RunAsNonRoot || *pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Error("pod security context does not meet the restricted standard")
	}
	c := pod.Containers[0]
	if *c.Image != pe.Spec.Image {
		t.Errorf("image %q", *c.Image)
	}
	if *c.SecurityContext.AllowPrivilegeEscalation || c.SecurityContext.Capabilities.Drop[0] != "ALL" {
		t.Error("container security context does not meet the restricted standard")
	}
	if *c.Ports[0].ContainerPort != 9090 {
		t.Errorf("container port %d", *c.Ports[0].ContainerPort)
	}
	if len(c.Env) != 1 || *c.Env[0].Name != "GREETING" {
		t.Errorf("env %+v", c.Env)
	}
	if c.ReadinessProbe == nil || *c.ReadinessProbe.HTTPGet.Path != "/healthz" {
		t.Error("readiness probe missing")
	}
	want := resource.MustParse("1")
	if got := (*c.Resources.Limits)[corev1.ResourceCPU]; got.Cmp(want) != 0 {
		t.Errorf("medium cpu limit %s", got.String())
	}
	for k, v := range SelectorLabels(pe) {
		if d.Spec.Template.Labels[k] != v {
			t.Errorf("pod template missing selector label %s=%s", k, v)
		}
	}
	if d.Spec.Template.Annotations[SHAAnnotation] != "3f2c1e9" {
		t.Error("pod template should carry the commit sha")
	}

	pe.Spec.ReadinessPath = ""
	pe.Spec.Port = 0
	d = Deployment(pe)
	c = d.Spec.Template.Spec.Containers[0]
	if c.ReadinessProbe != nil {
		t.Error("no readiness probe expected without readinessPath")
	}
	if *c.Ports[0].ContainerPort != 8080 {
		t.Errorf("default port %d", *c.Ports[0].ContainerPort)
	}
}

func TestIngress(t *testing.T) {
	pe := samplePE()
	cfg := config.Default()

	ing := Ingress(pe, cfg)
	if *ing.Spec.Rules[0].Host != "checkout-pr-42.preview.localtest.me" {
		t.Errorf("host %q", *ing.Spec.Rules[0].Host)
	}
	if ing.Spec.IngressClassName != nil || len(ing.Spec.TLS) != 0 || len(ing.Annotations) != 0 {
		t.Error("no class, TLS or annotations expected with default config")
	}

	cfg.IngressClassName = "nginx"
	cfg.ClusterIssuer = "letsencrypt-prod"
	ing = Ingress(pe, cfg)
	if *ing.Spec.IngressClassName != "nginx" {
		t.Error("ingress class not set")
	}
	if len(ing.Spec.TLS) != 1 || *ing.Spec.TLS[0].SecretName != TLSSecretName || ing.Spec.TLS[0].Hosts[0] != Host(pe, cfg) {
		t.Errorf("tls %+v", ing.Spec.TLS)
	}
	if ing.Annotations[ClusterIssuerAnno] != "letsencrypt-prod" {
		t.Error("cert-manager annotation missing")
	}
}

func TestService(t *testing.T) {
	svc := Service(samplePE())
	if *svc.Spec.Type != corev1.ServiceTypeClusterIP {
		t.Errorf("service type %s", *svc.Spec.Type)
	}
	if *svc.Spec.Ports[0].Port != ServicePort || svc.Spec.Ports[0].TargetPort.StrVal != "http" {
		t.Errorf("ports %+v", svc.Spec.Ports)
	}
}
