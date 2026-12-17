package platformobjects

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/chigaji/platform-cli/pkg/giteaapi"
	"github.com/chigaji/platform-cli/pkg/k8sclient"
	"github.com/chigaji/platform-cli/pkg/onboarding"
	"github.com/chigaji/platform-cli/pkg/vaultapi"
)

type TektonClient struct {
	config Config
	gitea  giteaapi.Client
}

func NewTektonClient(config Config, gitea giteaapi.Client) (*TektonClient, error) {
	if config.TraefikNamespace == "" {
		config.TraefikNamespace = "kube-system"
	}
	if config.IngressNamespace == "" {
		config.IngressNamespace = config.TraefikNamespace
	}
	if config.ArgoCDNamespace == "" {
		config.ArgoCDNamespace = "argocd"
	}
	if config.IngressClassName == "" {
		config.IngressClassName = "traefik"
	}
	if config.IngressProvider == "" {
		config.IngressProvider = "traefik"
	}
	if config.WebhookTLSIssuerKind == "" {
		config.WebhookTLSIssuerKind = "ClusterIssuer"
	}
	if config.PipelineRunRetention <= 0 {
		config.PipelineRunRetention = 10
	}
	if config.PromotionRetries <= 0 {
		config.PromotionRetries = 3
	}
	if err := config.validateTekton(); err != nil {
		return nil, err
	}
	if gitea == nil {
		return nil, fmt.Errorf("Gitea client is required")
	}
	return &TektonClient{config: config, gitea: gitea}, nil
}

func (c *TektonClient) webhook(svc onboarding.ServiceSpec) giteaapi.WebhookSpec {
	return giteaapi.WebhookSpec{
		Organization: svc.Identity.Team,
		Repository:   svc.Repositories.AppName,
		TargetURL:    "https://" + c.config.WebhookHost + "/hooks/" + svc.Identity.Team + "/" + svc.Identity.Service,
		SecretRef:    vaultapi.SecretRef{Mount: "kv", Path: "platform-cli/services/" + svc.Identity.Team + "/" + svc.Identity.Service + "/webhook", Keys: []string{"hmac"}},
		Events:       []string{"push"},
		Active:       true,
	}
}

func (c *TektonClient) Apply(ctx context.Context, svc onboarding.ServiceSpec, state *onboarding.OnboardingState) (onboarding.StepResult, error) {
	objects := c.objects(svc, state)
	if err := c.config.Applier.Apply(ctx, objects); err != nil {
		return onboarding.StepResult{}, err
	}
	hook, err := c.gitea.EnsureWebhook(ctx, c.webhook(svc))
	if err != nil {
		return onboarding.StepResult{}, err
	}
	result := resourceResult(objects, state.Generation)
	result.Resources["gitea/webhook"] = onboarding.ResourceRef{System: "gitea", Kind: "Webhook", Name: hook.Name, ID: fmt.Sprint(hook.ID)}
	result.Metadata = map[string]string{"webhookURL": c.webhook(svc).TargetURL, "pipelineRunIdentity": "pr-<full-commit-sha>"}
	return result, nil
}

func (c *TektonClient) Inspect(ctx context.Context, svc onboarding.ServiceSpec, state *onboarding.OnboardingState) (onboarding.Completion, error) {
	objects := c.objects(svc, state)
	got, err := c.config.Applier.Inspect(ctx, objects)
	if err != nil {
		return onboarding.Completion{}, err
	}
	if got.Conflict || !got.Complete {
		return onboarding.Completion{Exists: got.Exists, Conflict: got.Conflict, Reason: got.Reason}, nil
	}
	hook, err := c.gitea.InspectWebhook(ctx, c.webhook(svc))
	if err != nil {
		return onboarding.Completion{}, err
	}
	if hook.Conflict || !hook.Complete {
		return onboarding.Completion{Exists: got.Exists || hook.Exists, Conflict: hook.Conflict, Reason: hook.Reason}, nil
	}
	result := resourceResult(objects, state.Generation)
	result.Metadata = map[string]string{"webhookURL": c.webhook(svc).TargetURL, "pipelineRunIdentity": "pr-<full-commit-sha>"}
	return onboarding.Completion{Complete: true, Exists: true, Result: result}, nil
}

func (c *TektonClient) Delete(ctx context.Context, svc onboarding.ServiceSpec, state *onboarding.OnboardingState) error {
	if err := c.gitea.DeleteWebhook(ctx, c.webhook(svc)); err != nil {
		return err
	}
	return c.config.Applier.Delete(ctx, c.objects(svc, state))
}

