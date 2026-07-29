# Local k3s deployment and application test runbook

This runbook reproduces the working local deployment of `sample-express-app` with `platform-cli`. It also records the failures encountered during the first deployment, their causes, and their fixes.

The commands assume zsh and these paths:

```text
platform-cli: /home/ronald/2026_projects/platform-cli
k3s bootstrapper: /home/ronald/2026_projects/k3s-bootstrapper
application: /home/ronald/2026_projects/sample-express-app
kubeconfig: /home/ronald/2026_projects/k3s-bootstrapper/localhost-kubeconfig.yaml
Git username: chigaji
```

Never paste root tokens, unseal shares, passwords, or machine tokens into a command saved in shell history. The examples below prompt without echo and unset secrets after use.

## 1. What was proven to work

The end-to-end test successfully produced:

- Gitea organization/team `chigaji-apps` with user `chigaji`.
- Source repository `app-sample-express-app`.
- GitOps repository `manifests-sample-express-app`.
- Kubernetes namespace and Harbor project `chigaji-apps-sample-express-app`.
- A Tekton build, vulnerability scan, Cosign signature, and attestation.
- Application image digest `sha256:7183c55c44ed16157d0c6bb812edf50d8e16f7e24a4d5bf7a56625f2a7ba9abb`.
- Argo CD state `Synced` and `Healthy`.
- A running application deployment with all four HTTP tests passing: `/`, `/health`, `/env`, and `POST /echo`.

The digests above identify that test run; a new build should normally produce a new digest.

## 2. Prepare the workstation

Required commands include `kubectl`, `curl`, `jq`, `base64`, `git`, Go, and the tools required by the k3s bootstrapper. Confirm the important paths before doing anything else:

```zsh
test -f /home/ronald/2026_projects/k3s-bootstrapper/localhost-kubeconfig.yaml
test -d /home/ronald/2026_projects/sample-express-app
cd /home/ronald/2026_projects/platform-cli
```

Export non-secret working variables:

```zsh
export KUBECONFIG=/home/ronald/2026_projects/k3s-bootstrapper/localhost-kubeconfig.yaml
export PLATFORM_CONFIG=/home/ronald/2026_projects/platform-cli/configs/local-k3s/platform.yaml
export PLATFORM_BIN=/home/ronald/2026_projects/platform-cli/bin/platform-cli
```

The filename is `localhost-kubeconfig.yaml`, not `localhost-kubeconfig.yam`.

Verify the cluster and available disk before installing:

```zsh
kubectl get nodes -o wide
kubectl get --raw='/readyz?verbose'
kubectl describe nodes | sed -n '/Conditions:/,/Addresses:/p'
df -h
```

Do not proceed while a node has `DiskPressure=True`. A full local disk can evict Harbor, Kyverno, monitoring, Tekton, and application pods in ways that look like unrelated platform failures.

## 3. Build and test platform-cli

```zsh
cd /home/ronald/2026_projects/platform-cli
GOMAXPROCS=2 go test -buildvcs=false ./...
GOMAXPROCS=2 go build -buildvcs=false -o bin/platform-cli ./cmd/platform-cli
./bin/platform-cli version
```

The local configuration is [configs/local-k3s/platform.yaml](configs/local-k3s/platform.yaml). Review it before each reinstall:

```zsh
sed -n '1,240p' "$PLATFORM_CONFIG"
```

Important local settings are:

- `tekton.profile: basic`; the `lite` profile does not provide everything required by event-driven pipelines.
- Plain HTTP NodePorts for Gitea, Harbor, and Vault are permitted only for this lab.
- The local interceptor image is pinned by digest.
- Local BuildKit may use privileged rootful execution because k3s overlayfs did not support the user-namespace/idmapped-mount combination.
- Kyverno verification starts in `Audit`, because a private-IP Harbor authentication realm cannot be validated by the verifier used in this lab.

## 4. Reconcile the local k3s cluster

