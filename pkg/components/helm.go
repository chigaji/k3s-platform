package components

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/cli"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage/driver"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

// HelmEngine isolates Helm SDK types from the component lifecycle contract.
type HelmEngine interface {
	Apply(context.Context, Distribution, map[string]any, InstallOptions) (InstallResult, error)
	Status(context.Context, Distribution) (Status, error)
	Uninstall(context.Context, Distribution, UninstallOptions) error
}

// SDKHelmEngine executes pinned charts through Helm's Go SDK.
type SDKHelmEngine struct {
	kubernetes k8sclient.Options
}

func NewSDKHelmEngine(opts k8sclient.Options) *SDKHelmEngine {
	return &SDKHelmEngine{kubernetes: opts}
}

func (e *SDKHelmEngine) configuration(namespace string) (*action.Configuration, error) {
	flags := genericclioptions.NewConfigFlags(false)
	flags.KubeConfig = &e.kubernetes.Kubeconfig
	flags.Context = &e.kubernetes.Context
	flags.Namespace = &namespace
	config := new(action.Configuration)
	if err := config.Init(flags, namespace, os.Getenv("HELM_DRIVER"), func(string, ...any) {}); err != nil {
		return nil, fmt.Errorf("initialize Helm client: %w", err)
	}
	return config, nil
}

func (e *SDKHelmEngine) chart(dist Distribution) (string, error) {
	settings := cli.New()
	locate := action.ChartPathOptions{RepoURL: dist.Repository, Version: dist.Version}
	path, err := locate.LocateChart(dist.Chart, settings)
	if err != nil {
		return "", fmt.Errorf("locate pinned %s chart %s: %w", dist.Name, dist.Version, err)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open downloaded %s chart: %w", dist.Name, err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("hash downloaded %s chart: %w", dist.Name, err)
	}
	actual := fmt.Sprintf("%x", hash.Sum(nil))
	if actual != dist.Digest {
		return "", fmt.Errorf("pinned %s chart digest mismatch", dist.Name)
	}
	return path, nil
}

func (e *SDKHelmEngine) Apply(ctx context.Context, dist Distribution, values map[string]any, opts InstallOptions) (InstallResult, error) {
	config, err := e.configuration(dist.Namespace)
	if err != nil {
		return InstallResult{}, err
	}
	path, err := e.chart(dist)
	if err != nil {
		return InstallResult{}, err
	}
	chart, err := loader.Load(path)
	if err != nil {
		return InstallResult{}, fmt.Errorf("load pinned %s chart: %w", dist.Name, err)
	}
	current, err := action.NewGet(config).Run(dist.Release)
	if err != nil && !errors.Is(err, driver.ErrReleaseNotFound) {
		return InstallResult{}, fmt.Errorf("inspect Helm release %s: %w", dist.Release, err)
	}
	if current != nil && current.Chart != nil && current.Chart.Metadata != nil &&
		current.Chart.Metadata.Version == dist.Version && reflect.DeepEqual(current.Config, values) &&
		current.Info.Status == release.StatusDeployed && releaseContainsPins(current, dist.Images) {
		return InstallResult{Name: dist.Name, Changed: false, Version: dist.Version, Revision: current.Version,
			Namespace: dist.Namespace, Ready: true, ObservedAt: time.Now().UTC()}, nil
	}
	var installed *release.Release
	if current == nil || errors.Is(err, driver.ErrReleaseNotFound) {
		install := action.NewInstall(config)
		install.ReleaseName, install.Namespace = dist.Release, dist.Namespace
		install.CreateNamespace, install.Wait, install.Atomic = true, opts.Wait, opts.Atomic
		install.Timeout, install.DryRun = opts.Timeout, opts.DryRun
		install.PostRenderer = digestPostRenderer{pins: dist.Images}
		installed, err = install.RunWithContext(ctx, chart, values)
	} else {
		upgrade := action.NewUpgrade(config)
		upgrade.Namespace, upgrade.Wait, upgrade.Atomic = dist.Namespace, opts.Wait, opts.Atomic
		upgrade.Timeout, upgrade.DryRun = opts.Timeout, opts.DryRun
		upgrade.CleanupOnFail = true
		upgrade.PostRenderer = digestPostRenderer{pins: dist.Images}
		installed, err = upgrade.RunWithContext(ctx, dist.Release, chart, values)
	}
	if err != nil {
		return InstallResult{}, fmt.Errorf("reconcile Helm release %s: %w", dist.Release, err)
	}
	return InstallResult{Name: dist.Name, Changed: true, Version: dist.Version, Revision: installed.Version,
		Namespace: dist.Namespace, Ready: opts.DryRun || installed.Info.Status == release.StatusDeployed, ObservedAt: time.Now().UTC()}, nil
}

func releaseContainsPins(current *release.Release, pins map[string]string) bool {
	manifest := current.Manifest
	for _, hook := range current.Hooks {
		manifest += hook.Manifest
	}
	for _, digest := range pins {
		if !strings.Contains(manifest, "@sha256:"+digest) {
			return false
		}
	}
	return true
}

func (e *SDKHelmEngine) Status(_ context.Context, dist Distribution) (Status, error) {
	config, err := e.configuration(dist.Namespace)
	if err != nil {
		return Status{}, err
	}
	item, err := action.NewGet(config).Run(dist.Release)
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return Status{Name: dist.Name, ObservedAt: time.Now().UTC(), Reason: "Helm release not found"}, nil
	}
	if err != nil {
		return Status{}, fmt.Errorf("inspect Helm release %s: %w", dist.Release, err)
	}
	ready := item.Info.Status == release.StatusDeployed
	return Status{Name: dist.Name, Installed: true, Version: dist.Version, Revision: item.Version,
		Ready: ready, Reason: item.Info.Status.String(), ObservedAt: time.Now().UTC()}, nil
}

func (e *SDKHelmEngine) Uninstall(_ context.Context, dist Distribution, opts UninstallOptions) error {
	config, err := e.configuration(dist.Namespace)
	if err != nil {
		return err
	}
	uninstall := action.NewUninstall(config)
	uninstall.KeepHistory, uninstall.Timeout = opts.KeepHistory, opts.Timeout
	_, err = uninstall.Run(dist.Release)
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return nil
	}
	return err
}
