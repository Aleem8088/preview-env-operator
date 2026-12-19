package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/Aleem8088/preview-env-operator/api/v1alpha1"
)

// TestCRDValidation exercises the OpenAPI and CEL rules in the generated CRD
// against a real API server. Creates are dry-run, so the controller never
// sees these objects.
func TestCRDValidation(t *testing.T) {
	requireEnvtest(t)

	tests := []struct {
		name    string
		mutate  func(*previewv1alpha1.PreviewEnvironment)
		wantErr string // empty means the object must be accepted
	}{
		{"valid", func(*previewv1alpha1.PreviewEnvironment) {}, ""},
		{"digest image", func(p *previewv1alpha1.PreviewEnvironment) {
			p.Spec.Image = "ghcr.io/acme/app@sha256:0c79d56aee561a1d81c63f00eee5fb5fe29279560cdc55e91425133104c7fbe6"
		}, ""},
		{"registry with port and tag", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Image = "localhost:5000/app:v1" }, ""},
		{"ttl at max", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.TTL = &metav1.Duration{Duration: 168 * time.Hour} }, ""},
		{"ttl too long", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.TTL = &metav1.Duration{Duration: 169 * time.Hour} }, "ttl must be at most 168h"},
		{"ttl too short", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.TTL = &metav1.Duration{Duration: 30 * time.Second} }, "ttl must be at least 1m"},
		{"unknown tier", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Tier = "xl" }, "Unsupported value"},
		{"untagged image", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Image = "nginx" }, "image must be pinned"},
		{"latest image", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Image = "nginx:latest" }, "image must be pinned"},
		{"registry port without tag", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Image = "localhost:5000/app" }, "image must be pinned"},
		{"name too long", func(p *previewv1alpha1.PreviewEnvironment) { p.Name = strings.Repeat("a", 56) }, "at most 55 characters"},
		{"bad repository", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Git.Repository = "not a repo" }, "spec.git.repository"},
		{"bad sha", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Git.SHA = "XYZ" }, "spec.git.sha"},
		{"bad env name", func(p *previewv1alpha1.PreviewEnvironment) {
			p.Spec.Env = []previewv1alpha1.EnvVar{{Name: "1BAD", Value: "x"}}
		}, "spec.env[0].name"},
		{"port out of range", func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Port = 70000 }, "spec.port"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pe := newPE("validation")
			tt.mutate(pe)
			err := k8sClient.Create(context.Background(), pe, client.DryRunAll)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("expected the object to be accepted, got: %v", err)
			case tt.wantErr != "" && err == nil:
				t.Fatalf("expected rejection containing %q, but it was accepted", tt.wantErr)
			case tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr):
				t.Fatalf("expected rejection containing %q, got: %v", tt.wantErr, err)
			}
		})
	}
}

func TestDefaultsAreApplied(t *testing.T) {
	requireEnvtest(t)
	pe := newPE("defaults")
	pe.Spec.TTL = nil
	if err := k8sClient.Create(context.Background(), pe, client.DryRunAll); err != nil {
		t.Fatal(err)
	}
	if pe.Spec.TTL.Duration != 24*time.Hour || pe.Spec.Tier != previewv1alpha1.TierSmall || pe.Spec.Port != 8080 {
		t.Errorf("defaults not applied: ttl=%s tier=%q port=%d", pe.Spec.TTL.Duration, pe.Spec.Tier, pe.Spec.Port)
	}
}

func TestTeamIsImmutable(t *testing.T) {
	requireEnvtest(t)
	ctx := context.Background()
	name := "immutable"
	if err := k8sClient.Create(ctx, newPE(name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteAndWait(t, name) })

	pe, err := getPE(name)
	if err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(pe.DeepCopy())
	pe.Spec.Team = "someone-else"
	err = k8sClient.Patch(ctx, pe, patch)
	if err == nil || !strings.Contains(err.Error(), "team is immutable") {
		t.Fatalf("expected immutability error, got %v", err)
	}
}
