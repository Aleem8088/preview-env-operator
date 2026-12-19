package resources

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	networkingv1ac "k8s.io/client-go/applyconfigurations/networking/v1"
	rbacv1ac "k8s.io/client-go/applyconfigurations/rbac/v1"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
	"github.com/Aleem8088/preview-env-operator/internal/config"
)

// Names of the fixed objects inside every preview namespace.
const (
	QuotaName              = "preview-quota"
	LimitRangeName         = "preview-limits"
	DefaultDenyPolicyName  = "default-deny"
	AllowIngressPolicyName = "allow-from-ingress"
	AllowSameNSPolicyName  = "allow-same-namespace"
	AllowDNSPolicyName     = "allow-dns"
	PublicEgressPolicyName = "allow-public-egress"
	TeamRoleBindingName    = "preview-team"
	TLSSecretName          = "app-tls"
	ClusterIssuerAnno      = "cert-manager.io/cluster-issuer"
	httpPortName           = "http"
)

// privateRanges are excluded from the optional public egress rule so that a
// preview can never reach cluster-internal services, node addresses or the
// cloud metadata endpoint through it.
var privateRanges = []string{
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"100.64.0.0/10",
	"169.254.0.0/16",
}

// Object is one rendered object plus enough identity to log and report it.
type Object struct {
	Kind  string
	Name  string
	Apply runtime.ApplyConfiguration
}

// Namespace renders the preview namespace. Pod Security Admission is set to
// "restricted" so preview workloads cannot run privileged containers even
// if someone with the team role starts pods by hand.
func Namespace(pe *previewv1alpha1.PreviewEnvironment) *corev1ac.NamespaceApplyConfiguration {
	labels := Labels(pe)
	labels["pod-security.kubernetes.io/enforce"] = "restricted"
	labels["pod-security.kubernetes.io/enforce-version"] = "latest"
	return corev1ac.Namespace(NamespaceName(pe)).
		WithLabels(labels).
		WithAnnotations(Annotations(pe)).
		WithOwnerReferences(OwnerReference(pe))
}

// NamespacedObjects renders everything that lives inside the namespace, in
// the order it should be applied: guard rails first, workload last, so the
// workload is never briefly running without quota or network policy.
func NamespacedObjects(pe *previewv1alpha1.PreviewEnvironment, cfg config.Config) []Object {
	objs := []Object{
		{"ResourceQuota", QuotaName, ResourceQuota(pe)},
		{"LimitRange", LimitRangeName, LimitRange(pe)},
		{"NetworkPolicy", DefaultDenyPolicyName, DefaultDenyPolicy(pe)},
		{"NetworkPolicy", AllowSameNSPolicyName, AllowSameNamespacePolicy(pe)},
		{"NetworkPolicy", AllowDNSPolicyName, AllowDNSPolicy(pe)},
		{"NetworkPolicy", AllowIngressPolicyName, AllowIngressPolicy(pe, cfg)},
	}
	if cfg.AllowPublicEgress {
		objs = append(objs, Object{"NetworkPolicy", PublicEgressPolicyName, PublicEgressPolicy(pe)})
	}
	return append(objs,
		Object{"RoleBinding", TeamRoleBindingName, TeamRoleBinding(pe, cfg)},
		Object{"Deployment", AppName, Deployment(pe)},
		Object{"Service", AppName, Service(pe)},
		Object{"Ingress", AppName, Ingress(pe, cfg)},
	)
}

// ResourceQuota caps the namespace according to the tier.
func ResourceQuota(pe *previewv1alpha1.PreviewEnvironment) *corev1ac.ResourceQuotaApplyConfiguration {
	return corev1ac.ResourceQuota(QuotaName, NamespaceName(pe)).
		WithLabels(Labels(pe)).
		WithOwnerReferences(OwnerReference(pe)).
		WithSpec(corev1ac.ResourceQuotaSpec().WithHard(SizingFor(pe.Spec.Tier).Quota))
}

