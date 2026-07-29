package onboarding

import (
	"context"
	"fmt"
	"github.com/chigaji/platform-cli/pkg/components"
)

// ComponentGate requires Kyverno and the platform policy bundle to be ready.
type ComponentGate struct{ Registry components.Registry }

func (g ComponentGate) CheckOnboarding(ctx context.Context) error {
	if g.Registry == nil {
		return fmt.Errorf("component registry is not configured")
	}
	for _, name := range []components.Name{components.Kyverno, components.Policies} {
		installer, ok := g.Registry.Get(name)
		if !ok {
			return fmt.Errorf("required component %q is not registered", name)
		}
		status, err := installer.Status(ctx)
		if err != nil {
			return fmt.Errorf("check required component %q", name)
		}
		if !status.Installed || !status.Ready {
			return fmt.Errorf("required component %q is not ready", name)
		}
	}
	return nil
}