func (c *TektonClient) objects(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) []k8sclient.ManagedObject {
	ns, name := svc.Deployment.Namespace, svc.Identity.Service
	l := labels(svc, state)
	pipelineSA, eventSA := name+"-pipeline", name+"-eventlistener"
	pipelineRole := "svc-" + svc.Identity.Team + "-" + name + "-pipeline"
	eventClusterRole := "svc-" + svc.Identity.Team + "-" + name + "-eventlistener-cluster"
	namespace := object(gvrNamespaces, "v1", "Namespace", "", ns, l, nil)
	namespace.Object.SetAnnotations(map[string]string{
		"operator.tekton.dev/prune.resources":          "taskrun,pipelinerun",
		"operator.tekton.dev/prune.keep":               strconv.Itoa(c.config.PipelineRunRetention),
		"operator.tekton.dev/prune.prune-per-resource": "true",
	})
	items := []k8sclient.ManagedObject{
		namespace,
		object(gvrServiceAccounts, "v1", "ServiceAccount", ns, svc.Secrets.ServiceAccount, l, nil),
		object(gvrServiceAccounts, "v1", "ServiceAccount", ns, pipelineSA, l, nil),
		object(gvrServiceAccounts, "v1", "ServiceAccount", ns, eventSA, l, nil),
		objectWithFields(gvrRoles, "rbac.authorization.k8s.io/v1", "Role", ns, name+"-eventlistener", l, map[string]any{"rules": []any{
			map[string]any{"apiGroups": []any{"triggers.tekton.dev"}, "resources": []any{"eventlisteners", "triggerbindings", "interceptors", "triggertemplates", "triggers"}, "verbs": []any{"get", "list", "watch"}},
			map[string]any{"apiGroups": []any{"tekton.dev"}, "resources": []any{"pipelineruns", "pipelineresources", "taskruns"}, "verbs": []any{"create"}},
			map[string]any{"apiGroups": []any{""}, "resources": []any{"configmaps"}, "verbs": []any{"get", "list", "watch"}},
			map[string]any{"apiGroups": []any{""}, "resources": []any{"serviceaccounts"}, "resourceNames": []any{pipelineSA}, "verbs": []any{"impersonate"}},
			map[string]any{"apiGroups": []any{""}, "resources": []any{"events"}, "verbs": []any{"create", "patch"}},
		}}),
		objectWithFields(gvrRoleBindings, "rbac.authorization.k8s.io/v1", "RoleBinding", ns, name+"-eventlistener", l, map[string]any{"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name + "-eventlistener"}, "subjects": []any{map[string]any{"kind": "ServiceAccount", "name": eventSA, "namespace": ns}}}),
		objectWithFields(gvrClusterRoles, "rbac.authorization.k8s.io/v1", "ClusterRole", "", eventClusterRole, l, map[string]any{"rules": []any{map[string]any{"apiGroups": []any{"triggers.tekton.dev"}, "resources": []any{"clustertriggerbindings", "clusterinterceptors"}, "verbs": []any{"get", "list", "watch"}}}}),
		objectWithFields(gvrClusterRoleBindings, "rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", eventClusterRole, l, map[string]any{"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": eventClusterRole}, "subjects": []any{map[string]any{"kind": "ServiceAccount", "name": eventSA, "namespace": ns}}}),
		objectWithFields(gvrRoles, "rbac.authorization.k8s.io/v1", "Role", ns, "kyverno-harbor-reader", l, map[string]any{"rules": []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"secrets"}, "resourceNames": []any{"harbor-pull"}, "verbs": []any{"get"}}}}),
		objectWithFields(gvrRoleBindings, "rbac.authorization.k8s.io/v1", "RoleBinding", ns, "kyverno-harbor-reader", l, map[string]any{"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "kyverno-harbor-reader"}, "subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "kyverno-admission-controller", "namespace": "kyverno"}, map[string]any{"kind": "ServiceAccount", "name": "kyverno-background-controller", "namespace": "kyverno"}}}),
		secretStore(ns, svc.Secrets.SecretStore, svc.Secrets.RoleName, svc.Secrets.ServiceAccount, c.config.VaultAddress, workloadCAConfigMap(c.config.WorkloadCABundle), l),
		secretStore(ns, "vault-pipeline", pipelineRole, svc.Secrets.ServiceAccount, c.config.VaultAddress, workloadCAConfigMap(c.config.WorkloadCABundle), l),
		externalSecret(ns, name+"-harbor", "vault-pipeline", "platform-cli/services/"+svc.Identity.Team+"/"+name+"/harbor", "harbor-auth", "kubernetes.io/basic-auth", []any{remote("username", "username"), remote("password", "password")}, l),
		harborPullSecret(svc, state),
		externalSecret(ns, name+"-webhook", "vault-pipeline", "platform-cli/services/"+svc.Identity.Team+"/"+name+"/webhook", "webhook-hmac", "Opaque", []any{remote("hmac", "hmac")}, l),
		externalSecret(ns, name+"-signing", "vault-pipeline", "platform-cli/control-plane/signing", "cosign-signing", "Opaque", []any{remote("cosign.key", "privateKey"), remote("cosign.password", "password"), remote("cosign.pub", "publicKey")}, l),
		externalSecret(ns, name+"-gitea-clone", "vault-pipeline", "platform-cli/control-plane/gitea", "gitea-clone", "Opaque", []any{remote("username", "username"), remote("token", "readToken")}, l),
		externalSecret(ns, name+"-gitea-promote", "vault-pipeline", "platform-cli/control-plane/gitea", "gitea-promote", "Opaque", []any{remote("username", "username"), remote("token", "writeToken")}, l),
		c.pipeline(svc, state, pipelineSA),
		c.triggerBinding(svc, state),
		c.triggerTemplate(svc, state, pipelineSA),
		c.eventListener(svc, state, eventSA),
		c.interceptorDeployment(svc, state),
		object(gvrServices, "v1", "Service", ns, name+"-webhook-auth", l, map[string]any{"selector": map[string]any{"platform.chigaji.dev/webhook": name}, "ports": []any{map[string]any{"name": "http", "port": int64(8080), "targetPort": int64(8080)}}}),
		c.ingress(svc, state),
		c.networkPolicy(svc, state),
		c.eventListenerNetworkPolicy(svc, state),
	}
	if c.config.WorkloadCABundle != "" {
		items = append(items, objectWithFields(gvrConfigMaps, "v1", "ConfigMap", ns, "platform-cli-ca", l, map[string]any{"data": map[string]any{"ca.crt": c.config.WorkloadCABundle}}))
	}
	if c.config.IngressProvider == "traefik" {
		items = append(items,
			object(gvrMiddlewares, "traefik.io/v1alpha1", "Middleware", ns, name+"-webhook-buffer", l, map[string]any{"buffering": map[string]any{"maxRequestBodyBytes": int64(1048576), "memRequestBodyBytes": int64(65536)}}),
			object(gvrMiddlewares, "traefik.io/v1alpha1", "Middleware", ns, name+"-webhook-rate", l, map[string]any{"rateLimit": map[string]any{"average": int64(10), "burst": int64(20), "period": "1s"}}),
		)
	}
	if c.config.WebhookTLSIssuer != "" {
		items = append(items, c.webhookCertificate(svc, state))
	}
	items[0].Object.SetLabels(merge(l, map[string]string{"platform.chigaji.dev/managed": "true"}))
	return items
}