// LimitRange gives every container in the namespace defaults and a ceiling,
// so the quota cannot be dodged with a pod that omits resources.
func LimitRange(pe *previewv1alpha1.PreviewEnvironment) *corev1ac.LimitRangeApplyConfiguration {
	s := SizingFor(pe.Spec.Tier)
	return corev1ac.LimitRange(LimitRangeName, NamespaceName(pe)).
		WithLabels(Labels(pe)).
		WithOwnerReferences(OwnerReference(pe)).
		WithSpec(corev1ac.LimitRangeSpec().WithLimits(
			corev1ac.LimitRangeItem().
				WithType(corev1.LimitTypeContainer).
				WithDefault(s.Limits).
				WithDefaultRequest(s.Requests).
				WithMax(s.Limits),
		))
}

func networkPolicy(pe *previewv1alpha1.PreviewEnvironment, name string) *networkingv1ac.NetworkPolicyApplyConfiguration {
	return networkingv1ac.NetworkPolicy(name, NamespaceName(pe)).
		WithLabels(Labels(pe)).
		WithOwnerReferences(OwnerReference(pe))
}

// DefaultDenyPolicy denies all ingress and egress for every pod. The other
// policies add narrow allowances on top.
func DefaultDenyPolicy(pe *previewv1alpha1.PreviewEnvironment) *networkingv1ac.NetworkPolicyApplyConfiguration {
	return networkPolicy(pe, DefaultDenyPolicyName).
		WithSpec(networkingv1ac.NetworkPolicySpec().
			WithPodSelector(metav1ac.LabelSelector()).
			WithPolicyTypes(networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress))
}

// AllowSameNamespacePolicy lets pods of the same preview talk to each other.
func AllowSameNamespacePolicy(pe *previewv1alpha1.PreviewEnvironment) *networkingv1ac.NetworkPolicyApplyConfiguration {
	samePeer := networkingv1ac.NetworkPolicyPeer().WithPodSelector(metav1ac.LabelSelector())
	return networkPolicy(pe, AllowSameNSPolicyName).
		WithSpec(networkingv1ac.NetworkPolicySpec().
			WithPodSelector(metav1ac.LabelSelector()).
			WithPolicyTypes(networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress).
			WithIngress(networkingv1ac.NetworkPolicyIngressRule().WithFrom(samePeer)).
			WithEgress(networkingv1ac.NetworkPolicyEgressRule().WithTo(samePeer)))
}

// AllowDNSPolicy lets pods resolve names through the cluster DNS.
func AllowDNSPolicy(pe *previewv1alpha1.PreviewEnvironment) *networkingv1ac.NetworkPolicyApplyConfiguration {
	dns := networkingv1ac.NetworkPolicyPeer().
		WithNamespaceSelector(metav1ac.LabelSelector().
			WithMatchLabels(map[string]string{corev1.LabelMetadataName: "kube-system"})).
		WithPodSelector(metav1ac.LabelSelector().
			WithMatchLabels(map[string]string{"k8s-app": "kube-dns"}))
	return networkPolicy(pe, AllowDNSPolicyName).
		WithSpec(networkingv1ac.NetworkPolicySpec().
			WithPodSelector(metav1ac.LabelSelector()).
			WithPolicyTypes(networkingv1.PolicyTypeEgress).
			WithEgress(networkingv1ac.NetworkPolicyEgressRule().
				WithTo(dns).
				WithPorts(
					networkingv1ac.NetworkPolicyPort().WithProtocol(corev1.ProtocolUDP).WithPort(intstr.FromInt32(53)),
					networkingv1ac.NetworkPolicyPort().WithProtocol(corev1.ProtocolTCP).WithPort(intstr.FromInt32(53)),
				)))
}