The k3s bootstrapper now manages the containerd registry mirror needed for the HTTP Harbor endpoint. From its repository:

```zsh
cd /home/ronald/2026_projects/k3s-bootstrapper
go test ./...
```

Supply any required SSH or sudo secret using the environment variable specified by `examples/localhost.yaml`, then apply that inventory using the bootstrapper's documented command. Confirm the resulting node registry configuration includes `192.168.0.7:30032` as an HTTP endpoint.

After a k3s restart, expect Vault to be sealed. This is normal without auto-unseal and must be handled before running `platform-cli` again.

## 5. Check and unseal Vault

Check health without exposing a token:

```zsh
curl -sS http://192.168.0.7:30040/v1/sys/health | jq '{initialized,sealed,standby}'
```

An initialized but sealed Vault commonly returns HTTP 503. Submit one distinct unseal share at a time:

```zsh
cd /home/ronald/2026_projects/platform-cli
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  bootstrap vault-unseal
```

Repeat until the configured threshold is reached. With five shares and threshold three, use any three different shares.

An `UNSEAL SHARE 1 OF 5` is an unseal share, not the Vault root token. At the prompt, paste only the raw value, without the label, quotes, spaces, or surrounding explanatory text.

## 6. Install the platform components

First inspect the plan:

```zsh
cd /home/ronald/2026_projects/platform-cli
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  --dry-run \
  install all \
  --allow-small-cluster
```

Then apply it:

```zsh
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  install all \
  --allow-small-cluster
```

Check platform health:

```zsh
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  status

kubectl get pods -A
kubectl get crd | rg 'tekton|triggers|argoproj|external-secrets|kyverno'
```

Keep image verification in audit mode for the local HTTP/private-IP environment:

```zsh
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  install policies --mode Audit --allow-small-cluster
```

## 7. Bootstrap platform trust

Retrieve the current Harbor admin password from Kubernetes. The original failed example omitted `kubectl`; this is the complete command:

```zsh
export PLATFORM_CLI_HARBOR_ADMIN_PASSWORD="$(
  kubectl --kubeconfig "$KUBECONFIG" \
    get secret harbor-bootstrap -n harbor \
    -o jsonpath='{.data.HARBOR_ADMIN_PASSWORD}' |
  base64 --decode
)"
```

Prompt for the Vault root token in zsh:

```zsh
read -rs 'PLATFORM_CLI_VAULT_TOKEN?Vault root token: '
print
export PLATFORM_CLI_VAULT_TOKEN
```

`read -p` is Bash syntax. In zsh it means “read from a coprocess” and produces `read: -p: no coprocess`. Also avoid naming a zsh variable `status`, which is reserved; use names such as `http_status`.

Run bootstrap using the local-only insecure and small-cluster switches:

```zsh
cd /home/ronald/2026_projects/platform-cli
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  bootstrap \
  --allow-insecure-http \
  --allow-small-cluster
```

Check the persisted bootstrap state:

```zsh
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  bootstrap status
```

Immediately clear bootstrap secrets from the shell:

```zsh
unset PLATFORM_CLI_HARBOR_ADMIN_PASSWORD
unset PLATFORM_CLI_VAULT_TOKEN
```

For onboarding, use the scoped operator token produced by bootstrap and expose it as `VAULT_TOKEN`, not `PLATFORM_CLI_VAULT_TOKEN`. The latter is the bootstrap credential; the former is the runtime credential consumed by onboarding.

## 8. Safely revoke a temporary Vault token

Do not revoke the platform machine/operator token. Revoke only a temporary administrative token that you intentionally created. While that token is still valid:

```zsh
read -rs 'temp_vault_token?Temporary Vault token: '
print

curl --fail --silent --show-error \
  -X POST \
  -H "X-Vault-Token: $temp_vault_token" \
  http://192.168.0.7:30040/v1/auth/token/revoke-self

unset temp_vault_token
```

