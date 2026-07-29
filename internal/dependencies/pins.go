//go:build dependency_pins

// Package dependencies pins construction-phase dependencies before their
// concrete adapters are added in Stage 4. The build tag keeps these imports out
// of production binaries while allowing `go mod tidy` to retain audited pins.
package dependencies

import (
	_ "code.gitea.io/sdk/gitea"
	_ "github.com/hashicorp/vault/api"
	_ "github.com/spf13/cobra"
	_ "golang.org/x/sync/errgroup"
	_ "helm.sh/helm/v3/pkg/action"
)
