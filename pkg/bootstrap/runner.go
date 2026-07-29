package bootstrap

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/pkg/k8sclient"
)

// CommandOptions contains non-sensitive bootstrap command configuration.
type CommandOptions struct {
	Kubernetes        k8sclient.Options
	Namespace         string
	Config            string
	Values            []string
	Set               []string
	VaultAddresses    []string
	VaultCACert       string
	GiteaURL          string
	GiteaCACert       string
	HarborURL         string
	HarborCACert      string
	HarborAdminUser   string
	AllowInsecureHTTP bool
	AllowSmallCluster bool
	DryRun            bool
	Timeout           time.Duration
	VaultInit         VaultInitOptions
}

// CommandResult is safe for table, JSON, and YAML output.
type CommandResult struct {
	ClusterUID string          `json:"clusterUID" yaml:"clusterUID"`
	DryRun     bool            `json:"dryRun" yaml:"dryRun"`
	Status     BootstrapStatus `json:"status" yaml:"status"`
	Message    string          `json:"message,omitempty" yaml:"message,omitempty"`
}

// CommandRunner is the CLI-facing bootstrap use case.
type CommandRunner interface {
	Bootstrap(ctx context.Context, opts CommandOptions) (CommandResult, error)
	Status(ctx context.Context, opts CommandOptions) (CommandResult, error)
	Unseal(ctx context.Context, opts CommandOptions) (CommandResult, error)
	Rotate(ctx context.Context, system string, opts CommandOptions) (CommandResult, error)
}

// Runner builds short-lived adapters for one command invocation.
type Runner struct {
	kubernetes k8sclient.Factory
	terminal   *TerminalIO
	foundation FoundationInstaller
}

// FoundationInstaller establishes the three APIs required by credential bootstrap.
type FoundationInstaller interface {
	InstallFoundations(context.Context, k8sclient.Options, string, string, bool, bool, time.Duration, []string, []string) (bool, error)
	FoundationsReady(context.Context, k8sclient.Options) (bool, error)
}

// NewRunner creates the production bootstrap command runner.
func NewRunner(kubernetes k8sclient.Factory, terminal *TerminalIO) (*Runner, error) {
	if kubernetes == nil || terminal == nil {
		return nil, fmt.Errorf("bootstrap runner dependencies must not be nil")
	}
	return &Runner{kubernetes: kubernetes, terminal: terminal}, nil
}

// SetFoundationInstaller wires Stage 4.3 foundation reconciliation before API bootstrap.
func (r *Runner) SetFoundationInstaller(installer FoundationInstaller) {
	r.foundation = installer
}

func (r *Runner) Bootstrap(ctx context.Context, opts CommandOptions) (CommandResult, error) {
	clusterUID, err := r.clusterPreflight(ctx, opts)
	if err != nil {
		return CommandResult{}, err
	}
	foundationReady := false
	if r.foundation != nil {
		complete, installErr := r.foundation.InstallFoundations(ctx, opts.Kubernetes, opts.Namespace, opts.Config, opts.DryRun, opts.AllowSmallCluster, opts.Timeout, opts.Values, opts.Set)
		if installErr != nil {
			return CommandResult{ClusterUID: clusterUID, DryRun: opts.DryRun, Message: "foundational component reconciliation did not complete"}, installErr
		}
		if !complete {
			return CommandResult{ClusterUID: clusterUID, DryRun: opts.DryRun}, fmt.Errorf("foundational components are not ready")
		}
		foundationReady = true
	}
	if opts.DryRun {
		if _, err := r.service(opts); err != nil {
			return CommandResult{}, err
		}
		return CommandResult{ClusterUID: clusterUID, DryRun: true, Message: "would initialize/configure Vault and mint scoped Gitea/Harbor credentials"}, nil
	}
	service, err := r.service(opts)
	if err != nil {
		return CommandResult{}, err
	}
	defer service.Destroy()
	if _, err := service.InitVault(ctx, opts.VaultInit); err != nil {
		return CommandResult{ClusterUID: clusterUID}, err
	}
	health, err := service.vault.Health(ctx)
	if err != nil {
		return CommandResult{ClusterUID: clusterUID}, err
	}
	status := BootstrapStatus{FoundationInstalled: foundationReady, VaultInitialized: health.Initialized, VaultSealed: health.Sealed}
	if health.Sealed {
		return CommandResult{
			ClusterUID: clusterUID, Status: status,
			Message: "Vault is initialized and sealed; three independent key holders must run platform-cli bootstrap vault-unseal",
		}, ErrVaultSealed
	}
	if _, err := service.BootstrapGitea(ctx); err != nil {
		return CommandResult{ClusterUID: clusterUID, Status: status}, err
	}
	if _, err := service.BootstrapHarbor(ctx); err != nil {
		return CommandResult{ClusterUID: clusterUID, Status: status}, err
	}
	if _, err := service.BootstrapSigning(ctx); err != nil {
		return CommandResult{ClusterUID: clusterUID, Status: status}, err
	}
	status, err = service.IsBootstrapped(ctx)
	status.FoundationInstalled = foundationReady
	status.Complete = status.Complete && foundationReady
	return CommandResult{ClusterUID: clusterUID, Status: status, Message: "credential bootstrap is complete"}, err
}

