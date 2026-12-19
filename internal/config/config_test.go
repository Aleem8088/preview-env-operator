package config

import (
	"strings"
	"testing"
)

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatalf("default config invalid: %v", err)
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{"empty domain", func(c *Config) { c.IngressDomain = "" }, "ingress domain must not be empty"},
		{"bad domain", func(c *Config) { c.IngressDomain = "Not_A_Domain" }, "ingress domain"},
		{"bad class", func(c *Config) { c.IngressClassName = "UPPER" }, "ingress class"},
		{"bad ingress namespace", func(c *Config) { c.IngressNamespace = "a.b" }, "ingress namespace"},
		{"bad issuer", func(c *Config) { c.ClusterIssuer = "no spaces" }, "cluster issuer"},
		{"empty team role", func(c *Config) { c.TeamClusterRole = "" }, "team cluster role"},
		{"valid tls setup", func(c *Config) { c.ClusterIssuer = "letsencrypt-prod"; c.IngressClassName = "nginx" }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Default()
			tt.mutate(&c)
			err := c.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestValidateReportsAllErrors(t *testing.T) {
	c := Config{}
	err := c.Validate()
	if err == nil {
		t.Fatal("empty config must be invalid")
	}
	for _, want := range []string{"ingress domain", "ingress namespace", "team cluster role"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}
