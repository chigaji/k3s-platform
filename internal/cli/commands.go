package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/chigaji/platform-cli/pkg/bootstrap"
	"github.com/chigaji/platform-cli/pkg/components"
	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"github.com/chigaji/platform-cli/pkg/onboarding"
	"github.com/chigaji/platform-cli/pkg/platformobjects"
	"github.com/chigaji/platform-cli/pkg/platformruntime"
	rolloutapi "github.com/chigaji/platform-cli/pkg/rollout"
	platformstatus "github.com/chigaji/platform-cli/pkg/status"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

type bootstrapFlags struct {
	vaultAddresses    []string
	vaultCACert       string
	giteaURL          string
	giteaCACert       string
	harborURL         string
	harborCACert      string
	harborAdminUser   string
	allowInsecureHTTP bool
	allowSmallCluster bool
	keyShares         int
	keyThreshold      int
}

func newBootstrapCommand(global *GlobalOptions, runner bootstrap.CommandRunner) *cobra.Command {
	flags := &bootstrapFlags{}
	var keyShares int
	var keyThreshold int

	cmd := &cobra.Command{
		Use:   "bootstrap",
		Short: "Establish initial platform trust",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runner == nil {
				return fmt.Errorf("bootstrap: %w", ErrNotImplemented)
			}
			flags.keyShares, flags.keyThreshold = keyShares, keyThreshold
			return runBootstrapCommand(cmd, global, func(ctx context.Context) (bootstrap.CommandResult, error) {
				return runner.Bootstrap(ctx, bootstrapOptions(global, flags))
			})
		},
	}
	cmd.Flags().IntVar(&keyShares, "key-shares", 5, "Vault Shamir key share count on first initialization")
	cmd.Flags().IntVar(&keyThreshold, "key-threshold", 3, "Vault Shamir unseal threshold on first initialization")
	persistent := cmd.PersistentFlags()
	persistent.StringSliceVar(&flags.vaultAddresses, "vault-address", nil, "Vault API/member address (repeatable; defaults to VAULT_ADDR)")
	persistent.StringVar(&flags.vaultCACert, "vault-ca-cert", "", "PEM CA certificate for Vault")
	persistent.StringVar(&flags.giteaURL, "gitea-url", "", "Gitea base URL (defaults to PLATFORM_CLI_GITEA_URL)")
	persistent.StringVar(&flags.giteaCACert, "gitea-ca-cert", "", "PEM CA certificate for Gitea")
	persistent.StringVar(&flags.harborURL, "harbor-url", "", "Harbor base URL (defaults to PLATFORM_CLI_HARBOR_URL)")
	persistent.StringVar(&flags.harborCACert, "harbor-ca-cert", "", "PEM CA certificate for Harbor")
	persistent.StringVar(&flags.harborAdminUser, "harbor-admin-user", "admin", "initial Harbor admin username")
	persistent.BoolVar(&flags.allowInsecureHTTP, "allow-insecure-http", false, "allow plain HTTP for development only")
	persistent.BoolVar(&flags.allowSmallCluster, "allow-small-cluster", false, "allow non-production installation with fewer than three schedulable nodes")

	cmd.AddCommand(
		newBootstrapStatusCommand(global, flags, runner),
		newVaultUnsealCommand(global, flags, runner),
		newRotateMachineCredentialsCommand(global, flags, runner),
	)
	return cmd
}

func newBootstrapStatusCommand(global *GlobalOptions, flags *bootstrapFlags, runner bootstrap.CommandRunner) *cobra.Command {
	return &cobra.Command{
		Use: "status", Short: "Show credential bootstrap state", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runner == nil {
				return fmt.Errorf("bootstrap status: %w", ErrNotImplemented)
			}
			return runBootstrapCommand(cmd, global, func(ctx context.Context) (bootstrap.CommandResult, error) {
				return runner.Status(ctx, bootstrapOptions(global, flags))
			})
		},
	}
}

