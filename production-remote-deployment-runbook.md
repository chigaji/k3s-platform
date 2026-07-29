# Production remote-server deployment runbook

This runbook describes how to deploy the on-prem code-to-pod platform on remote production servers. It is intentionally stricter than the local k3s guide: production uses trusted DNS and TLS, durable storage, high availability, controlled credentials, tested backups, and image verification in enforcement mode.

Use [local-deployment-runbook.md](local-deployment-runbook.md) for the single-cluster lab. Do not copy its HTTP NodePorts, `sslip.io` names, privileged BuildKit workaround, manual repository credentials, private-IP registry realm, or permanent `Audit` mode into production.

## 1. Target architecture

A reasonable production baseline is:

- Three k3s server nodes using embedded etcd, spread across independent failure domains where possible.
- At least two worker nodes for application and CI workloads.
- A stable API load-balancer address in front of the k3s servers.
- Separate DNS names for Gitea, Harbor, Vault, webhooks, Argo CD, and application ingress.
- A supported CSI driver with durable volumes, expansion, snapshots, and the access modes required by the selected charts.
- External load balancing or a production ingress implementation.
- Central monitoring, alerting, logs, backups, and an off-cluster backup destination.

Example names used in this document:

```text
Kubernetes API: api.platform.example.com
Gitea: https://git.platform.example.com
Harbor: https://registry.platform.example.com
Vault: https://vault.platform.example.com
Webhooks: https://hooks.platform.example.com
Argo CD: https://argocd.platform.example.com
```

Replace them with names controlled by your organization.

## 2. Production decisions that must be made first

Record and approve these before provisioning:

| Area | Required decision |
|---|---|
| Ownership | Named platform owner, security owner, storage owner, DNS/PKI owner, and incident contact. |
| Failure domains | Which nodes, racks, zones, or sites may fail together. |
| Capacity | CPU, memory, ephemeral disk, registry growth, build concurrency, and retention forecast. |
| Storage | CSI class, replica policy, snapshot mechanism, backup destination, and restore RTO/RPO. |
| PKI | Public CA or internal CA, issuance method, rotation, revocation, and trust distribution. |
| Vault | Integrated storage topology, seal mechanism, key custody, authentication, audit devices, backup and recovery. |
| Exposure | Which services are public, private, VPN-only, or administrative-only. |
| Policy | Image signature identity, attestation requirements, vulnerability thresholds, and break-glass process. |
| Upgrades | Supported k3s/Kubernetes skew, component versions, maintenance window, canary process, and rollback. |

## 3. Infrastructure prerequisites

### Nodes

Use supported Linux releases with synchronized time, stable hostnames, static addresses or durable DHCP reservations, and forward/reverse DNS. Size nodes from measured workload demand, not the minimum needed to start pods.

Before installation, confirm on every node:

- Required kernel modules, cgroups, overlay filesystem, and container runtime prerequisites.
- Sufficient inode and disk capacity as well as byte capacity.
- NTP synchronization.
- No conflicting firewall manager or container runtime.
- SSH access through named administrative accounts and key authentication.
- `sudo` access governed by the organization's access policy.
- Operating-system patch and reboot procedures.

Keep build workloads away from control-plane and stateful platform workloads with labels, taints, affinities, priorities, resource quotas, and PodDisruptionBudgets.

### Network and firewall

Permit only the traffic required by the chosen k3s topology and installed components. At minimum, account for:

- Kubernetes API access through the load balancer.
- Server-to-server embedded etcd traffic.
- kubelet, overlay network, DNS, and metrics traffic.
- Ingress HTTPS.
- Node egress to approved image registries, source control, certificate endpoints, and update mirrors.
- SMTP, OIDC/LDAP, KMS/HSM, object storage, and monitoring endpoints when used.

Derive the exact ports from the pinned k3s version and selected CNI/load-balancer design. Do not expose etcd, kubelet, Vault storage ports, databases, or administrative NodePorts to the public internet.

### DNS and TLS

Create records before platform bootstrap. Certificates must contain the production DNS names and be trusted by:

- Administrators and CI clients.
- Every k3s node/container runtime.
- Tekton build and scan tasks.
- Argo CD and External Secrets.
- Gitea, Harbor, Vault, Kyverno/Cosign, and webhook clients.