// AllowIngressPolicy admits traffic from the ingress controller namespace to
// the application port only.
func AllowIngressPolicy(pe *previewv1alpha1.PreviewEnvironment, cfg config.Config) *networkingv1ac.NetworkPolicyApplyConfiguration {
	return networkPolicy(pe, AllowIngressPolicyName).
		WithSpec(networkingv1ac.NetworkPolicySpec().
			WithPodSelector(metav1ac.LabelSelector().WithMatchLabels(SelectorLabels(pe))).
			WithPolicyTypes(networkingv1.PolicyTypeIngress).
			WithIngress(networkingv1ac.NetworkPolicyIngressRule().
				WithFrom(networkingv1ac.NetworkPolicyPeer().
					WithNamespaceSelector(metav1ac.LabelSelector().
						WithMatchLabels(map[string]string{corev1.LabelMetadataName: cfg.IngressNamespace}))).
				WithPorts(networkingv1ac.NetworkPolicyPort().
					WithProtocol(corev1.ProtocolTCP).
					WithPort(intstr.FromInt32(port(pe))))))
}

// PublicEgressPolicy allows egress to the internet but not to private,
// carrier-grade NAT or link-local ranges.
func PublicEgressPolicy(pe *previewv1alpha1.PreviewEnvironment) *networkingv1ac.NetworkPolicyApplyConfiguration {
	return networkPolicy(pe, PublicEgressPolicyName).
		WithSpec(networkingv1ac.NetworkPolicySpec().
			WithPodSelector(metav1ac.LabelSelector()).
			WithPolicyTypes(networkingv1.PolicyTypeEgress).
			WithEgress(networkingv1ac.NetworkPolicyEgressRule().
				WithTo(networkingv1ac.NetworkPolicyPeer().
					WithIPBlock(networkingv1ac.IPBlock().
						WithCIDR("0.0.0.0/0").
						WithExcept(privateRanges...)))))
}

// TeamRoleBinding grants the owning team the team ClusterRole, scoped to the
// preview namespace only.
func TeamRoleBinding(pe *previewv1alpha1.PreviewEnvironment, cfg config.Config) *rbacv1ac.RoleBindingApplyConfiguration {
	return rbacv1ac.RoleBinding(TeamRoleBindingName, NamespaceName(pe)).
		WithLabels(Labels(pe)).
		WithOwnerReferences(OwnerReference(pe)).
		WithRoleRef(rbacv1ac.RoleRef().
			WithAPIGroup(rbacv1.GroupName).
			WithKind("ClusterRole").
			WithName(cfg.TeamClusterRole)).
		WithSubjects(rbacv1ac.Subject().
			WithKind(rbacv1.GroupKind).
			WithAPIGroup(rbacv1.GroupName).
			WithName(pe.Spec.Team))
}

func port(pe *previewv1alpha1.PreviewEnvironment) int32 {
	if pe.Spec.Port == 0 {
		return 8080
	}
	return pe.Spec.Port
}

