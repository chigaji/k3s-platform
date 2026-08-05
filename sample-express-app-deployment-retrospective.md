# Sample Express application deployment retrospective

Date: 2026-08-04  
Environment: single-node local k3s lab  
Service: `sample-express-app`  
Team: `chigaji-apps`

## Outcome

The end-to-end deployment ultimately succeeded:

- Gitea contained the source and GitOps repositories.
- Tekton cloned source revision `0bf0e44bde23a6b8b4d82a56fbc86c608238baf3`.
- BuildKit pushed the application image to Harbor.
- Trivy scanned the immutable image.
- Cosign signed the image and attached provenance.
- The successful PipelineRun exposed image digest `sha256:c2636bc095a4e3186be813879df25057a2bbbe034bbad84cbd853bcb75790728`.
- The digest was committed to the GitOps repository.
- Argo CD reached `Synced / Healthy`.
- `deployment/sample-express-app` reached `1/1` available and its pod reached `Running / Ready`.

This was a successful lab deployment, but it required several manual recovery steps that should become automated or more clearly reported.

## Issue summary

| Stage | Symptom | Root cause | Resolution |
|---|---|---|---|
| Bootstrap configuration | `Vault, Gitea, and Harbor endpoints are required` | Bootstrap did not receive usable endpoint configuration. | Used `configs/local-k3s/platform.yaml`, which declares all three endpoints, and consistently passed it with `--config`. |
| Vault bootstrap | `list Vault mounts` failed and direct `/v1/sys/mounts` returned HTTP 403 | The supplied Vault token did not have bootstrap-level system permissions. | Used the Vault root/bootstrap token only for bootstrap configuration, then removed it from the environment. |
| Insecure local endpoints | `bootstrap status` rejected `http://192.168.0.7:30040` | Plain HTTP is rejected unless the local-lab exception is explicitly enabled. | Used the local config with `allowInsecureHTTP: true`; bootstrap commands also used `--allow-insecure-http` where required. |
| Component installation | `install all` appeared idle for a long time | Controller and chart reconciliation produced little terminal progress while waiting for readiness. | Used a 30-minute timeout and observed Kubernetes deployments and pods separately. |
| Signing policy installation | `read signing public key from Vault` | Signing material had not converged because bootstrap was incomplete after Vault unseal/credential failures. | Unsealed Vault, completed bootstrap, confirmed signing state, then installed policies in `Audit` mode. |
| Gitea readiness/onboarding | Gitea appeared not ready; onboarding failed to obtain a Gitea credential | The platform machine credential was missing, invalid, or unavailable from Vault. | Completed Gitea credential bootstrap and stored the scoped machine credential in Vault. |
| Harbor onboarding | `Harbor API returned HTTP 403` | The credential used by onboarding lacked permission for one or more Harbor project inspection/reconciliation APIs. | Temporarily supplied `PLATFORM_CLI_HARBOR_ADMIN_PASSWORD` from `secret/harbor-bootstrap` for reconciliation, then immediately unset it. |
| Vault onboarding | `write Vault Kubernetes role` failed | The runtime token lacked policy and Kubernetes-auth-role management capabilities. | Created a team-scoped `platform-cli-operator` policy and minted a one-hour token exposed as `VAULT_TOKEN`. |
| Operator token lifecycle | The expected operator policy returned HTTP 404 and no token file existed | Bootstrap did not persist a reusable onboarding token, `/tmp` state was absent, and the operator ACL policy did not exist. | Created the scoped policy using the root token, minted a short-lived child token, stored it temporarily with mode `0600`, and used it only for reconciliation. |
| HTTP Harbor access | Docker reported `HTTP response to HTTPS client` | Docker assumes HTTPS, while the lab Harbor NodePort serves plain HTTP. | Configured the k3s/containerd registry mirror for the HTTP endpoint. Docker clients require an insecure-registry configuration if used directly. |
| Webhook image pull | `sample-express-app-webhook-auth` entered `ImagePullBackOff` | The interceptor image was in private HTTP Harbor and initially lacked a working registry path/pull setup. | Built and pinned the interceptor image, configured the node’s HTTP registry mirror, and reconciled `harbor-pull`. |
| Webhook rollout | Deployment exceeded its progress deadline | The webhook-auth pods could not become ready while their image could not be pulled. | Fixed registry access and pull credentials, then verified both replicas ready. |
| Vulnerability scan | Earlier PipelineRuns failed during scanning | The runtime image retained vulnerable Node package-management tools that the running service did not need. | Used `npm ci`, cleaned its cache, and removed npm, Corepack, and Yarn from the runtime image before rebuilding. |
| Cosign preparation | Sign task failed writing `/workspace/source/.docker/config.json` with `Permission denied` | Rootful BuildKit created `.docker` as root, while the signing preparation step ran as UID 1000 and Cosign ran as UID 65532. | Changed generated Pipelines to use a separate writable `/workspace/source/.cosign-docker` directory for Cosign credentials. |
| Pipeline reconciliation | The live Pipeline still contained the old `.docker` signing script after rebuilding the CLI | Onboarding reconciliation stopped at the preceding Harbor 403, so it never reached the Tekton drift check. | Resumed onboarding with the temporary Harbor admin override; Tekton then reconciled the corrected Pipeline. |
| Pipeline retry | Existing failed PipelineRuns continued using the broken script | A PipelineRun snapshots its Pipeline specification when it is created. Updating the Pipeline does not mutate an existing run. | Created a new PipelineRun after verifying the live Pipeline used `.cosign-docker`. |
| Status interpretation | Status showed `Build=False`, `Runtime 3/10 Pods ready`, `Rollout NotFound`, and `Policy NoResults` | The latest known run was historical and failed; completed Tekton task pods were counted as unready runtime pods; the app used a Deployment rather than Argo Rollout; no application pod yet existed to generate a verification report. | Inspected PipelineRuns, workload-labelled pods, Argo conditions, and PolicyReports independently instead of treating every status row as one active failure. |
| Argo repository access | Argo CD reported `authentication required: Unauthorized` | No repository credential existed for the private Gitea manifests repository. | Created an Argo CD repository Secret with a Gitea credential and the `argocd.argoproj.io/secret-type=repository` label. |
| GitOps content | Argo CD reported `overlays/prod: app path does not exist` | Onboarding created the repository and ownership marker but did not seed deployable manifests. | Added a Deployment, Service, and Kustomization under `overlays/prod`. |
| Git push | Argo remained `Unknown / Healthy` after local manifests were committed | Commit `f0c3c80` existed on local `main`, while `origin/main` still pointed to `7228c83`; the push had not completed. | Pushed local `main` to Gitea and forced an Argo CD refresh. |
| Image promotion | The signed image did not automatically reach GitOps | The current Pipeline ends after signing and exposes `image-digest`; it does not update the manifests repository. | Manually promoted the successful digest into the Deployment and pushed the GitOps commit. |