func (r *Runner) Status(ctx context.Context, opts CommandOptions) (CommandResult, error) {
	clusterUID, err := r.clusterPreflight(ctx, opts)
	if err != nil {
		return CommandResult{}, err
	}
	service, err := r.service(opts)
	if err != nil {
		return CommandResult{}, err
	}
	defer service.Destroy()
	status, err := service.IsBootstrapped(ctx)
	status.FoundationInstalled = false
	status.Complete = false
	if r.foundation != nil {
		ready, foundationErr := r.foundation.FoundationsReady(ctx, opts.Kubernetes)
		if foundationErr != nil {
			return CommandResult{ClusterUID: clusterUID, Status: status}, foundationErr
		}
		status.FoundationInstalled = ready
		status.Complete = ready && status.VaultConfigured && status.GiteaCredential && status.HarborCredential && status.SigningMaterial
	}
	return CommandResult{ClusterUID: clusterUID, Status: status}, err
}

func (r *Runner) Unseal(ctx context.Context, opts CommandOptions) (CommandResult, error) {
	clusterUID, err := r.clusterPreflight(ctx, opts)
	if err != nil {
		return CommandResult{}, err
	}
	if opts.DryRun {
		return CommandResult{ClusterUID: clusterUID, DryRun: true, Message: "would submit one operator-provided share to sealed Vault members"}, nil
	}
	service, err := r.service(opts)
	if err != nil {
		return CommandResult{}, err
	}
	defer service.Destroy()
	share, err := r.terminal.ReadUnsealShare(ctx)
	if err != nil {
		return CommandResult{}, err
	}
	seal, err := service.SubmitUnsealShare(ctx, share)
	status := BootstrapStatus{VaultInitialized: true, VaultSealed: seal.Sealed}
	message := fmt.Sprintf("Vault unseal progress %d/%d", seal.Progress, seal.Threshold)
	if !seal.Sealed {
		message = "Vault members are unsealed; rerun platform-cli bootstrap to finish credential handoff"
	}
	return CommandResult{ClusterUID: clusterUID, Status: status, Message: message}, err
}

func (r *Runner) Rotate(ctx context.Context, system string, opts CommandOptions) (CommandResult, error) {
	clusterUID, err := r.clusterPreflight(ctx, opts)
	if err != nil {
		return CommandResult{}, err
	}
	if opts.DryRun {
		return CommandResult{ClusterUID: clusterUID, DryRun: true, Message: "would rotate the " + system + " machine credential and atomically replace its Vault value"}, nil
	}
	service, err := r.service(opts)
	if err != nil {
		return CommandResult{}, err
	}
	defer service.Destroy()
	switch system {
	case "gitea":
		_, err = service.RotateGitea(ctx)
	case "harbor":
		_, err = service.RotateHarbor(ctx)
	default:
		return CommandResult{}, fmt.Errorf("unsupported machine credential %q", system)
	}
	if err != nil {
		return CommandResult{ClusterUID: clusterUID}, err
	}
	status, statusErr := service.IsBootstrapped(ctx)
	return CommandResult{ClusterUID: clusterUID, Status: status, Message: system + " machine credential rotated"}, statusErr
}

func (r *Runner) service(opts CommandOptions) (*Service, error) {
	if err := applyAddressDefaults(&opts); err != nil {
		return nil, err
	}
	vault, err := NewVaultAdapter(VaultAdapterConfig{
		Addresses: opts.VaultAddresses, CACert: opts.VaultCACert, Timeout: opts.Timeout,
		AllowInsecureHTTP: opts.AllowInsecureHTTP,
	})
	if err != nil {
		return nil, fmt.Errorf("configure Vault bootstrap client: %w", err)
	}
	gitea, err := NewGiteaBootstrapAdapter(GiteaBootstrapConfig{
		URL: opts.GiteaURL, CACert: opts.GiteaCACert, Timeout: opts.Timeout,
		AllowInsecureHTTP: opts.AllowInsecureHTTP,
	})
	if err != nil {
		return nil, fmt.Errorf("configure Gitea bootstrap client: %w", err)
	}
	harbor, err := NewHarborBootstrapAdapter(HarborBootstrapConfig{
		URL: opts.HarborURL, CACert: opts.HarborCACert, Timeout: opts.Timeout,
		AdminUsername: opts.HarborAdminUser, AllowInsecureHTTP: opts.AllowInsecureHTTP,
	})
	if err != nil {
		return nil, fmt.Errorf("configure Harbor bootstrap client: %w", err)
	}
	return NewService(Dependencies{
		Vault: vault, Store: vault, Gitea: gitea, Harbor: harbor,
		Credentials: r.terminal, Presenter: r.terminal,
	})
}

func (r *Runner) clusterPreflight(ctx context.Context, opts CommandOptions) (string, error) {
	clients, err := r.kubernetes.Build(ctx, opts.Kubernetes)
	if err != nil {
		return "", err
	}
	info, err := r.kubernetes.Preflight(ctx, clients)
	if err != nil {
		return "", err
	}
	return info.UID, nil
}

func applyAddressDefaults(opts *CommandOptions) error {
	if len(opts.VaultAddresses) == 0 || strings.TrimSpace(opts.VaultAddresses[0]) == "" {
		if address := os.Getenv("VAULT_ADDR"); address != "" {
			opts.VaultAddresses = []string{address}
		}
	}
	if opts.GiteaURL == "" {
		opts.GiteaURL = os.Getenv("PLATFORM_CLI_GITEA_URL")
	}
	if opts.HarborURL == "" {
		opts.HarborURL = os.Getenv("PLATFORM_CLI_HARBOR_URL")
	}
	if len(opts.VaultAddresses) == 0 || opts.VaultAddresses[0] == "" || opts.GiteaURL == "" || opts.HarborURL == "" {
		return fmt.Errorf("Vault, Gitea, and Harbor endpoints are required")
	}
	return nil
}
