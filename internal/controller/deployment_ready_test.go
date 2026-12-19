package controller

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func TestDeploymentReady(t *testing.T) {
	dep := func(gen, observed int64, replicas int32, s appsv1.DeploymentStatus) *appsv1.Deployment {
		s.ObservedGeneration = observed
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Generation: gen},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(replicas)},
			Status:     s,
		}
	}
	tests := []struct {
		name      string
		d         *appsv1.Deployment
		wantReady bool
		wantMsg   string
	}{
		{"not observed", dep(2, 1, 1, appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}), false, "observe the latest spec"},
		{"updating", dep(1, 1, 3, appsv1.DeploymentStatus{Replicas: 3, UpdatedReplicas: 1, AvailableReplicas: 3}), false, "1 of 3 replicas updated"},
		{"old pods left", dep(1, 1, 2, appsv1.DeploymentStatus{Replicas: 3, UpdatedReplicas: 2, AvailableReplicas: 2}), false, "1 old replicas"},
		{"not available", dep(1, 1, 2, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 1}), false, "1 of 2 updated replicas available"},
		{"rolled out", dep(4, 4, 2, appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2}), true, "2 of 2 replicas available"},
		{"nil replicas defaults to one", &appsv1.Deployment{Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}}, true, "1 of 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ready, msg := DeploymentReady(tt.d)
			if ready != tt.wantReady || !strings.Contains(msg, tt.wantMsg) {
				t.Errorf("got (%v, %q), want (%v, ~%q)", ready, msg, tt.wantReady, tt.wantMsg)
			}
		})
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate short = %q", got)
	}
	long := strings.Repeat("x", 2000)
	got := truncate(long, 1024)
	if len(got) != 1024 || !strings.HasSuffix(got, "...") {
		t.Errorf("truncate long len=%d", len(got))
	}
}