If using an internal CA, distribute its chain through controlled OS and workload trust bundles. Passing `--gitea-ca-cert`, `--harbor-ca-cert`, and `--vault-ca-cert` to `platform-cli` does not eliminate the need for other clients to trust the same CA.

### Storage

Validate storage before installing stateful components:

```zsh
kubectl get storageclass
kubectl get csidriver
kubectl get volumesnapshotclass
```

Perform a test that creates, writes, snapshots, restores, expands, detaches, and reattaches a disposable volume. Confirm topology behavior after a node failure. Host-local storage without a documented recovery plan is not a production durability strategy.

## 4. Prepare the k3s bootstrapper inventory

Use the k3s bootstrapper in `/home/ronald/2026_projects/k3s-bootstrapper`. Start from its production example for a three-server embedded-etcd cluster, not the two-node demonstration inventory.

The inventory should contain:

- Three server entries and the required worker entries.
- Internal node addresses and the stable Kubernetes API endpoint.
- An exact, tested k3s version rather than a floating channel.
- A verified installer artifact/checksum.
- SSH host-key verification through managed `known_hosts` data.
- References to secret environment variables rather than embedded passwords or keys.
- Node labels and taints that implement workload placement.
- Registry mirror configuration only where it is actually required.

For Harbor in production, prefer `https://registry.platform.example.com` with a trusted certificate. Do not configure an HTTP mirror or `insecure_skip_verify` merely to make an initial test pass.

Review the plan and peer-review the inventory before applying it. Apply one change class at a time so a cluster, network, or registry failure is attributable.

After provisioning:

```zsh
export KUBECONFIG=/secure/path/production-kubeconfig.yaml

kubectl get nodes -o wide
kubectl get --raw='/readyz?verbose'
kubectl get --raw='/livez?verbose'
kubectl describe nodes | sed -n '/Conditions:/,/Addresses:/p'
```

All expected nodes must be ready, server nodes must form a healthy etcd quorum, and there must be at least three schedulable nodes unless the approved topology intentionally taints control-plane nodes and provides enough workers.

Protect the kubeconfig as a privileged credential. Use separate identity-provider-backed user credentials for ongoing operations instead of distributing an administrator kubeconfig.

## 5. Build and promote platform-cli

Build the CLI in a controlled CI job from a reviewed commit. Run the full test suite, capture provenance, and publish a checksum or signature for the binary:

```zsh
cd /home/ronald/2026_projects/platform-cli
GOMAXPROCS=2 go test -buildvcs=false ./...
GOMAXPROCS=2 go build -buildvcs=false -trimpath -o bin/platform-cli ./cmd/platform-cli
sha256sum bin/platform-cli
```

Pin every platform image and chart by approved version or immutable digest. Mirror dependencies into the production registry if the environment restricts internet egress. Scan and sign platform images, including the Gitea webhook interceptor.

Create a dedicated Harbor project for platform-owned images. Grant tenant namespaces read-only access through a scoped robot credential distributed by External Secrets. Do not place the shared interceptor in one application's Harbor project.

## 6. Create the production platform configuration

Create a reviewed production values directory and platform configuration from the repository defaults. Keep environment-specific material outside the generic local file.

The effective production configuration must have these properties:

- Gitea, Harbor, Vault, webhook, and Argo CD endpoints use trusted HTTPS DNS names.
- `allowInsecureHTTP` is false or absent.
- No production operation uses `--allow-insecure-http`.
- No correctly sized production operation uses `--allow-small-cluster`.
- Tekton installs the profile required by Pipelines and Triggers; `basic` is the proven baseline.
- BuildKit remains rootless with Kubernetes user namespaces enabled only when the node runtime/storage combination has passed a build test.
- The interceptor image comes from the dedicated platform project and is pinned by digest.
- PersistentVolume sizes, retention, replica counts, requests, limits, affinities, and PodDisruptionBudgets are production values.
- Ingress classes, TLS secrets/issuers, and DNS names are explicit.
- Default NetworkPolicies deny unintended traffic while permitting DNS and required service flows.
- Secrets never appear in committed values files.

Set a non-secret path variable:

```zsh
export PLATFORM_CONFIG=/secure/config/platform-production.yaml
export PLATFORM_BIN=/opt/platform/bin/platform-cli
```

