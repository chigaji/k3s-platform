package cli

import (
	"fmt"
	"strings"
	"time"
)

const defaultNamespace = "platform-system"

// GlobalOptions are shared by every platform-cli command.
type GlobalOptions struct {
	Kubeconfig string
	Context    string
	Namespace  string
	Config     string
	DryRun     bool
	Verbose    bool
	Timeout    time.Duration
	Output     string
	Values     []string
	Set        []string
}

func defaultGlobalOptions() *GlobalOptions {
	return &GlobalOptions{
		Namespace: defaultNamespace,
		Timeout:   15 * time.Minute,
		Output:    "table",
	}
}

func (o *GlobalOptions) validate() error {
	if strings.TrimSpace(o.Namespace) == "" {
		return fmt.Errorf("namespace must not be empty")
	}
	if o.Timeout <= 0 {
		return fmt.Errorf("timeout must be greater than zero")
	}
	switch o.Output {
	case "table", "json", "yaml":
	default:
		return fmt.Errorf("unsupported output %q: must be table, json, or yaml", o.Output)
	}
	for _, value := range o.Values {
		if err := validateAssignment("values", value); err != nil {
			return err
		}
	}
	for _, value := range o.Set {
		if err := validateAssignment("set", value); err != nil {
			return err
		}
	}
	return nil
}

func validateAssignment(flag, value string) error {
	key, assigned, ok := strings.Cut(value, "=")
	if !ok || strings.TrimSpace(key) == "" || strings.TrimSpace(assigned) == "" {
		return fmt.Errorf("invalid --%s value %q: expected key=value", flag, value)
	}
	return nil
}
