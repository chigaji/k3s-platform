package k8sclient

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildMissingExplicitKubeconfigIsActionable(t *testing.T) {
	factory := &ClientFactory{}
	_, err := factory.Build(context.Background(), Options{Kubeconfig: filepath.Join(t.TempDir(), "missing")})
	if err == nil || !strings.Contains(err.Error(), "no reachable kubeconfig found") || !strings.Contains(err.Error(), "--kubeconfig") {
		t.Fatalf("Build() error = %v, want actionable kubeconfig error", err)
	}
}