Render or dry-run changes and archive the non-secret output with the change record:

```zsh
"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  --dry-run \
  install all
```

## 7. Install foundational services

Apply the platform only after DNS, TLS, storage, and node readiness gates pass:

```zsh
"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  install all
```

Monitor rollout state rather than repeatedly rerunning installation:

```zsh
kubectl get pods -A -w
```

Then inspect:

```zsh
"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  status

kubectl get pvc -A
kubectl get ingress -A
kubectl get certificates,certificaterequests -A
kubectl get events -A --sort-by=.lastTimestamp
```

Do not accept `Running` alone as success. Stateful systems must be ready, their PVCs bound, TLS valid, controllers leader-elected, and external URLs reachable from both users and cluster workloads.

## 8. Initialize and secure Vault

Production Vault requires a separate security runbook. At minimum:

1. Use Vault integrated storage with an HA topology appropriate to the cluster.
2. Configure TLS before initialization.
3. Prefer auto-unseal backed by a managed KMS or HSM.
4. If using Shamir sealing, initialize with an approved share/threshold policy such as five shares and threshold three.
5. Deliver shares to different authorized custodians over separate secure channels.
6. Never store enough shares to meet the threshold in the cluster, repository, one password manager account, or one person's possession.
7. Enable at least one durable Vault audit device and monitor it.
8. Take an encrypted raft snapshot and perform a restore exercise.

If Shamir unseal is used, submit distinct shares through the CLI's no-echo prompt:

```zsh
"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  bootstrap vault-unseal
```

An unseal share is not a root token. HTTP 400 during unseal usually means the submitted material is not a valid raw share or a share was repeated. HTTP 503 from the health endpoint normally means Vault remains sealed.

The initial root token exists to establish delegated administration. Do not use it for regular CLI operation. Create scoped, renewable credentials with short TTLs, validate them, and revoke the root token after the approved bootstrap and recovery verification is complete.

## 9. Bootstrap machine trust

Bootstrap needs initial administrative authority for Gitea, Harbor, and Vault. Retrieve each secret from its approved secret manager immediately before use. In zsh, prompt without echo:

```zsh
read -rs 'PLATFORM_CLI_HARBOR_ADMIN_PASSWORD?Harbor bootstrap admin password: '
print
export PLATFORM_CLI_HARBOR_ADMIN_PASSWORD

read -rs 'PLATFORM_CLI_VAULT_TOKEN?Vault bootstrap token: '
print
export PLATFORM_CLI_VAULT_TOKEN
```

Supply Gitea bootstrap credentials through the variable documented by the deployed CLI/configuration; do not place them on a command line or in a committed file.

Run bootstrap without development exemptions:

```zsh
"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  bootstrap \
  --gitea-url https://git.platform.example.com \
  --harbor-url https://registry.platform.example.com \
  --vault-address https://vault.platform.example.com
```

For a private CA, add the appropriate CA file flags:

```text
--gitea-ca-cert /secure/ca/platform-ca.pem
--harbor-ca-cert /secure/ca/platform-ca.pem
--vault-ca-cert /secure/ca/platform-ca.pem
```

Check state, then clear the shell:

```zsh
"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  bootstrap status

unset PLATFORM_CLI_HARBOR_ADMIN_PASSWORD
unset PLATFORM_CLI_VAULT_TOKEN
```

Verify each generated machine identity has only its required scope, a finite lifetime where supported, documented ownership, and a rotation procedure. The Gitea hardening step can fail when the administrative API credential is invalid, the API endpoint is wrong, the CA is untrusted, or the installed Gitea API behavior differs. Check server logs and API reachability, then retry with the current CLI; never solve it by granting the machine user permanent administrator access.

## 10. Configure GitOps repository authentication

Argo CD must authenticate to private Gitea repositories without a manually copied long-lived token. Store a scoped read credential in Vault and use External Secrets to produce an Argo CD `repo-creds` or repository Secret selected by the repository URL prefix.

Requirements:

- Read-only scope for deployment-manifest repositories.
- No Gitea admin or source-write privilege.
- Rotation that updates Argo CD without editing Applications.
- Secret labels/types expected by Argo CD.
- TLS verification using the production CA chain.
- Alerts for ExternalSecret errors and repository authentication failures.

