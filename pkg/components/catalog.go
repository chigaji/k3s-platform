package components

// Distribution identifies an immutable upstream component distribution.
type Distribution struct {
	Name       Name
	Release    string
	Namespace  string
	Chart      string
	Repository string
	Version    string
	AppVersion string
	Digest     string
	ValuesFile string
	Kind       string
	Manifest   string
	Images     map[string]string
}

// PinnedDistributions is the audited release manifest used by production installs.
// Chart digests are checked after download; Tekton's upstream manifest uses its
// GitHub release asset digest.
var PinnedDistributions = []Distribution{
	{Name: Gitea, Release: "gitea", Namespace: "gitea", Chart: "gitea", Repository: "https://dl.gitea.com/charts", Version: "12.7.0", AppVersion: "1.27.0", Digest: "5881ef9c59400bee2d5547e77c4cd0efb925143c2f5d93fb4f38446db76b0167", ValuesFile: "gitea.yaml", Kind: "helm", Images: map[string]string{
		"docker.gitea.com/gitea:1.27.0-rootless": "414ba5b2b1163480e9ed4213a989cd798579cfa88582a2359303273009b2b852",
	}},
	{Name: Harbor, Release: "harbor", Namespace: "harbor", Chart: "harbor", Repository: "https://helm.goharbor.io", Version: "1.19.1", AppVersion: "2.15.1", Digest: "593f47e1ff6cdb58bd571708535ccef436f44ccf842c5f7925cd7b03e827edc1", ValuesFile: "harbor.yaml", Kind: "helm", Images: map[string]string{
		"docker.io/goharbor/harbor-core:v2.15.1":          "887a85b8ea98b76bfc9f715f1a0785bb99f9a1034241513902dd6e95be922a83",
		"docker.io/goharbor/harbor-db:v2.15.1":            "7944d8594a48a8d014e1fa440bc788348f2a779fa2c612ed6b79390cd767e6db",
		"docker.io/goharbor/harbor-jobservice:v2.15.1":    "0de4fd2ce3a02d3e6591b439e4674ea085885ddf43652b44004cc67eb19dba12",
		"docker.io/goharbor/harbor-portal:v2.15.1":        "ac55161c57a8351807adf8f8def264bdd52667c371d0436beefebdac4341c9e2",
		"docker.io/goharbor/harbor-registryctl:v2.15.1":   "554147a956989175f63f8d41573d716c6ddf6052acd1749c88c0f99ce6ee2bff",
		"docker.io/goharbor/nginx-photon:v2.15.1":         "1f9d06d040f2478f6cf7f6da0091877bf987a641810f4bfaadb2a87d73dbf4fb",
		"docker.io/goharbor/redis-photon:v2.15.1":         "5669d4828805d9ed0bbfc18c101c6ec82d26a13cb9242b48f6348a3e3b2e4cca",
		"docker.io/goharbor/registry-photon:v2.15.1":      "ebf0325c2661729dbb317cbf839608eb8b15cfa158911a94976f2c21563c466e",
		"docker.io/goharbor/trivy-adapter-photon:v2.15.1": "f0c52bed36c083ec4fded26cefab01e4cd58c9354c261cb3156c69f57bb50131",
	}},
	{Name: Vault, Release: "vault", Namespace: "vault", Chart: "vault", Repository: "https://helm.releases.hashicorp.com", Version: "0.34.0", AppVersion: "2.0.3", Digest: "a716f4fa8bb80e450ce7c0f9de7b475183c47437a162eee744cd40bf991244e9", ValuesFile: "vault.yaml", Kind: "helm", Images: map[string]string{
		"hashicorp/vault:2.0.3": "a296a888b118615dc01d5f1a6846e6d4a7277946caaed5b447008fff5fe06b54",
	}},
	{Name: ArgoCD, Release: "argocd", Namespace: "argocd", Chart: "argo-cd", Repository: "https://argoproj.github.io/argo-helm", Version: "10.2.1", AppVersion: "3.4.5", Digest: "27e930e366d22c999002008ad5ec7961bda00410a84287210d0fffbee8150885", ValuesFile: "argocd.yaml", Kind: "helm", Images: map[string]string{
		"quay.io/argoproj/argocd:v3.4.5":                       "224e454cfd8c1818fec3ed17b72b2034c9a3915fa819e1dcccafc753776d446a",
		"ecr-public.aws.com/docker/library/redis:8.2.3-alpine": "08ad0b1d280850169a790dba1393ff7a90aef951fc19632cf4d3ce4f78e679ba",
	}},
	{Name: ExternalSecret, Release: "external-secrets", Namespace: "external-secrets", Chart: "external-secrets", Repository: "https://external-secrets.io", Version: "2.8.0", AppVersion: "2.8.0", Digest: "251e4615013c6d2f9ade5cedf1cd8615613f286bfc381e44fb005f197e611ecd", ValuesFile: "external-secrets.yaml", Kind: "helm", Images: map[string]string{
		"ghcr.io/external-secrets/external-secrets:v2.8.0": "24c0dd3699e0988520afd2218612758cd97d1f702757b5b4fcf89adaa33ef679",
	}},
	{Name: Kyverno, Release: "kyverno", Namespace: "kyverno", Chart: "kyverno", Repository: "https://kyverno.github.io/kyverno", Version: "3.8.2", AppVersion: "1.18.2", Digest: "f4fc787cf1d6781eefb9e9b45837edcddcfae984c872888289914e97207cc5de", ValuesFile: "kyverno.yaml", Kind: "helm", Images: map[string]string{
		"ghcr.io/kyverno/readiness-checker:v1.18.2":            "4fb1870b1a4adfed0fa7a32b7c3bcaf736fb889c7e1947ee8b20710bc2f5a5ce",
		"reg.kyverno.io/kyverno/background-controller:v1.18.2": "d62566ce41bd0d4a32bf2cf44b9ebfc02c36374f821f83070890287f62f68671",
		"reg.kyverno.io/kyverno/cleanup-controller:v1.18.2":    "b0395d29ae332276e6910eb40418be9bc127c068d659f90aa1bcddd6be99ccb4",
		"reg.kyverno.io/kyverno/kyverno-cli:v1.18.2":           "7224ed05508c24419c3df98114c28ba682ad0a940dcdb7b9fdba0a4b6bf943cf",
		"reg.kyverno.io/kyverno/kyverno:v1.18.2":               "0a540e2ddf74d0d2d3d45f9ef248d7dbc96576accdbcc6a2dd7eaff9fea56504",
		"reg.kyverno.io/kyverno/kyvernopre:v1.18.2":            "cd8cb4a31d25b3992734fb8f24a90ef691c90ce49338c89bea96792160eacb98",
		"reg.kyverno.io/kyverno/reports-controller:v1.18.2":    "f09cf305170014e191b94e1c54f5be73163d8824eefad49349675c4efe43159a",
	}},
	{Name: ArgoRollouts, Release: "argo-rollouts", Namespace: "argo-rollouts", Chart: "argo-rollouts", Repository: "https://argoproj.github.io/argo-helm", Version: "2.41.1", AppVersion: "1.9.1", Digest: "ee4f2f7d848b5d675070fc6c3da55708507c4228da73eed22b4d7825edfccace", ValuesFile: "argorollouts.yaml", Kind: "helm", Images: map[string]string{
		"quay.io/argoproj/argo-rollouts:v1.9.1": "15c0d41f2c69a382d4399bcb28ed4f03ee9f58b56cfc9e6cd55bcbf0f311c06d",
	}},
	{Name: Tekton, Release: "tekton-operator", Namespace: "tekton-operator", Version: "0.80.0", AppVersion: "operator-0.80.0", Digest: "0d81ef2bdbc87486d144aa9e6559c53a63989b59cb875c437339d40770efce37", Kind: "manifest", Manifest: "https://github.com/tektoncd/operator/releases/download/v0.80.0/release.yaml"},
}

func distribution(name Name) (Distribution, bool) {
	for _, item := range PinnedDistributions {
		if item.Name == name {
			return item, true
		}
	}
	return Distribution{}, false
}