func harborPullSecret(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) k8sclient.ManagedObject {
	key := "platform-cli/services/" + svc.Identity.Team + "/" + svc.Identity.Service + "/harbor"
	template := fmt.Sprintf(`{"auths":{"%s":{"username":"{{ .username }}","password":"{{ .password }}","auth":"{{ printf "%%s:%%s" .username .password | b64enc }}"}}}`, svc.Registry.Host)
	spec := map[string]any{
		"refreshInterval": "1h", "secretStoreRef": map[string]any{"name": "vault-pipeline", "kind": "SecretStore"},
		"target": map[string]any{"name": "harbor-pull", "creationPolicy": "Owner", "deletionPolicy": "Retain", "template": map[string]any{"engineVersion": "v2", "type": "kubernetes.io/dockerconfigjson", "data": map[string]any{".dockerconfigjson": template}}},
		"data":   []any{map[string]any{"secretKey": "username", "remoteRef": map[string]any{"key": key, "property": "username"}}, map[string]any{"secretKey": "password", "remoteRef": map[string]any{"key": key, "property": "password"}}},
	}
	return object(gvrExternalSecrets, "external-secrets.io/v1", "ExternalSecret", svc.Deployment.Namespace, svc.Identity.Service+"-harbor-pull", labels(svc, state), spec)
}

func workloadCAConfigMap(bundle string) string {
	if bundle == "" {
		return ""
	}
	return "platform-cli-ca"
}

func secretStore(ns, name, role, serviceAccount, vaultAddress, caConfigMap string, l map[string]string) k8sclient.ManagedObject {
	vault := map[string]any{"server": vaultAddress, "path": "kv", "version": "v2", "auth": map[string]any{"kubernetes": map[string]any{"mountPath": "kubernetes", "role": role, "serviceAccountRef": map[string]any{"name": serviceAccount, "audiences": []any{"vault"}}}}}
	if caConfigMap != "" {
		vault["caProvider"] = map[string]any{"type": "ConfigMap", "name": caConfigMap, "key": "ca.crt"}
	}
	return object(gvrSecretStores, "external-secrets.io/v1", "SecretStore", ns, name, l, map[string]any{"provider": map[string]any{"vault": vault}})
}

func remote(secretKey, property string) map[string]any {
	return map[string]any{"secretKey": secretKey, "remoteRef": map[string]any{"property": property}}
}

func externalSecret(ns, name, store, key, target, secretType string, data []any, l map[string]string) k8sclient.ManagedObject {
	for _, raw := range data {
		raw.(map[string]any)["remoteRef"].(map[string]any)["key"] = key
	}
	return object(gvrExternalSecrets, "external-secrets.io/v1", "ExternalSecret", ns, name, l, map[string]any{
		"refreshInterval": "1h", "secretStoreRef": map[string]any{"name": store, "kind": "SecretStore"},
		"target": map[string]any{"name": target, "creationPolicy": "Owner", "deletionPolicy": "Retain", "template": map[string]any{"type": secretType}}, "data": data,
	})
}

