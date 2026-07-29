// Package cli constructs platform-cli's Cobra command tree. Runtime adapters
// are injected in later Stage 4 phases; command construction itself has no I/O.
package cli

import (
	"errors"
	"fmt"
	"io"

	"github.com/chigaji/platform-cli/pkg/bootstrap"
	"github.com/chigaji/platform-cli/pkg/components"
	"github.com/chigaji/platform-cli/pkg/platformruntime"
	"github.com/spf13/cobra"
)

// ErrNotImplemented marks an operational command reserved for a later phase.
var ErrNotImplemented = errors.New("command is not implemented yet")

// BuildInfo is populated with linker flags for release builds.
type BuildInfo struct {
	Version string `json:"version" yaml:"version"`
	Commit  string `json:"commit" yaml:"commit"`
	Date    string `json:"date" yaml:"date"`
}

// Dependencies contains runtime use cases added phase by phase.
type Dependencies struct {
	Bootstrap  bootstrap.CommandRunner
	Components components.CommandRunner
	Platform   platformruntime.CommandRunner
}

// NewRootCommand returns a fully configured, side-effect-free Cobra tree.
func NewRootCommand(info BuildInfo) *cobra.Command {
	return NewRootCommandWithDependencies(info, Dependencies{})
}

// NewRootCommandWithDependencies constructs the CLI with injected use cases.
func NewRootCommandWithDependencies(info BuildInfo, deps Dependencies) *cobra.Command {
	opts := defaultGlobalOptions()

	root := &cobra.Command{
		Use:           "platform-cli",
		Short:         "Bootstrap and operate an on-prem code-to-pod platform",
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
			return opts.validate()
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true

	flags := root.PersistentFlags()
	flags.StringVar(&opts.Kubeconfig, "kubeconfig", "", "path to an existing cluster kubeconfig")
	flags.StringVar(&opts.Context, "context", "", "kubeconfig context to use")
	flags.StringVarP(&opts.Namespace, "namespace", "n", defaultNamespace, "platform control namespace")
	flags.StringVar(&opts.Config, "config", "", "path to a platform-cli configuration file")
	flags.BoolVar(&opts.DryRun, "dry-run", false, "show planned changes without applying them")
	flags.BoolVarP(&opts.Verbose, "verbose", "v", false, "enable verbose diagnostics without secret values")
	flags.DurationVar(&opts.Timeout, "timeout", opts.Timeout, "maximum command duration")
	flags.StringVarP(&opts.Output, "output", "o", opts.Output, "output format: table, json, or yaml")
	flags.StringSliceVar(&opts.Values, "values", nil, "component values override as component=path (repeatable)")
	flags.StringSliceVar(&opts.Set, "set", nil, "component value override as component.key=value (repeatable)")

	root.AddCommand(
		newVersionCommand(info, opts),
		newBootstrapCommand(opts, deps.Bootstrap),
		newInstallCommand(opts, deps.Components, deps.Platform),
		newOnboardCommand(opts, deps.Platform),
		newStatusCommand(opts, deps.Platform),
		newRolloutCommand(opts, deps.Platform),
		newSecretsCommand(opts, deps.Platform),
		newPolicyCommand(),
	)

	return root
}

// Execute runs root and writes one sanitized error. It returns an exit code so
// main remains testable and owns the sole os.Exit call.
func Execute(root *cobra.Command, stderr io.Writer) int {
	root.SetErr(stderr)
	if err := root.Execute(); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}

func notImplemented(command string) func(*cobra.Command, []string) error {
	return func(_ *cobra.Command, _ []string) error {
		return fmt.Errorf("%s: %w", command, ErrNotImplemented)
	}
}
