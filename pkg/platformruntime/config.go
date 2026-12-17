package platformruntime

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chigaji/platform-cli/pkg/platformobjects"
	"sigs.k8s.io/yaml"
)

type runtimeConfig struct {
	GiteaURL             string                 `json:"giteaURL"`
	GiteaWorkloadURL     string                 `json:"giteaWorkloadURL"`
	GiteaCACert          string                 `json:"giteaCACert"`
	HarborURL            string                 `json:"harborURL"`
	HarborRegistryHost   string                 `json:"harborRegistryHost"`
	HarborCACert         string                 `json:"harborCACert"`
	VaultAddress         string                 `json:"vaultAddress"`
	VaultWorkloadAddress string                 `json:"vaultWorkloadAddress"`
	VaultCACert          string                 `json:"vaultCACert"`
	WorkloadCACert       string                 `json:"workloadCACert"`
	WebhookHost          string                 `json:"webhookHost"`
	WebhookTLSSecret     string                 `json:"webhookTLSSecret"`
	WebhookTLSIssuer     string                 `json:"webhookTLSIssuer"`
	WebhookTLSIssuerKind string                 `json:"webhookTLSIssuerKind"`
	IngressClassName     string                 `json:"ingressClassName"`
	IngressProvider      string                 `json:"ingressProvider"`
	IngressNamespace     string                 `json:"ingressNamespace"`
	TraefikNamespace     string                 `json:"traefikNamespace"`
	ArgoCDNamespace      string                 `json:"argocdNamespace"`
	AllowInsecureHTTP    bool                   `json:"allowInsecureHTTP"`
	Images               platformobjects.Images `json:"images"`
	HarborStorageBytes   int64                  `json:"harborStorageBytes"`
	HarborRetentionDays  int                    `json:"harborRetentionDays"`
	VaultTokenTTL        string                 `json:"vaultTokenTTL"`
	VaultTokenMaxTTL     string                 `json:"vaultTokenMaxTTL"`
	PipelineRunRetention int                    `json:"pipelineRunRetention"`
	PromotionRetries     int                    `json:"promotionRetries"`
	workloadCABundle     string
	tokenTTL             time.Duration
	tokenMaxTTL          time.Duration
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
	baseDir := filepath.Dir(path)
	for _, target := range []*string{&c.GiteaCACert, &c.HarborCACert, &c.VaultCACert, &c.WorkloadCACert} {
		if *target != "" && !filepath.IsAbs(*target) {
			*target = filepath.Join(baseDir, *target)
		}
	}
	if c.GiteaWorkloadURL == "" {
		c.GiteaWorkloadURL = c.GiteaURL
	}
	if c.VaultWorkloadAddress == "" {
		c.VaultWorkloadAddress = c.VaultAddress
	}
	if c.HarborRegistryHost == "" {
		u, _ := url.Parse(c.HarborURL)
		c.HarborRegistryHost = u.Host
	}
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
	if c.IngressNamespace == "" {
		c.IngressNamespace = c.TraefikNamespace
	}
	if c.ArgoCDNamespace == "" {
		c.ArgoCDNamespace = "argocd"
	}
	if c.IngressClassName == "" {
		c.IngressClassName = "traefik"
	}
	if c.IngressProvider == "" {
		c.IngressProvider = "traefik"
	}
	if c.IngressProvider != "traefik" && c.IngressProvider != "generic" {
		return runtimeConfig{}, fmt.Errorf("onboarding.ingressProvider must be traefik or generic")
	}
	if c.WebhookTLSIssuerKind == "" {
		c.WebhookTLSIssuerKind = "ClusterIssuer"
	}
	if c.WebhookTLSIssuerKind != "ClusterIssuer" && c.WebhookTLSIssuerKind != "Issuer" {
		return runtimeConfig{}, fmt.Errorf("onboarding.webhookTLSIssuerKind must be ClusterIssuer or Issuer")
	}
	if c.PipelineRunRetention <= 0 {
		c.PipelineRunRetention = 10
	}
	if c.PromotionRetries <= 0 {
		c.PromotionRetries = 3
	}
	for name, rawURL := range map[string]string{"giteaURL": c.GiteaURL, "giteaWorkloadURL": c.GiteaWorkloadURL, "harborURL": c.HarborURL, "vaultAddress": c.VaultAddress, "vaultWorkloadAddress": c.VaultWorkloadAddress} {
		u, parseErr := url.Parse(rawURL)
		if parseErr != nil || u.Host == "" || (u.Scheme != "https" && !(c.AllowInsecureHTTP && u.Scheme == "http")) {
			return runtimeConfig{}, fmt.Errorf("onboarding.%s must be an absolute HTTPS URL", name)
		}
	}
	if c.HarborRegistryHost == "" || strings.Contains(c.HarborRegistryHost, "://") || strings.ContainsAny(c.HarborRegistryHost, " /\t\r\n") {
		return runtimeConfig{}, fmt.Errorf("onboarding.harborRegistryHost must be a registry host without a URL scheme")
	}
	if c.WorkloadCACert != "" {
		bundle, readErr := os.ReadFile(c.WorkloadCACert)
		if readErr != nil {
			return runtimeConfig{}, fmt.Errorf("read onboarding.workloadCACert %q: %w", c.WorkloadCACert, readErr)
		}
		c.workloadCABundle = string(bundle)
	}
	return c, nil
}

func (c runtimeConfig) registryHost() string { return c.HarborRegistryHost }
