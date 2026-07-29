package bootstrap

import (
	"context"
	"os"
	"testing"
)

func TestTerminalIOReadsAndUnsetsEnvironmentCredential(t *testing.T) {
	t.Setenv("PLATFORM_CLI_GITEA_ADMIN_TOKEN", "admin-secret")
	terminal := NewTerminalIO()
	value, err := terminal.GiteaAdminToken(context.Background())
	if err != nil {
		t.Fatalf("GiteaAdminToken(): %v", err)
	}
	defer value.Destroy()
	copy := value.Copy()
	defer erase(copy)
	if string(copy) != "admin-secret" {
		t.Fatal("environment credential was not read")
	}
	if _, exists := os.LookupEnv("PLATFORM_CLI_GITEA_ADMIN_TOKEN"); exists {
		t.Fatal("credential remained in the child process environment")
	}
}

func TestTerminalIORejectsEmptyEnvironmentCredential(t *testing.T) {
	t.Setenv("PLATFORM_CLI_HARBOR_ADMIN_PASSWORD", "")
	terminal := NewTerminalIO()
	if _, err := terminal.HarborAdminPassword(context.Background()); err == nil {
		t.Fatal("empty environment credential was accepted")
	}
}
