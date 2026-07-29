package platformruntime

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadConfigDurationsAndDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "platform.yaml")
	raw := []byte(`onboarding:
  giteaURL: https://gitea.example.com
  harborURL: https://harbor.example.com
  vaultAddress: https://vault.example.com
  webhookHost: hooks.example.com
  webhookTLSSecret: hooks-tls
  vaultTokenTTL: 45m
  vaultTokenMaxTTL: 3h
`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.tokenTTL != 45*time.Minute || c.tokenMaxTTL != 3*time.Hour {
		t.Fatalf("durations=%s/%s", c.tokenTTL, c.tokenMaxTTL)
	}
	if c.HarborStorageBytes != 10<<30 || c.HarborRetentionDays != 30 || c.ArgoCDNamespace != "argocd" {
		t.Fatalf("defaults=%#v", c)
	}
}

func TestLoadConfigRejectsUnknownField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "platform.yaml")
	if err := os.WriteFile(path, []byte("onboarding:\n  typo: value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err == nil {
		t.Fatal("unknown configuration field should fail")
	}
}