func (c *TektonClient) pipeline(svc onboarding.ServiceSpec, state *onboarding.OnboardingState, serviceAccount string) k8sclient.ManagedObject {
	name, ns := svc.Identity.Service, svc.Deployment.Namespace
	manifestsURL := strings.TrimSuffix(c.config.GiteaURL, "/") + "/" + svc.Identity.Team + "/" + svc.Repositories.ManifestsName + ".git"
	withCAMount := func(mounts []any) []any {
		if c.config.WorkloadCABundle == "" {
			return mounts
		}
		return append(mounts, mount("platform-ca", "/var/run/platform-ca", true))
	}
	withCAVolume := func(volumes []any) []any {
		if c.config.WorkloadCABundle == "" {
			return volumes
		}
		return append(volumes, configMapVolume("platform-ca", "platform-cli-ca"))
	}
	caEnv := func(values []any) []any {
		if c.config.WorkloadCABundle == "" {
			return values
		}
		// Keep the image's public roots available for approved external
		// dependencies while adding the platform's private trust directory.
		return append(values, env("SSL_CERT_DIR", "/var/run/platform-ca:/etc/ssl/certs"))
	}
	buildOutput := "type=image,name=$(params.image),push=true"
	trivyFlag := ""
	cosignArgs := []any{}
	buildkitEnv := "export BUILDKITD_FLAGS=--oci-worker-no-process-sandbox\n"
	if c.config.AllowInsecureRegistry {
		buildOutput += ",registry.insecure=true"
		trivyFlag = "--insecure "
		cosignArgs = append(cosignArgs, "--allow-insecure-registry")
		buildkitEnv = ""
	}
	buildScript := `set -eu
mkdir -p /workspace/source/.docker
printf '{"auths":{"%s":{"username":"%s","password":"%s"}}}' "$(params.registry-host)" "$(cat /var/run/harbor/username)" "$(cat /var/run/harbor/password)" > /workspace/source/.docker/config.json
export DOCKER_CONFIG=/workspace/source/.docker
` + buildkitEnv + `buildctl-daemonless.sh build --frontend dockerfile.v0 --local context=/workspace/source --local dockerfile=/workspace/source --output ` + buildOutput + ` --metadata-file /workspace/source/build-metadata.json
digest="$(sed -n 's/.*"containerimage.digest"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' /workspace/source/build-metadata.json)"
test -n "$digest"
printf '%s\n' "$digest" > /workspace/source/image-digest
printf '%s' "$digest" > "$(results.image-digest.path)"`
	signPrepScript := `set -eu
mkdir -p /workspace/source/.cosign-docker /workspace/source/cosign
printf '{"auths":{"%s":{"username":"%s","password":"%s"}}}' "$(params.registry-host)" "$(cat /var/run/harbor/username)" "$(cat /var/run/harbor/password)" > /workspace/source/.cosign-docker/config.json
cat > /workspace/source/cosign/provenance.json <<EOF
{"buildDefinition":{"buildType":"https://tekton.dev/chains/v2","externalParameters":{"source":"$(params.git-url)","revision":"$(params.revision)"}},"runDetails":{"builder":{"id":"platform-cli/tekton"},"metadata":{"invocationId":"$(context.pipelineRun.uid)"}}}
EOF`
	cloneScript := `set -eu
cat > /tmp/askpass <<'EOF'
#!/bin/sh
case "$1" in *Username*) cat /var/run/gitea/username;; *) cat /var/run/gitea/token;; esac
EOF
chmod 0700 /tmp/askpass
export GIT_ASKPASS=/tmp/askpass GIT_TERMINAL_PROMPT=0
git clone --depth=1 "$(params.url)" /workspace/output
git -c safe.directory=/workspace/output -C /workspace/output checkout --detach "$(params.revision)"
git -c safe.directory=/workspace/output -C /workspace/output rev-parse HEAD | grep -Fx "$(params.revision)"`
	promoteScript := `set -eu
cat > /tmp/askpass <<'EOF'
#!/bin/sh
case "$1" in *Username*) cat /var/run/gitea/username;; *) cat /var/run/gitea/token;; esac
EOF
chmod 0700 /tmp/askpass
export GIT_ASKPASS=/tmp/askpass GIT_TERMINAL_PROMPT=0

latest="$(git ls-remote "$(params.source-url)" "refs/heads/$(params.source-branch)" | awk '{print $1}')"
test -n "$latest"
if [ "$latest" != "$(params.revision)" ]; then
  echo "Skipping promotion: source revision $(params.revision) has been superseded by $latest"
  exit 0
fi

repo=/tmp/manifests
git clone --depth=1 --branch "$(params.manifests-branch)" "$(params.manifests-url)" "$repo"
manifest="$repo/$(params.manifest-path)/deployment.yaml"
test -f "$manifest"
target="$(params.image)@$(params.digest)"
if ! awk -v repository="$(params.image)" -v target="$target" '
  /^[[:space:]]*image:[[:space:]]*/ {
    value=$0
    sub(/^[[:space:]]*image:[[:space:]]*/, "", value)
    if (value == repository || index(value, repository "@") == 1 || index(value, repository ":") == 1) {
      match($0, /^[[:space:]]*/)
      print substr($0, RSTART, RLENGTH) "image: " target
      changed++
      next
    }
  }
  { print }
  END { if (changed != 1) exit 42 }
' "$manifest" > "$manifest.tmp"; then
  echo "Expected exactly one application image in $manifest" >&2
  exit 1
fi
mv "$manifest.tmp" "$manifest"

git -c safe.directory="$repo" -C "$repo" diff --check
if git -c safe.directory="$repo" -C "$repo" diff --quiet -- "$(params.manifest-path)/deployment.yaml"; then
  echo "Manifest already deploys $target"
  exit 0
fi
git -c safe.directory="$repo" -C "$repo" config user.name platform-cli-bot
git -c safe.directory="$repo" -C "$repo" config user.email platform-cli-bot@chigaji.dev
git -c safe.directory="$repo" -C "$repo" add -- "$(params.manifest-path)/deployment.yaml"
git -c safe.directory="$repo" -C "$repo" commit -m "deploy $(params.service) from $(params.revision)" -m "Image: $target" -m "PipelineRun: $(context.pipelineRun.name)"
attempt=1
while ! git -c safe.directory="$repo" -C "$repo" push origin "HEAD:$(params.manifests-branch)"; do
  if [ "$attempt" -ge "$(params.max-retries)" ]; then
    echo "Promotion failed after $attempt push attempts; check branch protection and concurrent GitOps changes" >&2
    exit 1
  fi
  latest="$(git ls-remote "$(params.source-url)" "refs/heads/$(params.source-branch)" | awk '{print $1}')"
  if [ "$latest" != "$(params.revision)" ]; then
    echo "Skipping promotion retry: source revision $(params.revision) has been superseded by $latest"
    exit 0
  fi
  attempt=$((attempt + 1))
  echo "Promotion push rejected; rebasing and retrying ($attempt/$(params.max-retries))"
  git -c safe.directory="$repo" -C "$repo" fetch origin "$(params.manifests-branch)"
  if ! git -c safe.directory="$repo" -C "$repo" rebase FETCH_HEAD; then
    git -c safe.directory="$repo" -C "$repo" rebase --abort || true
    echo "Promotion conflicts with a concurrent GitOps update; refusing to overwrite it" >&2
    exit 1
  fi
done`
	clone := map[string]any{
		"name":     "clone",
		"taskSpec": map[string]any{"params": []any{param("url"), param("revision")}, "workspaces": []any{map[string]any{"name": "output"}}, "steps": []any{stepWithEnv("clone", c.config.Images.Git, cloneScript, caEnv(nil), withCAMount([]any{mount("gitea", "/var/run/gitea", true)}))}, "volumes": withCAVolume([]any{secretVolume("gitea", "gitea-clone")})},
		"params":   []any{value("url", "$(params.git-url)"), value("revision", "$(params.revision)")}, "workspaces": []any{workspace("output", "source")},
	}
	buildContainer := rootlessBuildStep("build-and-push", c.config.Images.Buildkit, buildScript, []any{mount("harbor", "/var/run/harbor", true)})
	if c.config.AllowInsecureRegistry {
		buildContainer = privilegedBuildStep("build-and-push", c.config.Images.Buildkit, buildScript, []any{mount("harbor", "/var/run/harbor", true)})
	}
	buildContainer["volumeMounts"] = withCAMount(buildContainer["volumeMounts"].([]any))
	if values := caEnv(nil); len(values) > 0 {
		buildContainer["env"] = values
	}
	build := map[string]any{
		"name": "build", "runAfter": []any{"clone"},
		"taskSpec": map[string]any{"params": []any{param("image"), param("registry-host")}, "results": []any{map[string]any{"name": "image-digest"}}, "workspaces": []any{map[string]any{"name": "source"}}, "steps": []any{buildContainer}, "volumes": withCAVolume([]any{secretVolume("harbor", "harbor-auth")})},
		"params":   []any{value("image", "$(params.image)"), value("registry-host", "$(params.registry-host)")}, "workspaces": []any{workspace("source", "source")},
	}
	scan := map[string]any{
		"name": "scan", "runAfter": []any{"build"},
		"taskSpec": map[string]any{"params": []any{param("image")}, "workspaces": []any{map[string]any{"name": "source"}}, "steps": []any{stepWithEnv("scan", c.config.Images.Trivy, `set -eu
mkdir -p /workspace/source/.trivycache
trivy image `+trivyFlag+`--cache-dir /workspace/source/.trivycache --username "$(cat /var/run/harbor/username)" --password "$(cat /var/run/harbor/password)" --exit-code 1 --severity HIGH,CRITICAL --ignore-unfixed "$(params.image)@$(cat /workspace/source/image-digest)"`, caEnv(nil), withCAMount([]any{mount("harbor", "/var/run/harbor", true)}))}, "volumes": withCAVolume([]any{secretVolume("harbor", "harbor-auth")})},
		"params": []any{value("image", "$(params.image)")}, "workspaces": []any{workspace("source", "source")},
	}
	sign := map[string]any{
		"name": "sign-and-attest", "runAfter": []any{"scan"},
		"taskSpec": map[string]any{"params": []any{param("image"), param("digest"), param("registry-host"), param("git-url"), param("revision")}, "workspaces": []any{map[string]any{"name": "source"}}, "steps": []any{
			stepWithEnv("prepare", c.config.Images.Git, signPrepScript, caEnv(nil), withCAMount([]any{mount("harbor", "/var/run/harbor", true)})),
			commandStep("sign", c.config.Images.Cosign, append(append([]any{"sign"}, cosignArgs...), "--tlog-upload=false", "--yes", "--key", "/var/run/signing/cosign.key", "$(params.image)@$(params.digest)"), caEnv([]any{env("DOCKER_CONFIG", "/workspace/source/.cosign-docker"), secretEnv("COSIGN_PASSWORD", "cosign-signing", "cosign.password")}), withCAMount([]any{mount("signing", "/var/run/signing", true)})),
			commandStep("attest", c.config.Images.Cosign, append(append([]any{"attest"}, cosignArgs...), "--tlog-upload=false", "--yes", "--key", "/var/run/signing/cosign.key", "--type", "https://slsa.dev/provenance/v1", "--predicate", "/workspace/source/cosign/provenance.json", "$(params.image)@$(params.digest)"), caEnv([]any{env("DOCKER_CONFIG", "/workspace/source/.cosign-docker"), secretEnv("COSIGN_PASSWORD", "cosign-signing", "cosign.password")}), withCAMount([]any{mount("signing", "/var/run/signing", true)})),
		}, "volumes": withCAVolume([]any{secretVolume("signing", "cosign-signing"), secretVolume("harbor", "harbor-auth")})},
		"params": []any{value("image", "$(params.image)"), value("digest", "$(tasks.build.results.image-digest)"), value("registry-host", "$(params.registry-host)"), value("git-url", "$(params.git-url)"), value("revision", "$(params.revision)")}, "workspaces": []any{workspace("source", "source")},
	}
	promote := map[string]any{
		"name": "promote", "runAfter": []any{"sign-and-attest"},
		"taskSpec": map[string]any{"params": []any{param("source-url"), param("source-branch"), param("revision"), param("manifests-url"), param("manifests-branch"), param("manifest-path"), param("service"), param("image"), param("digest"), param("max-retries")}, "steps": []any{
			stepWithEnv("update-gitops", c.config.Images.Git, promoteScript, caEnv(nil), withCAMount([]any{mount("gitea", "/var/run/gitea", true)})),
		}, "volumes": withCAVolume([]any{secretVolume("gitea", "gitea-promote")})},
		"params": []any{value("source-url", "$(params.git-url)"), value("source-branch", svc.Repositories.DefaultBranch), value("revision", "$(params.revision)"), value("manifests-url", manifestsURL), value("manifests-branch", svc.Deployment.Revision), value("manifest-path", svc.Deployment.ManifestPath), value("service", name), value("image", "$(params.image)"), value("digest", "$(tasks.build.results.image-digest)"), value("max-retries", strconv.Itoa(c.config.PromotionRetries))},
	}
	spec := map[string]any{"params": []any{param("git-url"), param("revision"), param("image"), param("registry-host")}, "results": []any{map[string]any{"name": "image-digest", "value": "$(tasks.build.results.image-digest)"}}, "workspaces": []any{map[string]any{"name": "source"}}, "tasks": []any{clone, build, scan, sign, promote}}
	return object(gvrPipelines, "tekton.dev/v1", "Pipeline", ns, name, labels(svc, state), spec)
}

