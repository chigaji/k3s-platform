package platformruntime

import (
	"context"
	"testing"
)

func TestValidateRelativePath(t *testing.T) {
	for _, path := range []string{"database", "database/primary", "oauth/client-1"} {
		if err := validateRelativePath(path); err != nil {
			t.Errorf("validateRelativePath(%q) = %v", path, err)
		}
	}
	for _, path := range []string{"", "/database", "database/", "database//root", "database/../root", "Database", "database/_root", "database/-root"} {
		if err := validateRelativePath(path); err == nil {
			t.Errorf("validateRelativePath(%q) succeeded", path)
		}
	}
}

func TestRuntimeHarborCredentialUsesExplicitAdminEnvironment(t *testing.T) {
	t.Setenv("PLATFORM_CLI_HARBOR_ADMIN_USERNAME", "local-admin")
	t.Setenv("PLATFORM_CLI_HARBOR_ADMIN_PASSWORD", "test-password")
	credential, err := (runtimeHarborCredential{}).Credential(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer credential.Secret.Destroy()
	if credential.Username != "local-admin" || string(credential.Secret.Copy()) != "test-password" {
		t.Fatal("runtime did not use the explicit Harbor admin credential")
	}
}
