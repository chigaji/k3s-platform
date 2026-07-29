package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

func newVersionCommand(info BuildInfo, opts *GlobalOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print build version information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch opts.Output {
			case "json":
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(info)
			case "yaml":
				_, err := fmt.Fprintf(
					cmd.OutOrStdout(),
					"version: %s\ncommit: %s\ndate: %s\n",
					yamlScalar(info.Version), yamlScalar(info.Commit), yamlScalar(info.Date),
				)
				return err
			default:
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "platform-cli %s (commit %s, built %s)\n", info.Version, info.Commit, info.Date)
				return err
			}
		},
	}
}

func yamlScalar(value string) string {
	replacer := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n", "\r", "\\r")
	return "\"" + replacer.Replace(value) + "\""
}
