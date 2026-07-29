package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/chigaji/platform-cli/pkg/bootstrap"
	"github.com/chigaji/platform-cli/pkg/components"
	"github.com/chigaji/platform-cli/pkg/onboarding"
	"github.com/chigaji/platform-cli/pkg/platformruntime"
	rolloutapi "github.com/chigaji/platform-cli/pkg/rollout"
	platformstatus "github.com/chigaji/platform-cli/pkg/status"
)

func TestCommandTree(t *testing.T) {
	root := NewRootCommand(testBuildInfo())
	paths := []string{
		"version",
		"bootstrap",
		"bootstrap status",
		"bootstrap vault-unseal",
		"bootstrap rotate-machine-credentials",
		"install",
		"install all",
		"install gitea",
		"install harbor",
		"install vault",
		"install argocd",
		"install tekton",
		"install external-secrets",
		"install kyverno",
		"install argorollouts",
		"install policies",
		"onboard",
		"onboard cleanup",
		"status",
		"rollout promote",
		"rollout abort",
		"secrets add-path",
		"secrets rotate",
		"policy image-verification",
		"policy image-verification audit",
		"policy image-verification enforce",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			cmd, _, err := root.Find(strings.Fields(path))
			if err != nil {
				t.Fatalf("Find(%q): %v", path, err)
			}
			if cmd.CommandPath() != "platform-cli "+path {
				t.Fatalf("CommandPath() = %q, want %q", cmd.CommandPath(), "platform-cli "+path)
			}
		})
	}
}

func TestGlobalFlags(t *testing.T) {
	root := NewRootCommand(testBuildInfo())
	for _, name := range []string{
		"kubeconfig", "context", "namespace", "config", "dry-run", "verbose",
		"timeout", "output", "values", "set",
	} {
		if root.PersistentFlags().Lookup(name) == nil {
			t.Errorf("missing persistent flag --%s", name)
		}
	}
	if got := root.PersistentFlags().Lookup("namespace").DefValue; got != defaultNamespace {
		t.Errorf("namespace default = %q, want %q", got, defaultNamespace)
	}
	if root.PersistentFlags().Lookup("gitea-admin-token") != nil || root.PersistentFlags().Lookup("harbor-admin-password") != nil {
		t.Fatal("secret-valued command-line flag must not exist")
	}
}

func TestVersionOutput(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "table", args: []string{"version"}, want: "platform-cli v1.2.3 (commit abc123, built 2026-07-27)\n"},
		{name: "json", args: []string{"version", "--output", "json"}, want: "\"version\": \"v1.2.3\""},
		{name: "yaml", args: []string{"version", "--output", "yaml"}, want: "version: \"v1.2.3\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := NewRootCommand(testBuildInfo())
			stdout := new(bytes.Buffer)
			root.SetOut(stdout)
			root.SetArgs(tt.args)
			if err := root.Execute(); err != nil {
				t.Fatalf("Execute(): %v", err)
			}
			if !strings.Contains(stdout.String(), tt.want) {
				t.Fatalf("output = %q, want substring %q", stdout.String(), tt.want)
			}
		})
	}
}

func TestGlobalValidation(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "output", args: []string{"version", "--output", "xml"}, want: "unsupported output"},
		{name: "timeout", args: []string{"version", "--timeout", "0s"}, want: "timeout must be greater than zero"},
		{name: "values", args: []string{"version", "--values", "missing-assignment"}, want: "invalid --values value"},
		{name: "set", args: []string{"version", "--set", "key="}, want: "invalid --set value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := NewRootCommand(testBuildInfo())
			root.SetArgs(tt.args)
			err := root.Execute()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Execute() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestOperationalCommandIsExplicitlyUnimplemented(t *testing.T) {
	root := NewRootCommand(testBuildInfo())
	root.SetArgs([]string{"install", "all"})
	err := root.Execute()
	if !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("Execute() error = %v, want ErrNotImplemented", err)
	}
}