func param(name string) map[string]any        { return map[string]any{"name": name, "type": "string"} }
func triggerParam(name string) map[string]any { return map[string]any{"name": name} }
func value(name, value string) map[string]any { return map[string]any{"name": name, "value": value} }
func workspace(name, workspace string) map[string]any {
	return map[string]any{"name": name, "workspace": workspace}
}
func mount(name, path string, readOnly bool) map[string]any {
	return map[string]any{"name": name, "mountPath": path, "readOnly": readOnly}
}
func secretVolume(name, secretName string) map[string]any {
	return map[string]any{"name": name, "secret": map[string]any{"secretName": secretName}}
}
func configMapVolume(name, configMapName string) map[string]any {
	return map[string]any{"name": name, "configMap": map[string]any{"name": configMapName}}
}
func step(name, image, script string, mounts []any) map[string]any {
	s := map[string]any{"name": name, "image": image, "script": "#!/bin/sh\n" + script, "computeResources": map[string]any{"requests": map[string]any{"cpu": "50m", "memory": "64Mi"}, "limits": map[string]any{"cpu": "2", "memory": "2Gi"}}, "securityContext": map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}}, "runAsNonRoot": true, "runAsUser": int64(1000)}}
	if len(mounts) > 0 {
		s["volumeMounts"] = mounts
	}
	return s
}