Validate repository access from Argo CD before onboarding the first service. An Argo `Unauthorized` or `authentication required` condition is an authentication-plane failure, not a reason to make a repository public.

## 11. Validate the supply-chain path in Audit mode

Install image-verification policy in `Audit` first:

```zsh
"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  install policies --mode Audit
```

Create a non-production canary tenant and application. Use a scoped Vault operator token as `VAULT_TOKEN` for onboarding:

```zsh
read -rs 'VAULT_TOKEN?Platform Vault operator token: '
print
export VAULT_TOKEN

"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  onboard canary-app \
  --team platform-canary \
  --member chigaji

unset VAULT_TOKEN
```

Push a small reviewed application and verify the complete chain:

1. Gitea webhook authentication succeeds.
2. EventListener creates exactly one valid PipelineRun.
3. Source is cloned from the expected commit.
4. BuildKit produces an immutable digest.
5. Trivy completes under the approved threshold.
6. Cosign signs and attests the exact digest.
7. The GitOps repository is updated with the digest, never a mutable tag.
8. Argo CD reports `Synced` and `Healthy`.
9. Kyverno audit reports the expected signature decision without network or TLS errors.
10. The application passes readiness, functional, and rollback checks.

Test a deliberately unsigned image and a deliberately invalid signature in an isolated namespace. Confirm Audit reports both violations before enabling enforcement.

## 12. Enable enforcement

Enable `Enforce` only when all of these are true:

- Harbor's `WWW-Authenticate` realm is a trusted HTTPS DNS name, not a private IP.
- Cluster nodes and Kyverno trust the Harbor CA chain.
- The policy's signing identity/key matches the actual pipeline signature.
- Both signed and unsigned canary tests behave as designed.
- Exemptions are narrowly scoped, time-bounded, approved, and observable.
- A tested rollback command and break-glass owner are available.

Then apply:

```zsh
"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  install policies --mode Enforce
```

Immediately rerun both positive and negative tests. Do not leave production indefinitely in Audit because the private-IP realm problem from the lab was never corrected.

## 13. Onboard production services

For each service, require an owner, data classification, resource budget, SLO, ingress exposure, secret list, and rollback owner. Preview first:

```zsh
read -rs 'VAULT_TOKEN?Platform Vault operator token: '
print
export VAULT_TOKEN

"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  --dry-run \
  onboard SERVICE_NAME \
  --team TEAM_NAME \
  --member GITEA_USERNAME
```

After review, remove `--dry-run`. If a step fails after durable state is created, correct the external condition and rerun with `--resume`:

```zsh
"$PLATFORM_BIN" \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  onboard SERVICE_NAME \
  --team TEAM_NAME \
  --member GITEA_USERNAME \
  --resume

unset VAULT_TOKEN
```

Avoid deleting an entire tenant namespace to fix one failed object. The namespace contains durable onboarding state and potentially application data. Use `onboard cleanup` only after previewing its scope and confirming the service owner approves.

Production workload manifests should use numeric non-root UID/GID values, read-only root filesystems where possible, dropped capabilities, seccomp, explicit resources, probes, NetworkPolicies, PodDisruptionBudgets, topology spread, and immutable image digests. A named Docker user alone may not satisfy Kubernetes `runAsNonRoot`; numeric IDs avoid that ambiguity.

## 14. Observability and alerts

Collect platform metrics, Kubernetes events, controller logs, audit logs, and certificate status centrally. At minimum alert on:

- Node `NotReady`, `DiskPressure`, `MemoryPressure`, or filesystem/inode thresholds.
- Embedded etcd loss of quorum, latency, space exhaustion, or failed snapshots.
- Vault sealed state, leader loss, audit-device failure, low token TTL, or failed raft snapshots.
- Certificate expiry and failed issuance.
- Harbor registry/storage/database/Redis health and garbage-collection failures.
- Gitea database/storage health and webhook delivery failures.
- External Secrets synchronization errors.
- Argo CD degraded, out-of-sync, or repository-auth failures.
- Tekton failed/stuck runs and excessive PVC growth.
- Kyverno admission/controller unavailability or policy violations.
- Image signature/attestation verification failures.
- Backup age and restore-test failure.

