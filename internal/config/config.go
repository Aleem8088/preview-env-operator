// Package config holds the operator-wide settings that are passed as flags to
// the manager and consumed by the resource builders.
package config

import (
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// NamespacePrefix is prepended to the PreviewEnvironment name to form the
// namespace name. It is a constant (not a flag) because the CRD's CEL rules,
// the ValidatingAdmissionPolicy in config/policy and the RBAC all assume it.
const NamespacePrefix = "preview-"

// Config is the operator configuration.
type Config struct {
	// IngressDomain is the parent DNS zone; a preview named "foo" is served
	// at foo.<IngressDomain>.
	IngressDomain string
	// IngressClassName is set on every Ingress. Empty means the cluster default.
	IngressClassName string
	// IngressNamespace is the namespace the ingress controller runs in. The
	// allow-from-ingress NetworkPolicy admits traffic from it.
	IngressNamespace string
	// ClusterIssuer, when set, adds a cert-manager annotation and a TLS
	// section to each Ingress, and the status URL uses https.
	ClusterIssuer string
	// TeamClusterRole is the ClusterRole bound to spec.team in each preview
	// namespace. The operator must hold the "bind" verb on it.
	TeamClusterRole string
	// AllowPublicEgress adds an egress rule to the public internet (private
	// and link-local ranges stay blocked). Off by default.
	AllowPublicEgress bool
}

// Default returns the configuration used when no flags are given.
func Default() Config {
	return Config{
		IngressDomain:    "preview.localtest.me",
		IngressNamespace: "ingress-nginx",
		TeamClusterRole:  "preview-env-team",
	}
}

// Validate reports every problem with the configuration at once.
func (c Config) Validate() error {
	var errs []error
	if c.IngressDomain == "" {
		errs = append(errs, errors.New("ingress domain must not be empty"))
	} else if msgs := validation.IsDNS1123Subdomain(c.IngressDomain); len(msgs) > 0 {
		errs = append(errs, fmt.Errorf("ingress domain %q: %s", c.IngressDomain, strings.Join(msgs, "; ")))
	}
	if c.IngressClassName != "" {
		if msgs := validation.IsDNS1123Subdomain(c.IngressClassName); len(msgs) > 0 {
			errs = append(errs, fmt.Errorf("ingress class %q: %s", c.IngressClassName, strings.Join(msgs, "; ")))
		}
	}
	if msgs := validation.IsDNS1123Label(c.IngressNamespace); len(msgs) > 0 {
		errs = append(errs, fmt.Errorf("ingress namespace %q: %s", c.IngressNamespace, strings.Join(msgs, "; ")))
	}
	if c.ClusterIssuer != "" {
		if msgs := validation.IsDNS1123Subdomain(c.ClusterIssuer); len(msgs) > 0 {
			errs = append(errs, fmt.Errorf("cluster issuer %q: %s", c.ClusterIssuer, strings.Join(msgs, "; ")))
		}
	}
	if c.TeamClusterRole == "" {
		errs = append(errs, errors.New("team cluster role must not be empty"))
	}
	return errors.Join(errs...)
}