func stepWithEnv(name, image, script string, stepEnv, mounts []any) map[string]any {
	s := step(name, image, script, mounts)
	if len(stepEnv) > 0 {
		s["env"] = stepEnv
	}
	return s
}

func commandStep(name, image string, args, stepEnv, mounts []any) map[string]any {
	s := map[string]any{
		"name": name, "image": image, "command": []any{"/ko-app/cosign"}, "args": args, "env": stepEnv,
		"computeResources": map[string]any{"requests": map[string]any{"cpu": "50m", "memory": "64Mi"}, "limits": map[string]any{"cpu": "2", "memory": "2Gi"}},
		"securityContext":  map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}}, "runAsNonRoot": true, "runAsUser": int64(65532)},
	}
	if len(mounts) > 0 {
		s["volumeMounts"] = mounts
	}
	return s
}

func rootlessBuildStep(name, image, script string, mounts []any) map[string]any {
	s := step(name, image, script, mounts)
	s["securityContext"] = map[string]any{
		"allowPrivilegeEscalation": true,
		"appArmorProfile":          map[string]any{"type": "Unconfined"},
		"capabilities": map[string]any{
			"drop": []any{"ALL"},
			"add":  []any{"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "SETGID", "SETUID", "SETFCAP"},
		},
		"procMount":      "Unmasked",
		"runAsGroup":     int64(1000),
		"runAsNonRoot":   true,
		"runAsUser":      int64(1000),
		"seccompProfile": map[string]any{"type": "Unconfined"},
	}
	return s
}

func privilegedBuildStep(name, image, script string, mounts []any) map[string]any {
	s := step(name, image, script, mounts)
	s["securityContext"] = map[string]any{
		"allowPrivilegeEscalation": true,
		"privileged":               true,
		"runAsNonRoot":             false,
		"runAsUser":                int64(0),
	}
	return s
}

func (c *TektonClient) triggerBinding(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) k8sclient.ManagedObject {
	gitURL := strings.TrimSuffix(c.config.GiteaURL, "/") + "/" + svc.Identity.Team + "/" + svc.Repositories.AppName + ".git"
	return object(gvrTriggerBindings, "triggers.tekton.dev/v1beta1", "TriggerBinding", svc.Deployment.Namespace, svc.Identity.Service, labels(svc, state), map[string]any{"params": []any{value("commit", "$(body.after)"), value("git-url", gitURL), value("repo", "$(body.repository.full_name)")}})
}

func (c *TektonClient) triggerTemplate(svc onboarding.ServiceSpec, state *onboarding.OnboardingState, serviceAccount string) k8sclient.ManagedObject {
	name, ns := svc.Identity.Service, svc.Deployment.Namespace
	image := svc.Registry.Host + "/" + svc.Registry.Project + "/" + name
	spec := map[string]any{"params": []any{triggerParam("commit"), triggerParam("git-url"), triggerParam("repo")}, "resourcetemplates": []any{map[string]any{
		"apiVersion": "tekton.dev/v1", "kind": "PipelineRun", "metadata": map[string]any{"name": "pr-$(tt.params.commit)", "labels": stringAny(labels(svc, state)), "annotations": map[string]any{"platform.chigaji.dev/full-commit-sha": "$(tt.params.commit)"}},
		"spec": map[string]any{"pipelineRef": map[string]any{"name": name}, "taskRunTemplate": map[string]any{"serviceAccountName": serviceAccount, "podTemplate": c.pipelinePodTemplate()}, "params": []any{value("git-url", "$(tt.params.git-url)"), value("revision", "$(tt.params.commit)"), value("image", image), value("registry-host", svc.Registry.Host)}, "workspaces": []any{map[string]any{"name": "source", "volumeClaimTemplate": map[string]any{"spec": map[string]any{"accessModes": []any{"ReadWriteOnce"}, "resources": map[string]any{"requests": map[string]any{"storage": "2Gi"}}}}}}},
	}}}
	return object(gvrTriggerTemplates, "triggers.tekton.dev/v1beta1", "TriggerTemplate", ns, name, labels(svc, state), spec)
}

func (c *TektonClient) pipelinePodTemplate() map[string]any {
	template := map[string]any{"securityContext": map[string]any{"fsGroup": int64(1000)}}
	if !c.config.AllowInsecureRegistry {
		template["hostUsers"] = false
	}
	return template
}

func (c *TektonClient) eventListener(svc onboarding.ServiceSpec, state *onboarding.OnboardingState, serviceAccount string) k8sclient.ManagedObject {
	repo := svc.Identity.Team + "/" + svc.Repositories.AppName
	filter := fmt.Sprintf(`header.match('X-Gitea-Event', 'push') && body.repository.full_name == '%s' && body.ref == 'refs/heads/main' && body.after.matches('^[0-9a-f]{40}$')`, repo)
	spec := map[string]any{"serviceAccountName": serviceAccount, "resources": map[string]any{"kubernetesResource": map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"platform.chigaji.dev/eventlistener": svc.Identity.Service}}}}}}, "triggers": []any{map[string]any{"name": "push-main", "interceptors": []any{map[string]any{"ref": map[string]any{"name": "cel"}, "params": []any{map[string]any{"name": "filter", "value": filter}}}}, "bindings": []any{map[string]any{"ref": svc.Identity.Service}}, "template": map[string]any{"ref": svc.Identity.Service}}}}
	return object(gvrEventListeners, "triggers.tekton.dev/v1beta1", "EventListener", svc.Deployment.Namespace, svc.Identity.Service, labels(svc, state), spec)
}

