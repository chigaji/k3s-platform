package platformruntime

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/pkg/platformobjects"
	"sigs.k8s.io/yaml"
)

type runtimeConfig struct {
	GiteaURL            string                 `json:"giteaURL"`
	GiteaCACert         string                 `json:"giteaCACert"`
	HarborURL           string                 `json:"harborURL"`
	HarborCACert        string                 `json:"harborCACert"`
	VaultAddress        string                 `json:"vaultAddress"`
	VaultCACert         string                 `json:"vaultCACert"`
	WebhookHost         string                 `json:"webhookHost"`
	WebhookTLSSecret    string                 `json:"webhookTLSSecret"`
	TraefikNamespace    string                 `json:"traefikNamespace"`
	ArgoCDNamespace     string                 `json:"argocdNamespace"`
	AllowInsecureHTTP   bool                   `json:"allowInsecureHTTP"`
	Images              platformobjects.Images `json:"images"`
	HarborStorageBytes  int64                  `json:"harborStorageBytes"`
	HarborRetentionDays int                    `json:"harborRetentionDays"`
	VaultTokenTTL       string                 `json:"vaultTokenTTL"`
	VaultTokenMaxTTL    string                 `json:"vaultTokenMaxTTL"`
	tokenTTL            time.Duration
	tokenMaxTTL         time.Duration
}
type fileConfig struct {
	Values         map[string]string `json:"values"`
	Set            map[string]string `json:"set"`
	Repositories   map[string]string `json:"repositories"`
	TektonManifest string            `json:"tektonManifest"`
	Onboarding     runtimeConfig     `json:"onboarding"`
}

func loadConfig(path string) (runtimeConfig, error) {
	if strings.TrimSpace(path) == "" {
		return runtimeConfig{}, fmt.Errorf("--config is required for onboarding and policy installation")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return runtimeConfig{}, fmt.Errorf("read site config %q: %w", path, err)
	}
	var file fileConfig
	if err := yaml.UnmarshalStrict(raw, &file); err != nil {
		return runtimeConfig{}, fmt.Errorf("decode site config %q: %w", path, err)
	}
	c := file.Onboarding
	if c.HarborStorageBytes <= 0 {
		c.HarborStorageBytes = 10 << 30
	}
	if c.HarborRetentionDays <= 0 {
		c.HarborRetentionDays = 30
	}
	if c.VaultTokenTTL == "" {
		c.VaultTokenTTL = "1h"
	}
	if c.VaultTokenMaxTTL == "" {
		c.VaultTokenMaxTTL = "4h"
	}
	c.tokenTTL, err = time.ParseDuration(c.VaultTokenTTL)
	if err != nil || c.tokenTTL <= 0 {
		return runtimeConfig{}, fmt.Errorf("onboarding.vaultTokenTTL must be a positive duration")
	}
	c.tokenMaxTTL, err = time.ParseDuration(c.VaultTokenMaxTTL)
	if err != nil || c.tokenMaxTTL < c.tokenTTL {
		return runtimeConfig{}, fmt.Errorf("onboarding.vaultTokenMaxTTL must be at least vaultTokenTTL")
	}
	if c.TraefikNamespace == "" {
		c.TraefikNamespace = "kube-system"
	}
	if c.ArgoCDNamespace == "" {
		c.ArgoCDNamespace = "argocd"
	}
	for name, rawURL := range map[string]string{"giteaURL": c.GiteaURL, "harborURL": c.HarborURL, "vaultAddress": c.VaultAddress} {
		u, parseErr := url.Parse(rawURL)
		if parseErr != nil || u.Host == "" || (u.Scheme != "https" && !(c.AllowInsecureHTTP && u.Scheme == "http")) {
			return runtimeConfig{}, fmt.Errorf("onboarding.%s must be an absolute HTTPS URL", name)
		}
	}
	return c, nil
}

func (c runtimeConfig) registryHost() string { u, _ := url.Parse(c.HarborURL); return u.Host }
