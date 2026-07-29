package bootstrap

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"golang.org/x/term"

	"github.com/chigaji/platform-cli/internal/secret"
)

const vaultDisplayAcknowledgement = "DISPLAY VAULT RECOVERY MATERIAL"

// TerminalIO reads secrets without echo and owns Vault's guarded one-time
// material display. It writes directly to /dev/tty rather than stdout/stderr.
type TerminalIO struct {
	mu       sync.Mutex
	prepared *os.File
}

// NewTerminalIO creates the production credential source and presenter.
func NewTerminalIO() *TerminalIO { return &TerminalIO{} }

func (t *TerminalIO) GiteaAdminToken(ctx context.Context) (*secret.Value, error) {
	return t.fromEnvironmentOrPrompt(ctx, "PLATFORM_CLI_GITEA_ADMIN_TOKEN", "Gitea admin token: ")
}

func (t *TerminalIO) HarborAdminPassword(ctx context.Context) (*secret.Value, error) {
	return t.fromEnvironmentOrPrompt(ctx, "PLATFORM_CLI_HARBOR_ADMIN_PASSWORD", "Harbor admin password: ")
}

func (t *TerminalIO) VaultRootToken(ctx context.Context) (*secret.Value, error) {
	return t.fromEnvironmentOrPrompt(ctx, "PLATFORM_CLI_VAULT_TOKEN", "Vault root token (bootstrap only): ")
}

// ReadUnsealShare always uses a no-echo TTY. Unseal shares are never accepted
// through flags, command arguments, or environment variables.
func (t *TerminalIO) ReadUnsealShare(ctx context.Context) (*secret.Value, error) {
	return t.readPassword(ctx, "Vault unseal share: ")
}

func (t *TerminalIO) fromEnvironmentOrPrompt(ctx context.Context, name, prompt string) (*secret.Value, error) {
	if value, ok := os.LookupEnv(name); ok {
		if value == "" {
			return nil, fmt.Errorf("%s is set but empty", name)
		}
		_ = os.Unsetenv(name)
		return secret.New([]byte(value)), nil
	}
	return t.readPassword(ctx, prompt)
}

func (t *TerminalIO) readPassword(ctx context.Context, prompt string) (*secret.Value, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tty, err := openTTY()
	if err != nil {
		return nil, err
	}
	defer tty.Close()
	if _, err := io.WriteString(tty, prompt); err != nil {
		return nil, fmt.Errorf("write secret prompt: %w", err)
	}
	value, err := term.ReadPassword(int(tty.Fd()))
	_, _ = io.WriteString(tty, "\n")
	if err != nil {
		return nil, fmt.Errorf("read secret from terminal: %w", err)
	}
	if len(value) == 0 {
		return nil, fmt.Errorf("secret input must not be empty")
	}
	return secret.New(value), nil
}

// Prepare verifies a real terminal and requires the exact safety phrase before
// the irreversible init request. The same descriptor is retained for Display.
func (t *TerminalIO) Prepare(ctx context.Context, opts VaultInitOptions) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.prepared != nil {
		return fmt.Errorf("Vault material display is already prepared")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	tty, err := openTTY()
	if err != nil {
		return err
	}
	warning := fmt.Sprintf(`
WARNING: Vault initialization is irreversible.
This terminal will display %d key shares and one root token exactly once.
Pause terminal recording. Arrange secure handoff to %d independent key holders.
Nothing will be written to stdout, stderr, a file, Kubernetes, or logs.

Type %q to continue: `, opts.KeyShares, opts.KeyShares, vaultDisplayAcknowledgement)
	if _, err := io.WriteString(tty, warning); err != nil {
		tty.Close()
		return fmt.Errorf("write Vault initialization warning: %w", err)
	}
	line, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil {
		tty.Close()
		return fmt.Errorf("read Vault initialization acknowledgement: %w", err)
	}
	if strings.TrimSpace(line) != vaultDisplayAcknowledgement {
		tty.Close()
		return fmt.Errorf("Vault initialization cancelled: acknowledgement did not match")
	}
	t.prepared = tty
	return nil
}

// Display prints each share and the root token once, then closes the retained
// TTY descriptor. Callers destroy the source material immediately afterward.
func (t *TerminalIO) Display(_ context.Context, material *InitMaterial, metadata VaultInitMetadata) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.prepared == nil {
		return fmt.Errorf("Vault material display was not prepared")
	}
	tty := t.prepared
	t.prepared = nil
	defer tty.Close()
	label := "UNSEAL SHARE"
	if material.UsesRecovery {
		label = "RECOVERY SHARE"
	}
	if _, err := fmt.Fprintln(tty, "\n========== VAULT INITIALIZATION MATERIAL =========="); err != nil {
		return err
	}
	for index, value := range material.Shares {
		copy := value.Copy()
		_, err := fmt.Fprintf(tty, "--- %s %d OF %d (threshold %d) ---\n%s\n", label, index+1, len(material.Shares), metadata.KeyThreshold, copy)
		erase(copy)
		if err != nil {
			return fmt.Errorf("write Vault share %d: %w", index+1, err)
		}
	}
	root := material.RootToken.Copy()
	_, err := fmt.Fprintf(tty, "--- ROOT TOKEN (BREAK GLASS) ---\n%s\n", root)
	erase(root)
	if err != nil {
		return fmt.Errorf("write Vault root token: %w", err)
	}
	_, err = fmt.Fprintf(tty, "--- NON-SECRET INIT FINGERPRINT ---\n%s\n===================================================\nRecord the material now, then clear terminal scrollback. It cannot be displayed again.\n", metadata.Fingerprint)
	return err
}

func openTTY() (*os.File, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("an attached terminal is required: %w", err)
	}
	if !term.IsTerminal(int(tty.Fd())) {
		tty.Close()
		return nil, fmt.Errorf("/dev/tty is not an interactive terminal")
	}
	return tty, nil
}