Keep logs long enough to trace a source commit through webhook delivery, PipelineRun, image digest, manifest commit, Argo sync, admission decision, and deployment.

## 15. Backups and recovery

Back up state off-cluster and encrypt it with separately managed keys:

- k3s/embedded-etcd snapshots and cluster bootstrap material.
- Vault raft snapshots, configuration, audit records, and seal recovery procedure.
- Gitea repositories, database, attachments, LFS data, and configuration.
- Harbor database and registry object data using an application-consistent process.
- Argo CD, policy, External Secrets, and platform configuration stored declaratively in Git.
- Required CSI snapshots for application data.

Do not assume a PVC snapshot alone is application-consistent. Coordinate databases and stateful services with their supported backup method.

Run scheduled restore exercises into an isolated environment. Validate repository history, image pull by digest, Vault secret recovery, Argo reconciliation, and a real application request. A backup that has not been restored is not accepted evidence of recoverability.

## 16. Upgrade procedure

1. Read release notes for k3s, Kubernetes APIs, CRDs, charts, and platform-cli.
2. Confirm version compatibility and removal of deprecated APIs.
3. Take and verify fresh backups.
4. Test the exact upgrade in a production-like staging cluster.
5. Upgrade k3s server nodes one at a time while preserving etcd quorum, then workers.
6. Revalidate DNS, storage, CNI, ingress, and registry trust.
7. Upgrade platform components in dependency-aware order.
8. Run the canary supply-chain test in Audit or the approved policy mode.
9. Confirm alerts, backups, and rollbacks.
10. Record actual versions, image digests, duration, and anomalies.

Never combine an operating-system, k3s, storage, PKI, and all-platform-component upgrade in one unbounded change.

## 17. Troubleshooting guide

| Symptom | Likely cause | Production response |
|---|---|---|
| Nodes cannot join | API/LB DNS, firewall, clock, token, CA, or version mismatch | Test connectivity and name resolution from the node; compare exact versions and server logs. Do not disable TLS verification. |
| etcd loses quorum | Too many server failures or correlated placement | Stop changes, preserve surviving data, follow the tested etcd recovery plan, and avoid initializing a competing cluster. |
| TLS unknown-authority errors | Missing/incomplete CA chain or wrong hostname | Correct certificate SAN/chain and distribute trust to every client. Do not switch endpoints to HTTP. |
| Harbor pull says HTTPS client received HTTP response | Production registry endpoint or mirror is incorrectly configured | Correct Harbor TLS and node registry configuration. HTTP mirror is a lab-only workaround. |
| Harbor ImagePullBackOff/401 | Missing scoped pull secret, wrong project permission, or expired robot token | Inspect pod events and ExternalSecret state; rotate the scoped credential. Do not use Harbor admin credentials. |
| Vault is sealed | Auto-unseal/KMS failure or Shamir shares have not met threshold | Check KMS/HSM availability and Vault logs; invoke the approved custodian procedure. Never put shares in Kubernetes Secrets for convenience. |
| Vault unseal returns 400 | Invalid, labelled, repeated, or wrong-cluster share | Verify cluster identity and submit a distinct raw share through the no-echo prompt. |
| Vault API returns 403/401 | Token lacks policy, expired, was revoked, or addresses the wrong cluster | Use lookup-self while valid, inspect audit logs, and mint the correct scoped token. Do not fall back to root for routine work. |
| Gitea machine-user hardening fails | Admin API auth, CA, endpoint, version behavior, or insufficient bootstrap permission | Inspect Gitea audit/server logs and current API behavior; rerun the current CLI after correction. Do not retain admin privilege on the machine user. |
| Argo CD repository unauthorized | Missing/expired repo-creds, URL-prefix mismatch, or CA trust failure | Check ExternalSecret, Secret labels/type, URL matching, and Argo repo-server logs. Keep repositories private. |
| Argo Application cannot create namespace | Application requested cluster-scoped namespace creation outside AppProject policy | Let platform onboarding own namespaces; omit `CreateNamespace=true`. |
| Argo is OutOfSync/Degraded | Invalid manifest, failed admission, unavailable image, or health-check mismatch | Inspect Application conditions, resource diff, events, and Kyverno response before syncing again. |
| EventListener CrashLoop/forbidden | Missing Trigger RBAC or invalid generated resources | Restore the current least-privilege RBAC; inspect listener and trigger-controller logs. |
| No PipelineRun after push | Webhook delivery/DNS/TLS/auth failure, listener not ready, or interceptor failure | Trace the Gitea delivery, ingress, interceptor logs, listener status, and Trigger resources in order. |
| Pipeline build fails on idmapped mounts | Node kernel/runtime/storage does not support the configured rootless mode | Move builds to validated worker pools or correct runtime/storage support. Do not make privileged BuildKit the default production fix. |
| Trivy cannot write cache | Workspace ownership or volume permissions are wrong | Use a writable workspace cache and numeric security context; preserve scanner isolation. |
| Trivy reports runtime tool CVEs | Build/package managers were copied into the runtime image | Use a multistage build or remove unnecessary tools; update dependencies and rescan. Do not waive broad classes of findings. |
| Cosign script path is missing | Distroless Cosign was launched through a Tekton shell script | Use direct `/ko-app/cosign` invocation. |
| Cosign/TUF/Rekor is unavailable | Egress, trust roots, or transparency-log design is incomplete | Follow the approved online/offline signing design. Do not silently disable transparency evidence in production. |
| Kyverno rejects registry realm as private/link-local | Harbor advertises a private-IP authentication realm | Fix Harbor external URL, DNS, ingress, and TLS. Do not weaken verifier networking or leave policy in Audit. |
| Kyverno blocks all admissions | Policy/controller/webhook failure or expired webhook certificates | Invoke admission break-glass only under the approved procedure, restore controller/cert health, and audit every bypass. |
| Pod fails `runAsNonRoot` with named user | Kubernetes cannot verify a named image user is non-root | Use numeric `runAsUser` and `runAsGroup` matching the image. |
| PVC Pending | Wrong StorageClass, access mode, topology, quota, or capacity | Inspect PVC events, CSI controller/node logs, and topology. Do not switch stateful data to `emptyDir`. |
| Node DiskPressure | Unbounded PipelineRuns/PVCs, build cache, logs, images, or registry data | Halt new builds, identify ownership, apply retention/GC, add capacity, and restore evicted controllers. Preserve stateful PVCs. |
| Reconciliation conflicts with an old managed Pipeline | API defaulting/admission changed the existing object | Compare ownership and diff, back up the object, replace only the managed Pipeline during a controlled change, then `--resume`. |

