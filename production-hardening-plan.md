# Production hardening implementation plan

This branch converts the issues found during the sample Express deployment into ten tracked production changes. The example configuration is intentionally secret-free and still requires reviewed DNS, PKI, storage, external database, backup, and monitoring choices.

| # | Recommendation | Implementation on `production-fix` | Remaining deployment work |
|---|---|---|---|
| 1 | Separate operator and in-cluster endpoints | Added Gitea/Vault workload endpoints and a distinct Harbor registry host. Ingress class/provider are configurable. | Provision production DNS, load balancers, and NetworkPolicies. |
| 2 | Use trusted TLS everywhere | Added a workload CA bundle, Vault SecretStore CA references, pipeline CA mounts, Argo CD Gitea trust, and cert-manager webhook Certificate generation. | Install cert-manager, create the named issuer, and distribute the CA to k3s/containerd nodes. |
| 3 | Replace saved expiring Vault tokens | Bootstrap enables Kubernetes auth and AppRole with a scoped operator policy. Runtime accepts `VAULT_ROLE_ID` plus `VAULT_SECRET_ID` and obtains/caches a short-lived token. | Deliver RoleID/SecretID through the organization's secret manager and rotate SecretIDs. |
| 4 | Give Argo CD private-repository access automatically | Onboarding creates a Vault Kubernetes role, SecretStore, ExternalSecret, and Argo CD `repo-creds` Secret. | Rotate existing Gitea machine credentials once after upgrading. |
| 5 | Separate Gitea credentials by purpose | Bootstrap creates control, source-read, and GitOps-write PATs. Tekton and Argo consume only the required PAT field. | Configure branch protection to permit the promotion identity or move promotion to reviewed pull requests. |
| 6 | Make policy enforcement compatible with CI | Kyverno workload rules exclude Tekton PipelineRun and platform EventListener pods while continuing to enforce signed application images. | Add admission tests that prove arbitrary tenant pods cannot obtain this exemption. |
| 7 | Make promotion concurrency safe | Promotion checks source freshness, retries bounded push races, rebases safe changes, and refuses conflicts. | Decide whether production requires a pull-request approval gate. |
| 8 | Bound CI object and PVC growth | Tekton Operator pruning is enabled and managed namespaces declare per-resource retention. | Confirm the installed Tekton Operator version supports the configured pruner and alert on pruning failures. |
| 9 | Supply a reviewed HA/observable baseline | Added `configs/production-example` with multi-replica controller values and ServiceMonitor hooks where supported. | Select external PostgreSQL/Redis/object storage, install the monitoring stack, set alerts, and run restore tests. |
| 10 | Make release and canary validation portable | Added static linux/amd64 and linux/arm64 build targets plus a repeatable production canary script. | Run builds in CI, sign artifacts, mirror pinned images, and execute the canary during every release. |

## Operator AppRole setup

After bootstrap, use a tightly controlled bootstrap session to obtain the non-secret RoleID and mint a SecretID. Do not commit either value:

```sh
vault read -field=role_id auth/approle/role/platform-cli-operator/role-id
vault write -f -field=secret_id auth/approle/role/platform-cli-operator/secret-id

export VAULT_ROLE_ID='...'
export VAULT_SECRET_ID='...'
unset VAULT_TOKEN
```

The CLI logs in for the command and caches the returned token only in process memory until its lease nears expiry. The configured SecretID TTL is 30 days; rotate it before expiry and revoke the old accessor.

## Production gate

Before applying the example values, replace all example names/digests, provide `platform-ca.crt`, validate Helm values against the pinned chart versions, and test on a production-equivalent staging cluster. Run `make verify`, server-side dry runs, an application push/build/sign/promote/sync cycle, a rejected unsigned-image test, a node failure test, and an isolated restore exercise.