## Detailed lessons

### 1. Bootstrap credentials and runtime credentials are different

Three Vault credential roles appeared during this deployment:

- `PLATFORM_CLI_VAULT_TOKEN`: bootstrap-only authority, normally the root/bootstrap token in this lab.
- `VAULT_TOKEN`: short-lived, team-scoped operator authority for onboarding and reconciliation.
- Kubernetes-auth tokens: issued by Vault to External Secrets through service accounts and Vault roles.

Using one token for all three purposes either caused HTTP 403 responses or granted excessive authority. Bootstrap secrets must be unset immediately after bootstrap. Operator tokens should have short TTLs and be revoked after use.

The team-scoped operator policy needed to:

- Read the Gitea, Harbor, and signing machine material under `kv/data/platform-cli/control-plane`.
- Manage generated service credentials below `kv/data/platform-cli/services/chigaji-apps`.
- Reconcile only `svc-chigaji-apps-*` ACL policies.
- Reconcile only `svc-chigaji-apps-*` Kubernetes auth roles.

It did not need access to arbitrary application secret values under other teams.

### 2. The Harbor machine identity is not yet sufficient for every reconciliation API

The stored Harbor machine robot could perform some project and robot operations, but project inspection still returned HTTP 403. The runtime already supports a Harbor admin password override, which allowed the operation to converge, but this is a recovery mechanism rather than the desired steady state.

The durable fix is to align the bootstrap-created Harbor robot permissions with every endpoint used by `InspectProject`, `EnsureProject`, `InspectRobot`, retention inspection, and quota inspection. Tests should exercise those operations against the supported Harbor version using the robot credential, not only the administrator credential.

### 3. Shared Tekton workspaces cross security boundaries

The local Pipeline deliberately uses different users:

- Root for the privileged local BuildKit fallback.
- UID 1000 for clone, scan, and preparation scripts.
- UID 65532 for the distroless Cosign image.

Reusing a root-owned configuration directory across those steps caused the signing failure. Separate directories are safer than attempting recursive ownership changes:

```text
/workspace/source/.docker         BuildKit only
/workspace/source/.cosign-docker  signing and attestation only
```

The regression test now requires `.cosign-docker` and rejects Cosign configurations that point back to `.docker`.

### 4. Reconciliation is ordered and stops on the first failed dependency

The durable onboarding steps are ordered:

1. Gitea repositories
2. Harbor project
3. Vault path and policy
4. Tekton wiring
5. Argo CD application

Although the status table retained earlier `Complete` values, a new resume stopped at Harbor and therefore never checked whether Tekton had drifted. This explained why rebuilding the CLI alone did not update the live Pipeline.

After any code change to a later step, all preceding steps must first pass inspection. The live object—not the local generator—must be verified before starting a new workload run.

### 5. CI success originally did not imply deployment

The original delivery boundary was:

```text
source push
  -> build
  -> immutable digest
  -> scan
  -> sign and attest
  -> PipelineRun result
  -> manual GitOps promotion (subsequently automated)
  -> Argo CD sync
  -> application pod
```

The successful digest was read from:

```zsh
kubectl get pipelinerun PIPELINE_RUN \
  -n chigaji-apps-sample-express-app \
  -o jsonpath='{.status.results[?(@.name=="image-digest")].value}{"\n"}'
```

That digest is an OCI image manifest digest returned by Harbor after BuildKit pushed the image. It is not the Git commit SHA.

This was the behavior during the original deployment. It has since been addressed in the generated Pipeline: a final `promote` task now updates and pushes the GitOps Deployment after signing succeeds. The task skips stale PipelineRuns whose source revision is no longer the branch head and makes no commit when the requested digest is already present.

### 6. `Unknown / Healthy` is not contradictory

Argo CD can report existing live resources as healthy while comparison is unknown. During this deployment:

- `Healthy` referred to resources Argo could already observe.
- `Unknown` meant Argo could not generate desired state because authentication or the configured path failed.

The Application’s `.status.conditions` contained the actionable cause. Watching only the two summary columns hid it.

## Product improvement backlog

The following changes would remove most manual recovery:

1. Add endpoint preflight output showing the resolved Vault, Gitea, and Harbor endpoints before bootstrap starts.
2. Propagate the configured local HTTP exception consistently to read-only bootstrap/status commands.
3. Add visible progress and current readiness target to long-running component installation.
4. Provision a scoped operator authentication method or token role during bootstrap instead of relying on a manually created ACL policy.
5. Expand and integration-test the Harbor machine identity so it can perform every required project, quota, retention, and robot reconciliation operation without an admin override.
6. Generate Argo CD repository credentials through Vault and External Secrets rather than a manually copied Secret.
7. Optionally seed a reviewed GitOps repository template containing the required `overlays/prod` path.
8. Completed locally: add an idempotent promotion task with stale-revision protection and an auditable commit. Production still needs a separate manifests-only identity and an explicit branch-protection/pull-request policy.
9. Change runtime status to exclude terminal Tekton task pods from application readiness counts.
10. Distinguish historical failed builds from the currently deployed successful build in service status.
11. Report `Deployment workflow` instead of an unknown/error-like Rollout condition when a service intentionally does not use Argo Rollouts.
12. Explain that `Policy NoResults` is expected before workload admission and identify whether policy mode is `Audit` or `Enforce`.
13. Add an onboarding completion warning when the GitOps repository lacks the configured application path.
14. Add a CLI command to create or retrigger a PipelineRun, avoiding hand-written PipelineRun manifests.
15. Retain the cross-UID Tekton workspace regression test and add an end-to-end test that executes the generated task security contexts.

## Diagnostic commands that proved useful

### Show the actual Argo CD comparison error

```zsh
kubectl get application chigaji-apps-sample-express-app \
  -n argocd \
  -o json | jq '{sync:.status.sync, health:.status.health, conditions:.status.conditions}'
```

### Verify that the live Pipeline has the Cosign fix

```zsh
kubectl get pipeline sample-express-app \
  -n chigaji-apps-sample-express-app \
  -o json |
jq -r '
  .spec.tasks[]
  | select(.name=="sign-and-attest")
  | .taskSpec.steps[]
  | .name as $step
  | (.env // [])[]
  | select(.name=="DOCKER_CONFIG")
  | "\($step): \(.value)"
'
```

Expected:

```text
sign: /workspace/source/.cosign-docker
attest: /workspace/source/.cosign-docker
```

### List PipelineRuns without assuming generated names

```zsh
kubectl get pipelinerun \
  -n chigaji-apps-sample-express-app \
  --sort-by=.metadata.creationTimestamp
```

### Inspect only the application workload

```zsh
kubectl get deployment,pod,service \
  -n chigaji-apps-sample-express-app \
  -l app.kubernetes.io/name=sample-express-app \
  -o wide
```

This avoids treating completed Tekton pods as failed application replicas.

### Verify the final deployment

```zsh
kubectl rollout status deployment/sample-express-app \
  -n chigaji-apps-sample-express-app \
  --timeout=5m

kubectl get application chigaji-apps-sample-express-app \
  -n argocd
```

Expected final state:

```text
Deployment: 1/1 available
Argo CD: Synced / Healthy
```

## Security notes

- No root token, unseal share, Harbor password, Gitea token, robot secret, webhook HMAC, or private signing material belongs in this document or Git history.
- Do not store credentials in Git remote URLs.
- Use `read -rs` for interactive secret input and unset secret-bearing variables immediately after the operation.
- Files containing temporary tokens must use mode `0600` and should be revoked and removed when no longer needed.
- Plain HTTP endpoints, privileged BuildKit, manual Vault unseal, and Kyverno `Audit` mode are local-lab compromises. They must not be copied into a production design.