func newVaultUnsealCommand(global *GlobalOptions, flags *bootstrapFlags, runner bootstrap.CommandRunner) *cobra.Command {
	return &cobra.Command{
		Use: "vault-unseal", Short: "Submit one Vault unseal share using a no-echo prompt", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runner == nil {
				return fmt.Errorf("bootstrap vault-unseal: %w", ErrNotImplemented)
			}
			return runBootstrapCommand(cmd, global, func(ctx context.Context) (bootstrap.CommandResult, error) {
				return runner.Unseal(ctx, bootstrapOptions(global, flags))
			})
		},
	}
}

func newRotateMachineCredentialsCommand(global *GlobalOptions, flags *bootstrapFlags, runner bootstrap.CommandRunner) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rotate-machine-credentials <gitea|harbor>",
		Short: "Rotate one platform machine credential",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "gitea" && args[0] != "harbor" {
				return fmt.Errorf("unsupported machine credential %q: must be gitea or harbor", args[0])
			}
			if runner == nil {
				return fmt.Errorf("bootstrap rotate-machine-credentials: %w", ErrNotImplemented)
			}
			return runBootstrapCommand(cmd, global, func(ctx context.Context) (bootstrap.CommandResult, error) {
				return runner.Rotate(ctx, args[0], bootstrapOptions(global, flags))
			})
		},
	}
	return cmd
}

func bootstrapOptions(global *GlobalOptions, flags *bootstrapFlags) bootstrap.CommandOptions {
	return bootstrap.CommandOptions{
		Kubernetes: k8sclient.Options{
			Kubeconfig: global.Kubeconfig, Context: global.Context,
			Timeout: global.Timeout, QPS: 20, Burst: 30,
		},
		Namespace: global.Namespace, Config: global.Config, Values: global.Values, Set: global.Set,
		VaultAddresses: flags.vaultAddresses, VaultCACert: flags.vaultCACert,
		GiteaURL: flags.giteaURL, GiteaCACert: flags.giteaCACert,
		HarborURL: flags.harborURL, HarborCACert: flags.harborCACert,
		HarborAdminUser: flags.harborAdminUser, AllowInsecureHTTP: flags.allowInsecureHTTP,
		AllowSmallCluster: flags.allowSmallCluster,
		DryRun:            global.DryRun, Timeout: global.Timeout,
		VaultInit: bootstrap.VaultInitOptions{KeyShares: flags.keyShares, KeyThreshold: flags.keyThreshold},
	}
}

func runBootstrapCommand(
	cmd *cobra.Command,
	global *GlobalOptions,
	run func(context.Context) (bootstrap.CommandResult, error),
) error {
	result, err := run(cmd.Context())
	if result.ClusterUID != "" || result.Message != "" || result.DryRun {
		if writeErr := writeBootstrapResult(cmd, global.Output, result); writeErr != nil {
			return writeErr
		}
	}
	return err
}

func writeBootstrapResult(cmd *cobra.Command, output string, result bootstrap.CommandResult) error {
	switch output {
	case "json":
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetIndent("", "  ")
		return encoder.Encode(result)
	case "yaml":
		encoded, err := yaml.Marshal(result)
		if err != nil {
			return fmt.Errorf("encode bootstrap result: %w", err)
		}
		_, err = cmd.OutOrStdout().Write(encoded)
		return err
	default:
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "CLUSTER\tFOUNDATION\tVAULT INIT\tVAULT SEALED\tGITEA\tHARBOR\tSIGNING\tCOMPLETE\n%s\t%t\t%t\t%t\t%t\t%t\t%t\t%t\n",
			result.ClusterUID, result.Status.FoundationInstalled, result.Status.VaultInitialized, result.Status.VaultSealed,
			result.Status.GiteaCredential, result.Status.HarborCredential, result.Status.SigningMaterial, result.Status.Complete)
		if err == nil && result.Message != "" {
			_, err = fmt.Fprintln(cmd.OutOrStdout(), result.Message)
		}
		return err
	}
}