func (c *TektonClient) interceptorDeployment(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) k8sclient.ManagedObject {
	name, ns := svc.Identity.Service, svc.Deployment.Namespace
	podLabels := merge(labels(svc, state), map[string]string{"platform.chigaji.dev/webhook": name})
	container := map[string]any{
		"name": "auth-proxy", "image": c.config.Images.Interceptor, "args": []any{"serve"},
		"ports":           []any{map[string]any{"containerPort": int64(8080), "name": "http"}},
		"env":             []any{env("LISTEN_ADDR", ":8080"), env("UPSTREAM_URL", "http://el-"+name+"."+ns+".svc.cluster.local:8080"), env("EXPECTED_REPOSITORY", svc.Identity.Team+"/"+svc.Repositories.AppName), env("EXPECTED_REF", "refs/heads/main"), env("SECRET_FILE", "/var/run/webhook/hmac"), env("MAX_BODY_BYTES", "1048576")},
		"volumeMounts":    []any{mount("webhook", "/var/run/webhook", true)},
		"readinessProbe":  map[string]any{"httpGet": map[string]any{"path": "/healthz", "port": "http"}},
		"resources":       map[string]any{"requests": map[string]any{"cpu": "10m", "memory": "32Mi"}, "limits": map[string]any{"cpu": "200m", "memory": "128Mi"}},
		"securityContext": map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}}, "readOnlyRootFilesystem": true},
	}
	podSpec := map[string]any{"automountServiceAccountToken": false, "imagePullSecrets": []any{map[string]any{"name": "harbor-pull"}}, "securityContext": map[string]any{"runAsNonRoot": true, "seccompProfile": map[string]any{"type": "RuntimeDefault"}}, "containers": []any{container}, "volumes": []any{secretVolume("webhook", "webhook-hmac")}}
	spec := map[string]any{"replicas": int64(2), "selector": map[string]any{"matchLabels": map[string]any{"platform.chigaji.dev/webhook": name}}, "template": map[string]any{"metadata": map[string]any{"labels": stringAny(podLabels)}, "spec": podSpec}}
	return object(gvrDeployments, "apps/v1", "Deployment", ns, name+"-webhook-auth", labels(svc, state), spec)
}
func env(name, value string) map[string]any { return map[string]any{"name": name, "value": value} }
func secretEnv(name, secretName, key string) map[string]any {
	return map[string]any{"name": name, "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": secretName, "key": key}}}
}