HTTP 204 means success. HTTP 401 generally means the token is already revoked, expired, malformed, or not valid for that Vault. Confirm which token you are using before taking further action; do not respond by trying random platform credentials.

If using raw Vault API calls for policy or token work, keep `curl` at the start of every complete command:

```zsh
policy_payload="$(jq -n --arg policy "$operator_policy" '{policy:$policy}')"

curl --fail --silent --show-error \
  -X PUT \
  -H "X-Vault-Token: $vault_root" \
  -H 'Content-Type: application/json' \
  --data "$policy_payload" \
  http://192.168.0.7:30040/v1/sys/policies/acl/platform-cli-operator
```

A line beginning with `-X` is not a command, so zsh reports `command not found: -X`. A bare URL is likewise treated as a program path. Every multiline fragment must remain part of the `curl` command through a trailing backslash.

## 9. Onboard the sample application

Ensure Gitea contains the user `chigaji`, then load the scoped Vault operator token without echo:

```zsh
read -rs 'VAULT_TOKEN?Platform Vault operator token: '
print
export VAULT_TOKEN
```

Preview onboarding:

```zsh
cd /home/ronald/2026_projects/platform-cli
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  --dry-run \
  onboard sample-express-app \
  --team chigaji-apps \
  --member chigaji
```

Apply onboarding:

```zsh
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  onboard sample-express-app \
  --team chigaji-apps \
  --member chigaji
```

If a recoverable step fails after state has been created, fix the underlying problem and resume rather than starting over:

```zsh
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  onboard sample-express-app \
  --team chigaji-apps \
  --member chigaji \
  --resume
```

Then remove the token from the environment:

```zsh
unset VAULT_TOKEN
```

Inspect the result:

```zsh
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  status sample-express-app --team chigaji-apps

kubectl get all,pvc,secret,externalsecret,pipelinerun \
  -n chigaji-apps-sample-express-app
```

## 10. Push the source and run the delivery path

The generated Gitea repository is `chigaji-apps/app-sample-express-app`. Configure the sample repository's remote using a scoped Gitea credential, not an admin token. Avoid embedding the token in a URL stored by Git.

```zsh
cd /home/ronald/2026_projects/sample-express-app
git status --short
git remote -v
```

Confirm the sample Dockerfile performs `npm ci` and removes package managers not needed at runtime (`npm`, Corepack, and Yarn). This was necessary because the vulnerability scan found vulnerabilities in tools that the running application did not need. Commit both Dockerfile and lockfile changes before pushing.

Push to the generated repository through the configured credential helper or an ephemeral `GIT_ASKPASS` mechanism. A push webhook should cause the EventListener to create a PipelineRun:

```zsh
kubectl get eventlistener -n chigaji-apps-sample-express-app
kubectl get pipelinerun -n chigaji-apps-sample-express-app -w
```

Inspect a run without assuming its generated name:

```zsh
kubectl get pipelinerun -n chigaji-apps-sample-express-app \
  --sort-by=.metadata.creationTimestamp

kubectl get pods -n chigaji-apps-sample-express-app
```

The current generated pipeline ends after signing and attestation and exposes the immutable digest as a PipelineRun result. Promote that digest into `manifests-sample-express-app` through the operator-controlled GitOps commit described in [quick_flow.md](quick_flow.md). Argo CD then reconciles it:

```zsh
kubectl get applications.argoproj.io -n argocd
kubectl get deployment,pod -n chigaji-apps-sample-express-app
```

Expected final state is `Synced`, `Healthy`, and one ready application replica.

## 11. Test the deployed application

Forward the application Service to an unused local port. Replace the Service name if `kubectl get svc` shows a different generated name:

```zsh
kubectl get svc -n chigaji-apps-sample-express-app
kubectl port-forward \
  -n chigaji-apps-sample-express-app \
  svc/sample-express-app 18080:80
```

In another terminal:

```zsh
curl --fail --silent --show-error http://127.0.0.1:18080/
curl --fail --silent --show-error http://127.0.0.1:18080/health
curl --fail --silent --show-error http://127.0.0.1:18080/env
curl --fail --silent --show-error \
  -X POST \
  -H 'Content-Type: application/json' \
  --data '{"message":"platform-cli test"}' \
  http://127.0.0.1:18080/echo
```

## 12. Failure catalogue

| Symptom | Cause | Resolution |
|---|---|---|
| Kubeconfig cannot be opened | Used `.yam` rather than `.yaml` | Use the exact verified path shown above. |
| `command not found: --kubeconfig` | The command began with a flag | Begin with `kubectl` or `platform-cli`. |
| `command not found: -X` | A fragment of a multiline curl command was pasted alone | Paste the complete command; preserve each trailing backslash. |
| `no such file or directory: http://...` | A URL was executed as a shell command | Put it at the end of a complete `curl` command. |
| `read: -p: no coprocess` | Bash prompt syntax was used in zsh | Use `read -rs 'name?Prompt: '`. |
| `not an identifier: Vault root token` | Prompt text was parsed as a variable name | Put the zsh variable before `?`, exactly as in the examples. |
| Vault unseal returns 400 | A root token, repeated share, or labelled text was submitted | Paste only a distinct raw unseal share. Root tokens and shares are different. |
| Vault health returns 503 after restart | Vault resealed when its pod/node restarted | Submit the configured threshold of unseal shares again. Use auto-unseal in production. |
| Temporary-token revocation returns 401 | Token is expired, revoked, malformed, or for another Vault | Treat an already-revoked token as gone; otherwise verify with lookup-self while it is valid. Never guess with machine tokens. |
| `harden Gitea machine user` fails | Earlier Gitea API/admin-token handling did not match the installed Gitea behavior | Use the current CLI build, verify Gitea admin credentials and API reachability, and validate the resulting scoped machine token separately. |
| Tekton Trigger resources are missing | `tekton.profile: lite` was used | Use `tekton.profile: basic` for this platform workflow. |
| RBAC resource is rejected | Role or RoleBinding fields were nested under an invalid `spec` | Use the current generated manifests, which place RBAC fields at the Kubernetes top level. |
| TriggerTemplate is rejected | An unsupported parameter `type` was emitted | Use the current CLI, which omits it. |
| ExternalSecret cannot render Harbor auth | Incorrect escaping in the Docker config template | Use the current CLI template and inspect ExternalSecret conditions/events. |
| Build pod fails with overlayfs/idmap error | Rootless BuildKit user namespaces are unsupported by the local overlayfs setup | Local only: use the configured privileged rootful BuildKit path. Production should use a compatible runtime/storage setup and retain rootless builds. |
| Git reports dubious ownership/safe-directory errors | Workspace ownership differs between Tekton steps | Use the current pipeline's safe-directory setup and consistent workspace permissions. |
| Image digest is malformed or includes whitespace | BuildKit metadata/result parsing preserved a newline or wrong field | Use the current robust digest extraction and Tekton result writer. |
| Trivy fails writing its cache | Scanner user cannot write the default cache directory | Cache within the writable Tekton workspace. |
| Trivy blocks on Node tooling CVEs | Runtime image retained npm/Corepack/Yarn unnecessarily | Install dependencies in a build stage or remove unneeded package managers in the runtime image; rebuild and rescan. |
| Cosign reports `/tekton/scripts/...: no such file` | The Cosign image is distroless and cannot execute a generated shell script | Invoke `/ko-app/cosign` directly, as the current pipeline does. |
| Cosign cannot reach transparency log | The lab is offline/private | Local only: use `--tlog-upload=false`; preserve evidence in the registry. Define the production transparency-log policy explicitly. |
| EventListener CrashLoopBackOff or forbidden errors | Listener ServiceAccount lacked access to Trigger resources | Apply the current least-privilege listener RBAC and recheck logs/events. |
| Webhook/interceptor ImagePullBackOff | Placeholder digest, absent pull secret, or image stored in an inaccessible project | Build and pin the interceptor, ensure `harbor-pull` exists, and make its project accessible to the namespace. |
| k3s says HTTPS client received HTTP response from Harbor | containerd was not configured for the HTTP registry | Reconcile the bootstrapper-managed `registries.yaml` mirror and restart k3s. Then unseal Vault again. |
| Onboarding says Kyverno is unavailable | Disk pressure or a failed admission deployment removed readiness | Restore Kyverno first; admission readiness is an onboarding precondition. |
| Pipeline PVCs remain and node enters DiskPressure | Failed runs and build layers accumulated | Delete only confirmed obsolete PipelineRuns/PVCs, run registry/build-cache retention, and keep at least 15–20% disk free. |
| Harbor DB/Redis pods remain `Completed` after disk recovery | Controllers did not replace terminated pods cleanly | Delete only the affected pods; their controllers recreate them and PVC data remains. Never delete the PVC as a first response. |
| Argo CD reports repository unauthorized | Private Gitea repo credential was not available to Argo CD | Local recovery used a scoped Argo repository Secret. Production should generate it through External Secrets/repo-creds. |
| Argo application rejects namespace creation | `CreateNamespace=true` conflicted with an AppProject that prohibited cluster-scoped resources | The platform manages the namespace; use the current Application without `CreateNamespace=true`. |
| Pod has `CreateContainerConfigError` with runAsNonRoot | Image uses named user `node`, but Kubernetes could not prove it is non-root | Set numeric `runAsUser: 1000` and `runAsGroup: 1000` in the deployment security context. |
| Kyverno verifier rejects a private-IP authentication realm | OCI verifier refuses the private/link-local Harbor challenge realm | Keep verification in `Audit` locally. Use trusted DNS and HTTPS in production before enabling `Enforce`. |
| Existing Pipeline cannot be server-side updated during development | Admission/defaulting conflicts with an older generated object | After confirming ownership, delete only that managed Pipeline and run onboarding with `--resume`. Do not delete the namespace or onboarding state. |