// Deployment runs the preview image with a locked-down security context that
// satisfies the "restricted" Pod Security Standard.
func Deployment(pe *previewv1alpha1.PreviewEnvironment) *appsv1ac.DeploymentApplyConfiguration {
	s := SizingFor(pe.Spec.Tier)

	container := corev1ac.Container().
		WithName(AppName).
		WithImage(pe.Spec.Image).
		WithImagePullPolicy(corev1.PullIfNotPresent).
		WithPorts(corev1ac.ContainerPort().
			WithName(httpPortName).
			WithContainerPort(port(pe)).
			WithProtocol(corev1.ProtocolTCP)).
		WithResources(corev1ac.ResourceRequirements().
			WithRequests(s.Requests).
			WithLimits(s.Limits)).
		WithSecurityContext(corev1ac.SecurityContext().
			WithAllowPrivilegeEscalation(false).
			WithRunAsNonRoot(true).
			WithCapabilities(corev1ac.Capabilities().WithDrop("ALL")))

	for _, e := range pe.Spec.Env {
		container.WithEnv(corev1ac.EnvVar().WithName(e.Name).WithValue(e.Value))
	}
	if pe.Spec.ReadinessPath != "" {
		container.WithReadinessProbe(corev1ac.Probe().
			WithHTTPGet(corev1ac.HTTPGetAction().
				WithPath(pe.Spec.ReadinessPath).
				WithPort(intstr.FromString(httpPortName))).
			WithPeriodSeconds(5).
			WithFailureThreshold(3))
	}

	podLabels := Labels(pe)
	for k, v := range SelectorLabels(pe) {
		podLabels[k] = v
	}

	return appsv1ac.Deployment(AppName, NamespaceName(pe)).
		WithLabels(Labels(pe)).
		WithOwnerReferences(OwnerReference(pe)).
		WithSpec(appsv1ac.DeploymentSpec().
			WithReplicas(s.Replicas).
			WithRevisionHistoryLimit(2).
			WithStrategy(appsv1ac.DeploymentStrategy().WithType(appsv1.RollingUpdateDeploymentStrategyType)).
			WithSelector(metav1ac.LabelSelector().WithMatchLabels(SelectorLabels(pe))).
			WithTemplate(corev1ac.PodTemplateSpec().
				WithLabels(podLabels).
				WithAnnotations(Annotations(pe)).
				WithSpec(corev1ac.PodSpec().
					WithAutomountServiceAccountToken(false).
					WithEnableServiceLinks(false).
					WithTerminationGracePeriodSeconds(10).
					WithSecurityContext(corev1ac.PodSecurityContext().
						WithRunAsNonRoot(true).
						WithSeccompProfile(corev1ac.SeccompProfile().
							WithType(corev1.SeccompProfileTypeRuntimeDefault))).
					WithContainers(container))))
}

// Service exposes the application on port 80 inside the namespace.
func Service(pe *previewv1alpha1.PreviewEnvironment) *corev1ac.ServiceApplyConfiguration {
	return corev1ac.Service(AppName, NamespaceName(pe)).
		WithLabels(Labels(pe)).
		WithOwnerReferences(OwnerReference(pe)).
		WithSpec(corev1ac.ServiceSpec().
			WithType(corev1.ServiceTypeClusterIP).
			WithSelector(SelectorLabels(pe)).
			WithPorts(corev1ac.ServicePort().
				WithName(httpPortName).
				WithProtocol(corev1.ProtocolTCP).
				WithPort(ServicePort).
				WithTargetPort(intstr.FromString(httpPortName))))
}

// Ingress routes <name>.<domain> to the Service. With a cluster issuer set,
// cert-manager is asked for a certificate and TLS is configured.
func Ingress(pe *previewv1alpha1.PreviewEnvironment, cfg config.Config) *networkingv1ac.IngressApplyConfiguration {
	host := Host(pe, cfg)
	spec := networkingv1ac.IngressSpec().
		WithRules(networkingv1ac.IngressRule().
			WithHost(host).
			WithHTTP(networkingv1ac.HTTPIngressRuleValue().
				WithPaths(networkingv1ac.HTTPIngressPath().
					WithPath("/").
					WithPathType(networkingv1.PathTypePrefix).
					WithBackend(networkingv1ac.IngressBackend().
						WithService(networkingv1ac.IngressServiceBackend().
							WithName(AppName).
							WithPort(networkingv1ac.ServiceBackendPort().WithName(httpPortName)))))))
	if cfg.IngressClassName != "" {
		spec.WithIngressClassName(cfg.IngressClassName)
	}

	ing := networkingv1ac.Ingress(AppName, NamespaceName(pe)).
		WithLabels(Labels(pe)).
		WithOwnerReferences(OwnerReference(pe))
	if cfg.ClusterIssuer != "" {
		ing.WithAnnotations(map[string]string{ClusterIssuerAnno: cfg.ClusterIssuer})
		spec.WithTLS(networkingv1ac.IngressTLS().WithHosts(host).WithSecretName(TLSSecretName))
	}
	return ing.WithSpec(spec)
}
