package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Tier is the size class of a preview environment. It drives the replica
// count, the container resources, the ResourceQuota and the LimitRange.
// +kubebuilder:validation:Enum=small;medium;large
type Tier string

// The supported tiers. See internal/resources/tiers.go for their sizing.
const (
	TierSmall  Tier = "small"
	TierMedium Tier = "medium"
	TierLarge  Tier = "large"
)

// Phase is a coarse, human-friendly summary of the environment state.
// Automation should prefer the Ready condition.
// +kubebuilder:validation:Enum=Pending;Provisioning;Ready;Failed;Terminating
type Phase string

// The phases a PreviewEnvironment moves through.
const (
	PhasePending      Phase = "Pending"
	PhaseProvisioning Phase = "Provisioning"
	PhaseReady        Phase = "Ready"
	PhaseFailed       Phase = "Failed"
	PhaseTerminating  Phase = "Terminating"
)

// Condition types and reasons used in .status.conditions.
const (
	ConditionReady = "Ready"

	ReasonProvisioned         = "Provisioned"
	ReasonWaitingForRollout   = "WaitingForRollout"
	ReasonApplyFailed         = "ApplyFailed"
	ReasonNamespaceConflict   = "NamespaceConflict"
	ReasonWaitingForNamespace = "WaitingForNamespaceCleanup"
	ReasonExpired             = "Expired"
	ReasonDeleting            = "Deleting"
)

// GitSource describes where the code running in the preview came from. It is
// recorded on the namespace and the pod template so that anyone looking at
// the cluster can trace a workload back to a pull request.
type GitSource struct {
	// Repository in owner/name form, e.g. "acme/checkout".
	// +kubebuilder:validation:MaxLength=200
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`
	Repository string `json:"repository"`

	// Ref is the branch or tag the preview was built from.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	Ref string `json:"ref"`

	// SHA is the commit the image was built from.
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{7,40}$`
	SHA string `json:"sha,omitempty"`

	// PullRequest is the pull request number, if any.
	// +optional
	// +kubebuilder:validation:Minimum=1
	PullRequest int64 `json:"pullRequest,omitempty"`
}

// EnvVar is a plain name/value environment variable. Secret references are
// deliberately not supported: preview environments run untrusted PR code.
type EnvVar struct {
	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name"`
	// +kubebuilder:validation:MaxLength=4096
	// +optional
	Value string `json:"value,omitempty"`
}

// PreviewEnvironmentSpec is the desired state of a PreviewEnvironment.
type PreviewEnvironmentSpec struct {
	// Team that owns the preview. It is bound as a Group subject to the
	// team ClusterRole inside the preview namespace. Immutable.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9][A-Za-z0-9:._@/-]*$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="team is immutable"
	Team string `json:"team"`

	// RequestedBy is free text identifying who or what asked for the preview,
	// e.g. a GitHub login or a CI run URL. Informational only.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	RequestedBy string `json:"requestedBy,omitempty"`

	// Git describes the source of the image.
	Git GitSource `json:"git"`

	// Image is the container image to run. It must be pinned to a tag other
	// than "latest" or to a digest so that a preview is reproducible.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:XValidation:rule="self.contains('@sha256:') || (self.matches(':[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$') && !self.endsWith(':latest'))",message="image must be pinned to a digest or to a tag other than latest"
	Image string `json:"image"`

	// Port the container listens on. The Service and Ingress route to it.
	// +kubebuilder:default=8080
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`

	// ReadinessPath, if set, adds an HTTP readiness probe on this path.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^/[A-Za-z0-9/._~%!$&'()*+,;=:@-]*$`
	ReadinessPath string `json:"readinessPath,omitempty"`

	// TTL is how long the environment lives, counted from the creation of
	// this object. It can be raised later to extend the preview. When it
	// elapses the operator deletes the PreviewEnvironment and everything in it.
	// +kubebuilder:default="24h"
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=16
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m')",message="ttl must be at least 1m"
	// +kubebuilder:validation:XValidation:rule="duration(self) <= duration('168h')",message="ttl must be at most 168h (7 days)"
	// +optional
	TTL *metav1.Duration `json:"ttl,omitempty"`

	// Tier selects the resource envelope of the preview.
	// +kubebuilder:default=small
	// +optional
	Tier Tier `json:"tier,omitempty"`

	// Env is passed to the container as-is.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	Env []EnvVar `json:"env,omitempty"`
}

// PreviewEnvironmentStatus is the observed state of a PreviewEnvironment.
type PreviewEnvironmentStatus struct {
	// Phase is a one-word summary. Use the Ready condition for automation.
	// +optional
	Phase Phase `json:"phase,omitempty"`

	// Namespace holding the preview's resources.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// URL the preview is reachable at once Ready.
	// +optional
	URL string `json:"url,omitempty"`

	// ExpiresAt is creationTimestamp + spec.ttl.
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`

	// ObservedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// PreviewEnvironment is a short-lived environment for one pull request.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=pe;preview
// +kubebuilder:printcolumn:name="Team",type=string,JSONPath=`.spec.team`
// +kubebuilder:printcolumn:name="Tier",type=string,JSONPath=`.spec.tier`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.url`
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=`.status.expiresAt`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 55",message="metadata.name must be at most 55 characters so that the preview- namespace fits in 63"
// +kubebuilder:validation:XValidation:rule="self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="metadata.name must be a DNS label (lowercase alphanumerics and '-', no dots)"
type PreviewEnvironment struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PreviewEnvironmentSpec   `json:"spec"`
	Status PreviewEnvironmentStatus `json:"status,omitempty"`
}

// PreviewEnvironmentList contains a list of PreviewEnvironment.
//
// +kubebuilder:object:root=true
type PreviewEnvironmentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PreviewEnvironment `json:"items"`
}