## 13. Disk-pressure recovery

First identify the pressure source and affected resources:

```zsh
df -h
kubectl describe nodes | sed -n '/Conditions:/,/Addresses:/p'
kubectl get pods -A --field-selector=status.phase!=Running,status.phase!=Succeeded
kubectl get pipelinerun,pvc -A
```

Delete only obsolete, failed test runs and their disposable PVCs after checking their owners. Preserve Harbor, Gitea, Vault, and monitoring data PVCs. If monitoring was deliberately scaled down to recover capacity, restore it and verify all deployments return to their intended replica count.

Recommended local safeguards:

- Keep at least 15–20% filesystem space free.
- Configure Tekton PipelineRun and TaskRun retention.
- Configure Harbor tag retention and garbage collection.
- Put build cache and registry storage on a larger filesystem.
- Use small local PVC requests; this configuration uses 2 GiB pipeline workspaces.
- Remove only disposable developer caches after confirming they are not shared platform data.

## 14. Final acceptance checklist

```zsh
kubectl get nodes
kubectl get pods -A
kubectl get applications.argoproj.io -n argocd
kubectl get pipelinerun -n chigaji-apps-sample-express-app

./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  status sample-express-app --team chigaji-apps
```

The local exercise is complete when:

- All required platform deployments are ready.
- Vault is initialized and unsealed.
- No node has memory, PID, or disk pressure.
- The latest PipelineRun succeeded.
- The image is referenced by digest, scanned, signed, and attested.
- Argo CD reports `Synced` and `Healthy`.
- The application pod is ready and the four HTTP checks pass.
- Temporary root/admin tokens and temporary files are removed.

This local design deliberately trades production security and availability for reproducibility. Do not promote its HTTP endpoints, private-IP certificate exceptions, privileged BuildKit setting, service-specific interceptor image placement, or manually created Argo credential into production.