func newInstallCommand(global *GlobalOptions, runner components.CommandRunner, platform platformruntime.CommandRunner) *cobra.Command {
	var failurePolicy string
	var concurrency int
	var allowSmallCluster bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install or upgrade platform components",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runInstall(cmd, global, runner, "all", components.FailurePolicy(failurePolicy), concurrency, allowSmallCluster)
		},
	}
	cmd.PersistentFlags().StringVar(&failurePolicy, "failure-policy", string(components.ContinueIndependent), "failure behavior: continue-independent or fail-fast")
	cmd.PersistentFlags().IntVar(&concurrency, "concurrency", 3, "maximum concurrent component reconciliations")
	cmd.PersistentFlags().BoolVar(&allowSmallCluster, "allow-small-cluster", false, "allow non-production installation with fewer than three schedulable nodes")
	for _, component := range []string{
		"all", "gitea", "harbor", "vault", "argocd", "tekton",
		"external-secrets", "kyverno", "argorollouts",
	} {
		target := component
		cmd.AddCommand(&cobra.Command{Use: target, Short: "Install or upgrade " + target, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return runInstall(cmd, global, runner, target, components.FailurePolicy(failurePolicy), concurrency, allowSmallCluster)
			}})
	}
	cmd.AddCommand(newInstallPoliciesCommand(global, platform))
	return cmd
}

func newInstallPoliciesCommand(global *GlobalOptions, runner platformruntime.CommandRunner) *cobra.Command {
	var mode string
	cmd := &cobra.Command{Use: "policies", Short: "Install platform policies", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if runner == nil {
			return fmt.Errorf("install policies: %w", ErrNotImplemented)
		}
		if mode != string(platformobjects.PolicyAudit) && mode != string(platformobjects.PolicyEnforce) {
			return fmt.Errorf("policy mode must be Audit or Enforce")
		}
		result, err := runner.InstallPolicies(cmd.Context(), platformruntime.PolicyOptions{Kubernetes: k8sclient.Options{Kubeconfig: global.Kubeconfig, Context: global.Context, Timeout: global.Timeout, QPS: 20, Burst: 30}, Config: global.Config, DryRun: global.DryRun, Mode: platformobjects.PolicyMode(mode)})
		if result.Name != "" {
			if writeErr := writePolicyResult(cmd, global.Output, result); writeErr != nil {
				return writeErr
			}
		}
		return err
	}}
	cmd.Flags().StringVar(&mode, "mode", string(platformobjects.PolicyAudit), "image verification mode: Audit or Enforce")
	return cmd
}

func writePolicyResult(cmd *cobra.Command, output string, result platformruntime.PolicyResult) error {
	switch output {
	case "json":
		return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
	case "yaml":
		raw, err := yaml.Marshal(result)
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(raw)
		return err
	default:
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "POLICY\tMODE\tCHANGED\tREADY\n%s\t%s\t%t\t%t\n", result.Name, result.Mode, result.Changed, result.Ready)
		return err
	}
}

func runInstall(cmd *cobra.Command, global *GlobalOptions, runner components.CommandRunner, target string, failurePolicy components.FailurePolicy, concurrency int, allowSmallCluster bool) error {
	if runner == nil {
		return fmt.Errorf("install %s: %w", target, ErrNotImplemented)
	}
	report, err := runner.Install(cmd.Context(), target, components.CommandOptions{
		Kubernetes: k8sclient.Options{Kubeconfig: global.Kubeconfig, Context: global.Context, Timeout: global.Timeout, QPS: 20, Burst: 30},
		Namespace:  global.Namespace, Config: global.Config, DryRun: global.DryRun, Timeout: global.Timeout, Values: global.Values, Set: global.Set,
		FailurePolicy: failurePolicy, Concurrency: concurrency,
		AllowSmallCluster: allowSmallCluster,
	})
	if report.ClusterUID != "" || len(report.Components) > 0 || report.DryRun {
		if writeErr := writeInstallReport(cmd, global.Output, report); writeErr != nil {
			return writeErr
		}
	}
	return err
}

