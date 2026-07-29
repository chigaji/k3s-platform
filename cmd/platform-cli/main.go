package main

import (
	"os"

	"github.com/chigaji/platform-cli/internal/cli"
	"github.com/chigaji/platform-cli/pkg/bootstrap"
	"github.com/chigaji/platform-cli/pkg/components"
	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"github.com/chigaji/platform-cli/pkg/platformruntime"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	terminal := bootstrap.NewTerminalIO()
	runner, err := bootstrap.NewRunner(k8sclient.NewFactory(), terminal)
	if err != nil {
		_, _ = os.Stderr.WriteString("Error: initialize bootstrap runner\n")
		os.Exit(1)
	}
	componentRunner, err := components.NewRunner(k8sclient.NewFactory())
	if err != nil {
		_, _ = os.Stderr.WriteString("Error: initialize component runner\n")
		os.Exit(1)
	}
	runner.SetFoundationInstaller(componentRunner)
	platformRunner, err := platformruntime.NewRunner(k8sclient.NewFactory())
	if err != nil {
		_, _ = os.Stderr.WriteString("Error: initialize platform runtime\n")
		os.Exit(1)
	}
	root := cli.NewRootCommandWithDependencies(
		cli.BuildInfo{Version: version, Commit: commit, Date: date},
		cli.Dependencies{Bootstrap: runner, Components: componentRunner, Platform: platformRunner},
	)
	os.Exit(cli.Execute(root, os.Stderr))
}