## 18. Security and reliability gates

Production is ready only when all gates below have evidence:

- Three-server control-plane quorum and sufficient schedulable worker capacity.
- Node, storage, and zone failure tests complete without data loss beyond the approved RPO.
- Trusted TLS on every endpoint; no insecure HTTP exceptions.
- Vault auto-unseal or tested multi-custodian unseal, audit logging, snapshot, restore, and root-token retirement.
- Scoped, rotated machine credentials for Gitea, Harbor, Vault, and Argo CD.
- Dedicated platform registry project and functioning pull credentials.
- Successful signed/attested canary deployment by immutable digest.
- Unsigned and invalidly signed images rejected in `Enforce` mode.
- NetworkPolicies, admission policies, Pod security contexts, quotas, and workload placement tested.
- Monitoring, paging, log retention, backup age alerts, and certificate expiry alerts active.
- Restore, rollback, and break-glass exercises completed and recorded.
- Capacity plan includes build bursts, registry retention, logs, PVCs, and at least 20% operational headroom.

## 19. Recommended rollout sequence

1. Build a staging cluster with production-equivalent DNS, TLS, storage, and topology.
2. Complete bootstrap and the canary path in Audit.
3. Correct every trust, identity, and registry-realm warning.
4. Prove enforcement with positive and negative tests.
5. Perform backup/restore and node-failure exercises.
6. Provision production from reviewed inventories and pinned artifacts.
7. Bootstrap delegated machine identities and retire initial admin credentials.
8. Run the canary application in Audit, then enable Enforce.
9. Onboard a low-risk production service first.
10. Expand service adoption in batches while monitoring capacity and controller error rates.

The strongest lesson from the local deployment is that many apparent application problems were actually trust, storage, admission, or node-capacity problems. Production readiness depends on making those layers explicit and observable rather than preserving the shortcuts that made a one-node lab convenient.