func writeInstallReport(cmd *cobra.Command, output string, report components.InstallReport) error {
	switch output {
	case "json":
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	case "yaml":
		encoded, err := yaml.Marshal(report)
		if err != nil {
			return fmt.Errorf("encode install report: %w", err)
		}
		_, err = cmd.OutOrStdout().Write(encoded)
		return err
	default:
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "COMPONENT\tPHASE\tVERSION\tREADY\tREASON"); err != nil {
			return err
		}
		for _, item := range report.Components {
			version, ready := "", false
			if item.Result != nil {
				version, ready = item.Result.Version, item.Result.Ready
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%t\t%s\n", item.Name, item.Phase, version, ready, item.Reason); err != nil {
				return err
			}
		}
		return nil
	}
}

func newOnboardCommand(global *GlobalOptions, runner platformruntime.CommandRunner) *cobra.Command {
	var team string
	var members []string
	var resume bool
	var adopt bool

	cmd := &cobra.Command{
		Use:   "onboard <service>",
		Short: "Onboard or resume a service",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if runner == nil {
				return fmt.Errorf("onboard: %w", ErrNotImplemented)
			}
			result, err := runner.Onboard(cmd.Context(), platformruntime.CommandOptions{Kubernetes: k8sclient.Options{Kubeconfig: global.Kubeconfig, Context: global.Context, Timeout: global.Timeout, QPS: 20, Burst: 30}, Namespace: global.Namespace, Config: global.Config, Team: team, Service: args[0], Members: members, DryRun: global.DryRun, Resume: resume, Adopt: adopt, Timeout: global.Timeout})
			if result != nil {
				if writeErr := writeOnboardingState(cmd, global.Output, result); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Gitea organization/team tenant (required)")
	cmd.Flags().StringSliceVar(&members, "member", nil, "Gitea username to add to the service team (repeatable)")
	cmd.Flags().BoolVar(&resume, "resume", false, "resume durable onboarding state")
	cmd.Flags().BoolVar(&adopt, "adopt", false, "adopt exactly matching platform-marked resources")
	mustMarkRequired(cmd, "team")
	cmd.AddCommand(newOnboardCleanupCommand())
	return cmd
}

func writeOnboardingState(cmd *cobra.Command, output string, state *onboarding.OnboardingState) error {
	switch output {
	case "json":
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetIndent("", "  ")
		return encoder.Encode(state)
	case "yaml":
		raw, err := yaml.Marshal(state)
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(raw)
		return err
	default:
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "SERVICE\tTEAM\tPHASE\tGENERATION\n%s\t%s\t%s\t%d\n", state.Identity.Service, state.Identity.Team, state.Phase, state.Generation); err != nil {
			return err
		}
		for _, step := range state.Steps {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", step.Name, step.Status); err != nil {
				return err
			}
		}
		return nil
	}
}

func newOnboardCleanupCommand() *cobra.Command {
	var team string
	var confirmation string
	var includeData bool

	cmd := &cobra.Command{
		Use:   "cleanup <service>",
		Short: "Preview or clean up partial onboarding resources",
		Args:  cobra.ExactArgs(1),
		RunE:  notImplemented("onboard cleanup"),
	}
	cmd.Flags().StringVar(&team, "team", "", "service team (required)")
	cmd.Flags().StringVar(&confirmation, "confirm", "", "exact team/service confirmation for mutation")
	cmd.Flags().BoolVar(&includeData, "include-data", false, "include retained user data in the cleanup plan")
	mustMarkRequired(cmd, "team")
	return cmd
}

