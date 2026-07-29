package components

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

type installer struct {
	distribution Distribution
	dependencies []Name
	helm         HelmEngine
	manifest     ManifestEngine
}

func (i *installer) Name() Name { return i.distribution.Name }

func (i *installer) Dependencies() []Name {
	return append([]Name(nil), i.dependencies...)
}

func (i *installer) Install(ctx context.Context, opts InstallOptions) (InstallResult, error) {
	if i.distribution.Kind == "manifest" {
		return i.manifest.Apply(ctx, i.distribution, opts)
	}
	values, err := buildValues(i.distribution, opts.Values, opts.Set)
	if err != nil {
		return InstallResult{}, err
	}
	if err := validateFoundationValues(i.distribution.Name, values); err != nil {
		return InstallResult{}, err
	}
	return i.helm.Apply(ctx, i.distribution, values, opts)
}

func validateFoundationValues(name Name, values map[string]any) error {
	var path []string
	switch name {
	case Gitea:
		path = []string{"gitea", "admin", "existingSecret"}
	case Harbor:
		path = []string{"existingSecretAdminPassword"}
	default:
		return nil
	}
	value := any(values)
	for _, key := range path {
		current, ok := value.(map[string]any)
		if !ok {
			value = nil
			break
		}
		value = current[key]
	}
	if text, ok := value.(string); !ok || text == "" {
		return fmt.Errorf("%s install requires %s in a reviewed values file; insecure chart-default administrator credentials are refused", name, strings.Join(path, "."))
	}
	return nil
}

func (i *installer) Status(ctx context.Context) (Status, error) {
	if i.distribution.Kind == "manifest" {
		return i.manifest.Status(ctx, i.distribution)
	}
	return i.helm.Status(ctx, i.distribution)
}

func (i *installer) Uninstall(ctx context.Context, opts UninstallOptions) error {
	if i.distribution.Kind == "manifest" {
		return i.manifest.Uninstall(ctx, i.distribution, opts)
	}
	return i.helm.Uninstall(ctx, i.distribution, opts)
}

type registry struct{ installers map[Name]ComponentInstaller }

// NewRegistry creates all Stage 4.3 component installers.
func NewRegistry(helm HelmEngine, manifest ManifestEngine) (Registry, error) {
	return newRegistry(PinnedDistributions, helm, manifest)
}

func newRegistry(distributions []Distribution, helm HelmEngine, manifest ManifestEngine) (Registry, error) {
	if helm == nil || manifest == nil {
		return nil, fmt.Errorf("component engines must not be nil")
	}
	dependencies := map[Name][]Name{
		ExternalSecret: {Vault},
	}
	items := make(map[Name]ComponentInstaller, len(distributions))
	for _, dist := range distributions {
		items[dist.Name] = &installer{distribution: dist, dependencies: dependencies[dist.Name], helm: helm, manifest: manifest}
	}
	return &registry{installers: items}, nil
}

func (r *registry) Get(name Name) (ComponentInstaller, bool) {
	item, ok := r.installers[name]
	return item, ok
}

func (r *registry) All() []ComponentInstaller {
	items := make([]ComponentInstaller, 0, len(r.installers))
	for _, item := range r.installers {
		items = append(items, item)
	}
	sort.Slice(items, func(a, b int) bool { return items[a].Name() < items[b].Name() })
	return items
}
