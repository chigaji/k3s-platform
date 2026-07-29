package bootstrap

import (
	"context"
	"testing"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
)

func TestRunnerDryRunPerformsClusterPreflightWithoutAPIMutation(t *testing.T) {
	factory := &fakeKubernetesFactory{}
	runner, err := NewRunner(factory, NewTerminalIO())
	if err != nil {
		t.Fatalf("NewRunner(): %v", err)
	}
	result, err := runner.Bootstrap(context.Background(), CommandOptions{
		Kubernetes: k8sclient.Options{Kubeconfig: "/cluster"}, DryRun: true,
		VaultAddresses: []string{"http://vault.test"}, GiteaURL: "http://gitea.test", HarborURL: "http://harbor.test",
		AllowInsecureHTTP: true, VaultInit: VaultInitOptions{KeyShares: 5, KeyThreshold: 3},
	})
	if err != nil {
		t.Fatalf("Bootstrap(): %v", err)
	}
	if !result.DryRun || result.ClusterUID != "cluster-uid" || factory.buildCalls != 1 || factory.preflightCalls != 1 {
		t.Fatalf("result=%#v factory=%#v", result, factory)
	}
}

type fakeKubernetesFactory struct{ buildCalls, preflightCalls int }

func (f *fakeKubernetesFactory) Build(context.Context, k8sclient.Options) (*k8sclient.Clients, error) {
	f.buildCalls++
	return &k8sclient.Clients{}, nil
}
func (f *fakeKubernetesFactory) Preflight(context.Context, *k8sclient.Clients) (k8sclient.ClusterInfo, error) {
	f.preflightCalls++
	return k8sclient.ClusterInfo{UID: "cluster-uid"}, nil
}