func newStatusCommand(global *GlobalOptions, runner platformruntime.CommandRunner) *cobra.Command {
	var team string
	cmd := &cobra.Command{
		Use:   "status [service]",
		Short: "Show cross-layer platform or service status",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if runner == nil {
				return fmt.Errorf("status: %w", ErrNotImplemented)
			}
			service := ""
			if len(args) == 1 {
				service = args[0]
				if team == "" {
					return fmt.Errorf("--team is required when requesting one service")
				}
			}
			result, err := runner.Status(cmd.Context(), platformruntime.StatusOptions{
				Kubernetes: platformKubernetesOptions(global), Namespace: global.Namespace,
				Config: global.Config, Team: team, Service: service,
			})
			if result.ClusterUID != "" {
				if writeErr := writePlatformStatus(cmd, global.Output, result); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "limit status to a service team")
	return cmd
}

func writePlatformStatus(cmd *cobra.Command, output string, result platformstatus.PlatformStatus) error {
	switch output {
	case "json":
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetIndent("", "  ")
		return encoder.Encode(result)
	case "yaml":
		raw, err := yaml.Marshal(result)
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(raw)
		return err
	default:
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "COMPONENT\tINSTALLED\tREADY\tVERSION\tREASON"); err != nil {
			return err
		}
		for _, component := range result.Components {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%t\t%t\t%s\t%s\n", component.Name, component.Installed, component.Ready, component.Version, component.Reason); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "SERVICE\tTEAM\tPHASE\tLAYER\tSTATUS\tREASON\tMESSAGE"); err != nil {
			return err
		}
		for _, service := range result.Services {
			layers := [][]platformstatus.Condition{service.Build, service.GitOps, service.Rollout, service.Runtime, service.Policy}
			for _, conditions := range layers {
				for _, condition := range conditions {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", service.Identity.Service, service.Identity.Team, service.Phase, condition.Type, condition.Status, condition.Reason, condition.Message); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
}

func newRolloutCommand(global *GlobalOptions, runner platformruntime.CommandRunner) *cobra.Command {
	cmd := &cobra.Command{Use: "rollout", Short: "Operate Argo Rollouts", Args: cobra.NoArgs}
	cmd.AddCommand(newRolloutActionCommand(global, runner, rolloutapi.Promote, "Promote a service rollout"))
	cmd.AddCommand(newRolloutActionCommand(global, runner, rolloutapi.Abort, "Abort a service rollout"))
	return cmd
}

func newRolloutActionCommand(global *GlobalOptions, runner platformruntime.CommandRunner, action rolloutapi.Action, short string) *cobra.Command {
	var team string
	cmd := &cobra.Command{
		Use:   string(action) + " <service>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if runner == nil {
				return fmt.Errorf("rollout %s: %w", action, ErrNotImplemented)
			}
			result, err := runner.Rollout(cmd.Context(), platformruntime.RolloutOptions{
				Kubernetes: platformKubernetesOptions(global), Namespace: global.Namespace,
				Team: team, Service: args[0], Action: action, DryRun: global.DryRun,
			})
			if result.Service != "" {
				if writeErr := writeRolloutResult(cmd, global.Output, result); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "service team (required)")
	mustMarkRequired(cmd, "team")
	return cmd
}

func writeRolloutResult(cmd *cobra.Command, output string, result rolloutapi.Result) error {
	return writeStructuredResult(cmd, output, result, "ACTION\tSERVICE\tTEAM\tNAMESPACE\tCHANGED\tDRY RUN\n%s\t%s\t%s\t%s\t%t\t%t\n", result.Action, result.Service, result.Team, result.Namespace, result.Changed, result.DryRun)
}

func newSecretsCommand(global *GlobalOptions, runner platformruntime.CommandRunner) *cobra.Command {
	cmd := &cobra.Command{Use: "secrets", Short: "Scaffold service secret paths and credentials", Args: cobra.NoArgs}
	cmd.AddCommand(newAddPathCommand(global, runner), newRotateServiceCredentialCommand())
	return cmd
}

func newAddPathCommand(global *GlobalOptions, runner platformruntime.CommandRunner) *cobra.Command {
	var team string
	var path string
	cmd := &cobra.Command{
		Use:   "add-path <service>",
		Short: "Scaffold a Vault path and policy without writing secret values",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if runner == nil {
				return fmt.Errorf("secrets add-path: %w", ErrNotImplemented)
			}
			result, err := runner.AddSecretPath(cmd.Context(), platformruntime.SecretPathOptions{
				Kubernetes: platformKubernetesOptions(global), Namespace: global.Namespace, Config: global.Config,
				Team: team, Service: args[0], Path: path, DryRun: global.DryRun,
			})
			if result.Path != "" {
				if writeErr := writeStructuredResult(cmd, global.Output, result, "SERVICE\tTEAM\tPATH\tPOLICY\tCHANGED\tDRY RUN\n%s\t%s\t%s\t%s\t%t\t%t\n", result.Service, result.Team, result.Path, result.Policy, result.Changed, result.DryRun); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "service team (required)")
	cmd.Flags().StringVar(&path, "path", "", "relative service secret path (required)")
	mustMarkRequired(cmd, "team")
	mustMarkRequired(cmd, "path")
	return cmd
}

func platformKubernetesOptions(global *GlobalOptions) k8sclient.Options {
	return k8sclient.Options{Kubeconfig: global.Kubeconfig, Context: global.Context, Timeout: global.Timeout, QPS: 20, Burst: 30}
}

func writeStructuredResult(cmd *cobra.Command, output string, value any, tableFormat string, tableValues ...any) error {
	switch output {
	case "json":
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetIndent("", "  ")
		return encoder.Encode(value)
	case "yaml":
		raw, err := yaml.Marshal(value)
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(raw)
		return err
	default:
		_, err := fmt.Fprintf(cmd.OutOrStdout(), tableFormat, tableValues...)
		return err
	}
}

func newRotateServiceCredentialCommand() *cobra.Command {
	var team string
	var credential string
	cmd := &cobra.Command{
		Use:   "rotate <service>",
		Short: "Rotate a generated service credential",
		Args:  cobra.ExactArgs(1),
		RunE:  notImplemented("secrets rotate"),
	}
	cmd.Flags().StringVar(&team, "team", "", "service team (required)")
	cmd.Flags().StringVar(&credential, "credential", "", "generated credential name (required)")
	mustMarkRequired(cmd, "team")
	mustMarkRequired(cmd, "credential")
	return cmd
}

func newPolicyCommand() *cobra.Command {
	policy := &cobra.Command{Use: "policy", Short: "Operate platform admission policies", Args: cobra.NoArgs}
	imageVerification := &cobra.Command{
		Use:   "image-verification",
		Short: "Inspect image-verification policy mode",
		Args:  cobra.NoArgs,
		RunE:  notImplemented("policy image-verification"),
	}
	imageVerification.AddCommand(
		leaf("audit", "Set image verification to Audit", cobra.NoArgs, "policy image-verification audit"),
		newEnforceImageVerificationCommand(),
	)
	policy.AddCommand(imageVerification)
	return policy
}

func newEnforceImageVerificationCommand() *cobra.Command {
	var team string
	var service string
	var all bool
	var setDefault bool

	cmd := &cobra.Command{
		Use:   "enforce",
		Short: "Enforce image verification for compliant namespaces",
		Args:  cobra.NoArgs,
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if all == (service != "") {
				return fmt.Errorf("specify exactly one of --all or --service")
			}
			if service != "" && team == "" {
				return fmt.Errorf("--team is required with --service")
			}
			if all && team != "" {
				return fmt.Errorf("--team cannot be used with --all")
			}
			return nil
		},
		RunE: notImplemented("policy image-verification enforce"),
	}
	cmd.Flags().StringVar(&service, "service", "", "enforce one service")
	cmd.Flags().StringVar(&team, "team", "", "team owning --service")
	cmd.Flags().BoolVar(&all, "all", false, "enforce every compliant managed service")
	cmd.Flags().BoolVar(&setDefault, "set-default", false, "make Enforce the default for future services")
	return cmd
}

func leaf(use, short string, args cobra.PositionalArgs, operation string) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: args, RunE: notImplemented(operation)}
}

func mustMarkRequired(cmd *cobra.Command, name string) {
	if err := cmd.MarkFlagRequired(name); err != nil {
		panic(fmt.Sprintf("mark required flag %s: %v", name, err))
	}
}