func (c *TektonClient) ingress(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) k8sclient.ManagedObject {
	o := object(gvrIngresses, "networking.k8s.io/v1", "Ingress", svc.Deployment.Namespace, svc.Identity.Service+"-webhook", labels(svc, state), map[string]any{"ingressClassName": c.config.IngressClassName, "tls": []any{map[string]any{"hosts": []any{c.config.WebhookHost}, "secretName": c.config.WebhookTLSSecret}}, "rules": []any{map[string]any{"host": c.config.WebhookHost, "http": map[string]any{"paths": []any{map[string]any{"path": "/hooks/" + svc.Identity.Team + "/" + svc.Identity.Service, "pathType": "Exact", "backend": map[string]any{"service": map[string]any{"name": svc.Identity.Service + "-webhook-auth", "port": map[string]any{"number": int64(8080)}}}}}}}}})
	if c.config.IngressProvider == "traefik" {
		prefix := svc.Deployment.Namespace + "-" + svc.Identity.Service
		o.Object.SetAnnotations(map[string]string{"traefik.ingress.kubernetes.io/router.tls": "true", "traefik.ingress.kubernetes.io/router.middlewares": prefix + "-webhook-buffer@kubernetescrd," + prefix + "-webhook-rate@kubernetescrd"})
	}
	return o
}

func (c *TektonClient) webhookCertificate(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) k8sclient.ManagedObject {
	return object(gvrCertificates, "cert-manager.io/v1", "Certificate", svc.Deployment.Namespace, svc.Identity.Service+"-webhook", labels(svc, state), map[string]any{
		"secretName": c.config.WebhookTLSSecret,
		"dnsNames":   []any{c.config.WebhookHost},
		"issuerRef":  map[string]any{"name": c.config.WebhookTLSIssuer, "kind": c.config.WebhookTLSIssuerKind},
	})
}

func (c *TektonClient) eventListenerNetworkPolicy(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) k8sclient.ManagedObject {
	name := svc.Identity.Service
	spec := map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"platform.chigaji.dev/eventlistener": name}}, "policyTypes": []any{"Ingress"}, "ingress": []any{map[string]any{"from": []any{map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"platform.chigaji.dev/webhook": name}}}}, "ports": []any{map[string]any{"protocol": "TCP", "port": int64(8080)}}}}}
	return object(gvrNetworkPolicies, "networking.k8s.io/v1", "NetworkPolicy", svc.Deployment.Namespace, name+"-eventlistener", labels(svc, state), spec)
}

func (c *TektonClient) networkPolicy(svc onboarding.ServiceSpec, state *onboarding.OnboardingState) k8sclient.ManagedObject {
	name := svc.Identity.Service
	spec := map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"platform.chigaji.dev/webhook": name}}, "policyTypes": []any{"Ingress", "Egress"}, "ingress": []any{map[string]any{"from": []any{map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": c.config.IngressNamespace}}}}, "ports": []any{map[string]any{"protocol": "TCP", "port": int64(8080)}}}}, "egress": []any{map[string]any{"to": []any{map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"platform.chigaji.dev/eventlistener": name}}}}, "ports": []any{map[string]any{"protocol": "TCP", "port": int64(8080)}}}, map[string]any{"to": []any{map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "kube-system"}}, "podSelector": map[string]any{"matchLabels": map[string]any{"k8s-app": "kube-dns"}}}}, "ports": []any{map[string]any{"protocol": "UDP", "port": int64(53)}, map[string]any{"protocol": "TCP", "port": int64(53)}}}}}
	return object(gvrNetworkPolicies, "networking.k8s.io/v1", "NetworkPolicy", svc.Deployment.Namespace, name+"-webhook-auth", labels(svc, state), spec)
}

func merge(a, b map[string]string) map[string]string {
	out := make(map[string]string, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

var _ onboarding.ObjectStepClient = (*TektonClient)(nil)