func TestRequiredTeamPrecedesOperationalHandler(t *testing.T) {
	root := NewRootCommand(testBuildInfo())
	root.SetArgs([]string{"onboard", "ledger"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "required flag(s) \"team\"") {
		t.Fatalf("Execute() error = %v, want required team error", err)
	}
}

type fakePlatformRunner struct{}

func (fakePlatformRunner) Onboard(_ context.Context, opts platformruntime.CommandOptions) (*onboarding.OnboardingState, error) {
	return &onboarding.OnboardingState{Identity: onboarding.ServiceIdentity{Team: opts.Team, Service: opts.Service}, Phase: onboarding.PhaseComplete, Generation: 5}, nil
}
func (fakePlatformRunner) InstallPolicies(context.Context, platformruntime.PolicyOptions) (platformruntime.PolicyResult, error) {
	return platformruntime.PolicyResult{Name: "platform-require-signed-images", Mode: "Audit", Ready: true}, nil
}
func (fakePlatformRunner) Status(context.Context, platformruntime.StatusOptions) (platformstatus.PlatformStatus, error) {
	return platformstatus.PlatformStatus{ClusterUID: "cluster-1"}, nil
}
func (fakePlatformRunner) Rollout(_ context.Context, opts platformruntime.RolloutOptions) (rolloutapi.Result, error) {
	return rolloutapi.Result{Action: opts.Action, Team: opts.Team, Service: opts.Service, Namespace: opts.Team + "-" + opts.Service, Changed: true, DryRun: opts.DryRun}, nil
}
func (fakePlatformRunner) AddSecretPath(_ context.Context, opts platformruntime.SecretPathOptions) (platformruntime.SecretPathResult, error) {
	return platformruntime.SecretPathResult{Team: opts.Team, Service: opts.Service, Path: "kv/teams/" + opts.Team + "/services/" + opts.Service + "/" + opts.Path, Policy: "svc-" + opts.Team + "-" + opts.Service + "-eso", Changed: true, DryRun: opts.DryRun}, nil
}

func TestOnboardAndPolicyCommandsUsePlatformRuntime(t *testing.T) {
	root := NewRootCommandWithDependencies(testBuildInfo(), Dependencies{Platform: fakePlatformRunner{}})
	out := new(bytes.Buffer)
	root.SetOut(out)
	root.SetArgs([]string{"onboard", "ledger", "--team", "payments", "--config", "site.yaml"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ledger\tpayments\tComplete") {
		t.Fatalf("output=%q", out.String())
	}
	root = NewRootCommandWithDependencies(testBuildInfo(), Dependencies{Platform: fakePlatformRunner{}})
	out.Reset()
	root.SetOut(out)
	root.SetArgs([]string{"install", "policies", "--config", "site.yaml"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "platform-require-signed-images\tAudit") {
		t.Fatalf("output=%q", out.String())
	}
}

func TestDayTwoCommandsUsePlatformRuntime(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{args: []string{"status", "--output", "json"}, want: `"clusterUID": "cluster-1"`},
		{args: []string{"rollout", "promote", "ledger", "--team", "payments", "--dry-run"}, want: "promote\tledger\tpayments\tpayments-ledger\ttrue\ttrue"},
		{args: []string{"secrets", "add-path", "ledger", "--team", "payments", "--path", "database"}, want: "kv/teams/payments/services/ledger/database"},
	}
	for _, tt := range tests {
		root := NewRootCommandWithDependencies(testBuildInfo(), Dependencies{Platform: fakePlatformRunner{}})
		out := new(bytes.Buffer)
		root.SetOut(out)
		root.SetArgs(tt.args)
		if err := root.Execute(); err != nil {
			t.Fatalf("Execute(%v): %v", tt.args, err)
		}
		if !strings.Contains(out.String(), tt.want) {
			t.Fatalf("Execute(%v) output=%q, want %q", tt.args, out.String(), tt.want)
		}
	}

	root := NewRootCommandWithDependencies(testBuildInfo(), Dependencies{Platform: fakePlatformRunner{}})
	root.SetArgs([]string{"status", "ledger"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--team is required") {
		t.Fatalf("status without team error = %v", err)
	}
}

func TestImageVerificationEnforceSelection(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "neither", args: []string{"policy", "image-verification", "enforce"}, want: "exactly one"},
		{name: "both", args: []string{"policy", "image-verification", "enforce", "--all", "--service", "ledger"}, want: "exactly one"},
		{name: "service missing team", args: []string{"policy", "image-verification", "enforce", "--service", "ledger"}, want: "--team is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := NewRootCommand(testBuildInfo())
			root.SetArgs(tt.args)
			err := root.Execute()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Execute() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestExecuteWritesOneError(t *testing.T) {
	root := NewRootCommand(testBuildInfo())
	root.SetArgs([]string{"install", "all"})
	stderr := new(bytes.Buffer)
	if code := Execute(root, stderr); code != 1 {
		t.Fatalf("Execute() code = %d, want 1", code)
	}
	if got := strings.Count(stderr.String(), "Error:"); got != 1 {
		t.Fatalf("stderr = %q, want exactly one error prefix", stderr.String())
	}
}

func testBuildInfo() BuildInfo {
	return BuildInfo{Version: "v1.2.3", Commit: "abc123", Date: "2026-07-27"}
}

func TestBootstrapCommandDispatchesSafeOptions(t *testing.T) {
	runner := &fakeBootstrapRunner{}
	root := NewRootCommandWithDependencies(testBuildInfo(), Dependencies{Bootstrap: runner})
	stdout := new(bytes.Buffer)
	root.SetOut(stdout)
	root.SetArgs([]string{
		"bootstrap", "--dry-run", "--kubeconfig", "/cluster/config",
		"--vault-address", "http://vault.test", "--gitea-url", "http://gitea.test",
		"--harbor-url", "http://harbor.test", "--allow-insecure-http",
		"--key-shares", "7", "--key-threshold", "4",
	})
	if err := root.Execute(); err != nil {
		t.Fatalf("Execute(): %v", err)
	}
	if runner.bootstrapCalls != 1 || !runner.options.DryRun || runner.options.Kubernetes.Kubeconfig != "/cluster/config" {
		t.Fatalf("runner calls/options = %d %#v", runner.bootstrapCalls, runner.options)
	}
	if runner.options.VaultInit.KeyShares != 7 || runner.options.VaultInit.KeyThreshold != 4 {
		t.Fatalf("Vault init options = %#v", runner.options.VaultInit)
	}
	if !strings.Contains(stdout.String(), "would bootstrap") {
		t.Fatalf("output = %q", stdout.String())
	}
}

func TestBootstrapHasNoSecretFlags(t *testing.T) {
	root := NewRootCommand(testBuildInfo())
	command, _, err := root.Find([]string{"bootstrap"})
	if err != nil {
		t.Fatalf("Find(): %v", err)
	}
	for _, name := range []string{"gitea-admin-token", "harbor-admin-password", "vault-root-token", "unseal-key"} {
		if command.Flags().Lookup(name) != nil || command.PersistentFlags().Lookup(name) != nil {
			t.Errorf("secret-valued flag --%s must not exist", name)
		}
	}
}

func TestInstallCommandDispatchesSchedulerOptions(t *testing.T) {
	runner := &fakeComponentRunner{}
	root := NewRootCommandWithDependencies(testBuildInfo(), Dependencies{Components: runner})
	stdout := new(bytes.Buffer)
	root.SetOut(stdout)
	root.SetArgs([]string{"install", "argocd", "--dry-run", "--failure-policy", "fail-fast", "--concurrency", "2", "--allow-small-cluster", "--output", "json", "--set", "argocd.controller.replicas=2"})
	if err := root.Execute(); err != nil {
		t.Fatalf("Execute(): %v", err)
	}
	if runner.calls != 1 || runner.target != "argocd" || runner.options.FailurePolicy != components.FailFast || runner.options.Concurrency != 2 {
		t.Fatalf("unexpected dispatch: %#v", runner)
	}
	if !runner.options.DryRun || !runner.options.AllowSmallCluster || len(runner.options.Set) != 1 {
		t.Fatalf("missing safe install options: %#v", runner.options)
	}
	if !strings.Contains(stdout.String(), `"clusterUID": "cluster"`) {
		t.Fatalf("output = %q", stdout.String())
	}
}

type fakeComponentRunner struct {
	calls   int
	target  string
	options components.CommandOptions
}

func (f *fakeComponentRunner) Install(_ context.Context, target string, opts components.CommandOptions) (components.InstallReport, error) {
	f.calls++
	f.target, f.options = target, opts
	return components.InstallReport{ClusterUID: "cluster", DryRun: opts.DryRun, Complete: true}, nil
}

type fakeBootstrapRunner struct {
	bootstrapCalls int
	options        bootstrap.CommandOptions
}

func (f *fakeBootstrapRunner) Bootstrap(_ context.Context, opts bootstrap.CommandOptions) (bootstrap.CommandResult, error) {
	f.bootstrapCalls++
	f.options = opts
	return bootstrap.CommandResult{ClusterUID: "cluster", DryRun: true, Message: "would bootstrap"}, nil
}
func (f *fakeBootstrapRunner) Status(context.Context, bootstrap.CommandOptions) (bootstrap.CommandResult, error) {
	return bootstrap.CommandResult{}, nil
}
func (f *fakeBootstrapRunner) Unseal(context.Context, bootstrap.CommandOptions) (bootstrap.CommandResult, error) {
	return bootstrap.CommandResult{}, nil
}
func (f *fakeBootstrapRunner) Rotate(context.Context, string, bootstrap.CommandOptions) (bootstrap.CommandResult, error) {
	return bootstrap.CommandResult{}, nil
}
