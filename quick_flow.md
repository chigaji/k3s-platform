# Platform flow: source code to a running pod

This document explains how `platform-cli` turns the `sample-express-app` source repository into a running Kubernetes pod. It describes the implementation exercised on the local k3s cluster, including automatic GitOps digest promotion.

## One-minute summary

There are three distinct phases:

1. **Install and bootstrap the shared platform.** `platform-cli` installs Gitea, Harbor, Vault, Tekton, Argo CD, External Secrets, Kyverno, ingress, and supporting controllers. Bootstrap replaces initial administrator credentials with scoped machine identities and stores operational credentials in Vault.
2. **Onboard the service once.** For `sample-express-app`, the CLI creates two private Gitea repositories, a private Harbor project, Vault policies and credentials, a service namespace, webhook and pipeline resources, and an Argo CD Application. The CLI records every completed step in Kubernetes so onboarding can resume safely.
3. **Deliver every code change.** A push to `main` is authenticated by the webhook proxy and converted into a Tekton PipelineRun. Tekton clones the exact commit, builds and pushes an image, scans it, signs and attests its immutable digest, and commits that digest to the manifests repository. Argo CD reads the commit, Kyverno verifies the proposed pod, and Kubernetes starts it from Harbor.

The shortest representation is:

```text
developer push
    -> Gitea webhook
    -> authenticated Tekton trigger
    -> clone exact commit
    -> build and push image to Harbor
    -> Trivy scan
    -> Cosign signature + SLSA provenance
    -> promote digest to manifests repository
    -> Argo CD sync
    -> Kyverno admission verification
    -> kubelet pulls digest
    -> sample-express-app pod becomes Ready
```

## Names created for the Express example

The command:

```zsh
platform-cli onboard sample-express-app \
  --team chigaji-apps \
  --member chigaji
```

derives these identities deterministically:

| Purpose | Generated name |
|---|---|
| Gitea organization | `chigaji-apps` |
| Gitea developer team | `developers` |
| Source repository | `chigaji-apps/app-sample-express-app` |
| GitOps repository | `chigaji-apps/manifests-sample-express-app` |
| Harbor project | `chigaji-apps-sample-express-app` |
| Image repository | `192.168.0.7:30032/chigaji-apps-sample-express-app/sample-express-app` in the local lab |
| Kubernetes namespace | `chigaji-apps-sample-express-app` |
| Tekton Pipeline | `sample-express-app` |
| EventListener | `sample-express-app` |
| Webhook authentication deployment | `sample-express-app-webhook-auth` |
| Argo CD project | `team-chigaji-apps` |
| Argo CD Application | `chigaji-apps-sample-express-app` |
| GitOps path watched by Argo CD | `overlays/prod` on `main` |
| Application Vault API path | `kv/data/teams/chigaji-apps/services/sample-express-app/...` |
| Platform-generated credential path | `kv/platform-cli/services/chigaji-apps/sample-express-app/...` |

The repeated team/service naming is deliberate. It makes ownership visible across Git, registry, Vault, and Kubernetes and lets `platform-cli status` correlate them.

## Complete logical architecture

```mermaid
flowchart LR
    classDef human fill:#fff4cc,stroke:#9a7200,color:#222
    classDef git fill:#dbeafe,stroke:#2563eb,color:#111
    classDef supply fill:#ede9fe,stroke:#7c3aed,color:#111
    classDef security fill:#fee2e2,stroke:#dc2626,color:#111
    classDef runtime fill:#dcfce7,stroke:#16a34a,color:#111
    classDef state fill:#f3f4f6,stroke:#4b5563,color:#111

    DEV[Developer: chigaji]:::human
    CLI[platform-cli]:::human

    subgraph GIT[Gitea]
      SRC[app-sample-express-app]:::git
      MAN[manifests-sample-express-app<br/>overlays/prod]:::git
      HOOK[Push webhook]:::git
    end

    subgraph CI[Service namespace: chigaji-apps-sample-express-app]
      AUTH[Webhook HMAC proxy]:::security
      EL[Tekton EventListener]:::supply
      PR[PipelineRun]:::supply
      CLONE[Clone exact commit]:::supply
      BUILD[BuildKit build + push]:::supply
      SCAN[Trivy HIGH/CRITICAL scan]:::security
      SIGN[Cosign sign + attest]:::security
      ESO[External Secrets]:::security
    end

    subgraph REG[Harbor]
      PROJ[Private project<br/>chigaji-apps-sample-express-app]:::supply
      IMG[Image by sha256 digest]:::supply
      SIG[Signature + provenance artifacts]:::security
    end

    subgraph SEC[Vault]
      ROBOT[Harbor robot credential]:::security
      HMAC[Webhook HMAC]:::security
      KEY[Cosign key material]:::security
      APPSEC[Application secret paths]:::security
    end

    subgraph CD[GitOps and admission]
      ARGO[Argo CD Application]:::git
      KYV[Kyverno admission policy]:::security
      API[Kubernetes API server]:::runtime
    end

    subgraph RUN[Application runtime]
      DEP[Deployment]:::runtime
      POD[sample-express-app Pod]:::runtime
      SVC[Service]:::runtime
      USER[Client request]:::human
    end

    STATE[Durable onboarding state<br/>ConfigMap + Lease]:::state

    CLI -->|onboard/reconcile| SRC
    CLI --> MAN
    CLI --> PROJ
    CLI --> ROBOT
    CLI --> HMAC
    CLI --> PR
    CLI --> ARGO
    CLI --> STATE

    DEV -->|git push main| SRC
    SRC --> HOOK -->|HTTPS POST| AUTH
    HMAC -->|synced as webhook-hmac| ESO --> AUTH
    AUTH -->|valid payload only| EL --> PR
    PR --> CLONE --> BUILD --> SCAN --> SIGN
    ROBOT -->|synced as harbor-auth/pull| ESO
    KEY -->|synced as cosign-signing| ESO
    ESO --> BUILD
    ESO --> SCAN
    ESO --> SIGN
    BUILD --> IMG
    SCAN --> IMG
    SIGN --> SIG
    IMG --- PROJ

    SIGN -->|digest output| PROMOTE[Promotion step<br/>currently operator-managed]:::human
    PROMOTE -->|commit digest| MAN
    MAN --> ARGO -->|desired resources| API
    API -->|admission review| KYV
    KYV -->|read public key + verify<br/>Harbor digest/signature/provenance| SIG
    KYV -->|allow or deny| API
    API --> DEP --> POD
    IMG -->|containerd pull by digest| POD
    APPSEC -->|ExternalSecret when declared| ESO -->|Kubernetes Secret| POD
    USER --> SVC --> POD
```

The diagram separates **CI** from **CD**. Tekton proves what artifact was built. Git is the desired-state boundary. Argo CD, not the CI job, writes application resources to Kubernetes.

## Phase 0: install and bootstrap the shared platform

Installation establishes controllers and APIs. Bootstrap establishes identities and trust.

```mermaid
sequenceDiagram
    autonumber
    actor Operator
    participant CLI as platform-cli
    participant K8s as k3s / Kubernetes
    participant G as Gitea
    participant H as Harbor
    participant V as Vault

    Operator->>CLI: install all
    CLI->>K8s: Install/reconcile shared components and CRDs
    K8s-->>CLI: Readiness and rollout state
    Operator->>V: Initialize and unseal Vault
    Operator->>CLI: bootstrap with initial admin credentials
    CLI->>G: Create and harden scoped machine user/token
    CLI->>H: Create scoped platform robot credential
    CLI->>V: Configure auth, policies, roles, and signing material
    CLI->>V: Store generated machine credentials
    CLI-->>Operator: Bootstrap state and recovery material handling
    Operator->>CLI: Remove/revoke temporary bootstrap credentials
```

The shared control plane contains:

- **Gitea:** authoritative source and deployment-manifest Git repositories.
- **Harbor:** private OCI registry and storage for images, signatures, and attestations.
- **Vault:** source of truth for machine and application secrets.
- **External Secrets Operator (ESO):** controlled bridge from Vault to namespaced Kubernetes Secrets.
- **Tekton Pipelines and Triggers:** event-driven CI execution.
- **Argo CD:** continuous reconciliation from the manifests repository to Kubernetes.
- **Kyverno:** admission-time policy enforcement for the final pod definition and image evidence.
- **Traefik/Ingress:** HTTPS entry point for Gitea webhook delivery and, when configured, applications.

The CLI is not a permanently running controller. Each invocation is a short-lived reconciler. Durable bootstrap/onboarding state lives in Kubernetes, while credentials live in Vault.

## Phase 1: onboard `sample-express-app`

Onboarding is an ordered, resumable five-system transaction:

```mermaid
flowchart TB
    START[platform-cli onboard sample-express-app] --> GATE{Preflight guardrails healthy?}
    GATE -->|No| STOP[Stop without later steps<br/>Fix cluster/Kyverno/Vault and resume]
    GATE -->|Yes| LOCK[Acquire service lease<br/>Create durable state]
    LOCK --> GITEA[1. Gitea]
    GITEA --> HARBOR[2. Harbor]
    HARBOR --> VAULT[3. Vault]
    VAULT --> TEKTON[4. Tekton + webhook]
    TEKTON --> ARGO[5. Argo CD]
    ARGO --> DONE[Mark onboarding Complete]

    GITEA -.checkpoint.-> STATE[(Onboarding ConfigMap)]
    HARBOR -.checkpoint.-> STATE
    VAULT -.checkpoint.-> STATE
    TEKTON -.checkpoint.-> STATE
    ARGO -.checkpoint.-> STATE
    STOP -->|platform-cli onboard ... --resume| GATE
```

### Step 1: Gitea tenant and repositories

The CLI ensures:

- Private organization `chigaji-apps`.
- Team `developers` with write access to repository code but no permission to create arbitrary repositories.
- Membership for `chigaji`.
- Private source repository `app-sample-express-app`.
- Private desired-state repository `manifests-sample-express-app`.
- `.platform-cli/identity.yaml` in both repositories, containing the cluster UID, team, service, specification digest, and template version.

This ownership marker lets later reconciliation distinguish a resource managed by this platform from an unrelated resource with the same name.

### Step 2: Harbor project and robot

The CLI creates private project `chigaji-apps-sample-express-app` with:

- Storage quota.
- Scan-on-push.
- Retention policy.
- A project-scoped robot account named from `tekton-chigaji-apps-sample-express-app`.
- Only the repository pull/push, artifact read, and scan create/read permissions required by the pipeline.

The robot secret is treated as one-time material. It is handed to Vault and wiped from CLI memory after use.

### Step 3: Vault access and generated credentials

The CLI creates two access planes:

```mermaid
flowchart LR
    subgraph VAULT[Vault KV and Kubernetes auth]
      APPPATH[teams/chigaji-apps/services/sample-express-app/*]
      HARBOR[platform-cli/services/.../harbor]
      WEBHOOK[platform-cli/services/.../webhook]
      SIGNING[platform-cli/control-plane/signing]
      GITEA[platform-cli/control-plane/gitea]
      APPROLE[svc-chigaji-apps-sample-express-app-eso]
      PIPEROLE[svc-chigaji-apps-sample-express-app-pipeline]
    end

    subgraph NS[Kubernetes service namespace]
      SA[ServiceAccount: external-secrets]
      STORE1[SecretStore: vault]
      STORE2[SecretStore: vault-pipeline]
      EXTS[ExternalSecrets]
      KSECRETS[Kubernetes Secrets]
      TASKS[Tekton task pods]
      APP[Application pod]
    end

    SA -->|Kubernetes JWT, audience vault| APPROLE
    SA -->|Kubernetes JWT, audience vault| PIPEROLE
    APPROLE -->|read service paths only| APPPATH
    PIPEROLE --> HARBOR
    PIPEROLE --> WEBHOOK
    PIPEROLE --> SIGNING
    PIPEROLE --> GITEA
    STORE1 --> APPROLE
    STORE2 --> PIPEROLE
    STORE1 --> EXTS
    STORE2 --> EXTS
    EXTS --> KSECRETS
    KSECRETS --> TASKS
    KSECRETS --> APP
```

The application and Tekton task pods do not receive a Vault root token. ESO authenticates with a bound Kubernetes ServiceAccount token, reads only the paths allowed by the corresponding Vault role, and creates namespaced Secrets.

The onboarding step generates and stores:

- Harbor robot username/password.
- A random 32-byte webhook HMAC value.
- References to centrally managed Cosign signing material and the scoped Gitea clone token.

### Step 4: Tekton and webhook resources

The CLI creates, within `chigaji-apps-sample-express-app`:

- Namespace and managed ownership label.
- Pipeline, EventListener, TriggerBinding, and TriggerTemplate.
- Pipeline and EventListener ServiceAccounts plus least-privilege RBAC.
- A 2 GiB per-run workspace PVC template.
- Vault SecretStores and ExternalSecrets.
- Generated Secrets `harbor-auth`, `harbor-pull`, `webhook-hmac`, `cosign-signing`, and `gitea-clone` once ESO has synchronized them.
- Two webhook-auth proxy replicas and their Service.
- Exact-path TLS Ingress, request-size buffering, and rate limiting.
- NetworkPolicies restricting ingress and the proxy-to-EventListener path.
- A Gitea push webhook for the source repository.

The webhook URL has the form:

```text
https://WEBHOOK_HOST/hooks/chigaji-apps/sample-express-app
```

### Step 5: Argo CD boundary

The CLI creates:

- Shared AppProject `team-chigaji-apps`.
- Application `chigaji-apps-sample-express-app`.
- Source `chigaji-apps/manifests-sample-express-app.git`.
- Revision `main` and path `overlays/prod`.
- Destination namespace `chigaji-apps-sample-express-app`.
- Automated sync, pruning, self-healing, retries, and `ApplyOutOfSyncOnly=true`.

The AppProject confines the team to its Gitea URL pattern and `chigaji-apps-*` namespaces. The namespace itself remains platform-managed; Argo is not allowed to create it.

## Phase 2: a source push becomes a verified image

When `chigaji` pushes a commit to `main`, the event follows this path:

```mermaid
sequenceDiagram
    autonumber
    actor Dev as chigaji
    participant G as Gitea source repo
    participant T as Traefik ingress
    participant A as Webhook auth proxy
    participant E as Tekton EventListener
    participant K as Kubernetes API
    participant P as PipelineRun
    participant H as Harbor
    participant V as Vault/ESO Secrets

    Dev->>G: git push main (commit SHA)
    G->>T: HTTPS POST push event + X-Gitea-Signature
    T->>T: Exact path, TLS, body limit, rate limit
    T->>A: Forward request
    V-->>A: webhook-hmac Secret
    A->>A: Verify HMAC, repo, ref, body size
    A->>E: Forward authenticated event
    E->>E: CEL filter: push + expected repo + main + 40-char SHA
    E->>K: Create PipelineRun pr-COMMIT_SHA
    K->>P: Start with service account and 2 GiB workspace
    V-->>P: gitea-clone, harbor-auth, cosign-signing
    P->>G: Clone exact commit and verify HEAD equals payload SHA
    P->>H: Build and push image
    H-->>P: Immutable sha256 digest
    P->>H: Scan exact digest with Trivy
    P->>H: Attach Cosign signature
    P->>H: Attach SLSA provenance attestation
    P-->>K: Pipeline result image-digest
```

There are deliberately several layers of webhook validation:

1. TLS protects the route in transit.
2. Traefik applies an exact path, body limit, and rate limit.
3. The authentication proxy verifies the Gitea HMAC from `webhook-hmac`.
4. The proxy verifies the expected repository and `main` reference.
5. The EventListener CEL filter repeats the repository/ref/event checks and requires a 40-character hexadecimal commit SHA.
6. The clone task checks out that SHA and proves `HEAD` exactly matches it.

This prevents an unauthenticated request or a push to another branch/repository from selecting arbitrary pipeline inputs.

## The Tekton pipeline DAG

```mermaid
flowchart LR
    TRIGGER[Authenticated main push<br/>commit = 40-char SHA] --> PVC[(2 GiB RWO workspace)]
    PVC --> CLONE

    subgraph PIPE[Pipeline: sample-express-app]
      CLONE[1. clone<br/>GIT_ASKPASS scoped token<br/>checkout exact SHA]
      BUILD[2. build<br/>BuildKit from Dockerfile<br/>push to Harbor]
      DIGEST[(image-digest result)]
      SCAN[3. scan<br/>Trivy HIGH + CRITICAL<br/>ignore unfixed]
      PREP[4a. prepare provenance<br/>source + revision + run UID]
      SIGN[4b. Cosign sign<br/>exact image@digest]
      ATTEST[4c. Cosign attest<br/>SLSA provenance v1]

      CLONE --> BUILD --> DIGEST
      DIGEST --> SCAN
      SCAN --> PREP --> SIGN --> ATTEST
    end

    AUTH1[gitea-clone Secret] -.read only.-> CLONE
    AUTH2[harbor-auth Secret] -.push/read.-> BUILD
    AUTH2 -.scan/read.-> SCAN
    AUTH2 -.OCI auth.-> SIGN
    KEY[cosign-signing Secret] -.private key/password.-> SIGN
    KEY -.private key/password.-> ATTEST
    DIGEST --> OUT[Pipeline result:<br/>sha256:...]
```

### Task details

**Clone** uses a temporary `GIT_ASKPASS` script backed by the `gitea-clone` Secret. It performs a shallow clone, detached checkout of the webhook revision, and an equality check against the requested commit.

**Build** uses BuildKit and a temporary Docker configuration backed by `harbor-auth`. It pushes the image, parses `containerimage.digest` from BuildKit metadata, checks that it is non-empty, and writes the digest without a trailing newline to the Tekton result.

**Scan** asks Trivy to scan `image@digest`, not a mutable tag. The run fails on fixed HIGH or CRITICAL findings. Its cache lives in the writable workspace.

**Sign and attest** prepares a provenance predicate containing:

- Source repository URL.
- Exact source revision.
- PipelineRun UID.
- Builder identity `platform-cli/tekton`.

Cosign then signs the image digest and attaches a SLSA provenance v1 attestation. The Cosign container is distroless, so the pipeline calls `/ko-app/cosign` directly rather than asking it to run a shell script.

In the current local/offline configuration, Cosign uses `--tlog-upload=false`. Production must make a deliberate transparency-log decision rather than inheriting that development setting unnoticed.

## Automatic digest promotion

The generated Pipeline runs `promote` after `sign-and-attest`. The task clones `manifests-sample-express-app`, replaces the application image in `overlays/prod/deployment.yaml` with the immutable Harbor digest, creates an auditable commit, and pushes the configured manifests branch. With automated Argo CD sync enabled in the service specification, no operator digest edit is required.

Promotion has four safety properties:

- It only starts after build, scan, signature, and attestation succeed.
- It compares the PipelineRun revision with the current source branch head and skips a superseded run.
- It requires exactly one matching application image in the configured Deployment file.
- It is idempotent: if the manifest already contains the digest, it exits successfully without another commit.

The resulting flow is:

```mermaid
flowchart LR
    PIPE[Successful signed PipelineRun] --> FRESH{Revision is still<br/>source main HEAD?}
    FRESH -->|No| SKIP[Skip superseded release]
    FRESH -->|Yes| EDIT[Update Deployment image to<br/>registry/project/app@sha256:...]
    EDIT --> COMMIT[Commit and push manifests main]
    COMMIT --> ARGO[Argo CD reconciliation]
```

You can still inspect the immutable result and the promotion task:

```zsh
kubectl get pipelinerun \
  -n chigaji-apps-sample-express-app \
  --sort-by=.metadata.creationTimestamp

kubectl get pipelinerun PIPELINE_RUN_NAME \
  -n chigaji-apps-sample-express-app \
  -o jsonpath='{.status.results[?(@.name=="image-digest")].value}'

kubectl get taskrun \
  -n chigaji-apps-sample-express-app \
  -l tekton.dev/pipelineTask=promote
```

The local cluster currently uses the existing `platform-cli-bot` repository token, whose scope already permits repository writes. Production should provision a separate identity limited to the manifests repository and choose whether promotion pushes directly or opens a reviewed pull request.

## Phase 3: GitOps commit becomes an admitted pod

After the manifests repository contains the image digest, Argo CD takes over:

```mermaid
sequenceDiagram
    autonumber
    actor Promoter as Operator / promotion automation
    participant M as Gitea manifests repo
    participant A as Argo CD
    participant API as Kubernetes API
    participant K as Kyverno
    participant H as Harbor
    participant S as Scheduler
    participant N as k3s node / containerd
    participant P as Express pod

    Promoter->>M: Commit Deployment using image@sha256:digest
    A->>M: Fetch main / overlays/prod
    M-->>A: Deployment, Service, and related manifests
    A->>API: Server-side reconcile desired resources
    API->>K: AdmissionReview for managed Pod
    K->>K: Require Harbor image, digest, pull secret, resources
    K->>H: Fetch signature and SLSA attestation
    H-->>K: OCI evidence for exact digest
    K->>K: Verify Cosign public key and builder identity
    alt Policy passes
      K-->>API: Allow
      API->>S: Schedule Pod
      S->>N: Bind Pod to node
      N->>H: Pull image@sha256 using harbor-pull
      H-->>N: Immutable image layers
      N->>P: Create non-root container
      P-->>API: Readiness probe succeeds
      A->>A: Application becomes Synced / Healthy
    else Policy fails in Enforce mode
      K-->>API: Deny with policy reason
      A->>A: Application becomes Degraded / sync failed
    end
```

Kyverno applies to pods in namespaces labelled `platform.chigaji.dev/managed=true`. Its `platform-require-signed-images` policy verifies:

- Images come from the configured Harbor host.
- Images resolve to `@sha256:...` rather than a mutable tag.
- `harbor-pull` is declared.
- Every container has CPU/memory requests and limits.
- The image has a valid Cosign signature under the configured public key.
- The image has a SLSA provenance v1 attestation.
- The attestation says the builder was `platform-cli/tekton`.

In `Audit`, violations emit warnings but do not stop the pod. In `Enforce`, a violation prevents pod admission. The local lab remains in Audit because its private-IP HTTP Harbor authentication realm is unsuitable for reliable production verification. Production uses DNS, trusted TLS, and Enforce after positive and negative canary tests.

## Phase 4: application secrets and runtime traffic

Application secrets take a different path from image delivery:

```mermaid
flowchart LR
    OWNER[Authorized service/platform operator] -->|writes secret| VAULT[Vault KV<br/>teams/chigaji-apps/services/sample-express-app/...]
    EXT[Application ExternalSecret] --> STORE[SecretStore: vault]
    STORE -->|Kubernetes JWT auth| ROLE[Vault role<br/>svc-chigaji-apps-sample-express-app-eso]
    ROLE -->|read/list only this service path| VAULT
    VAULT --> ESO[External Secrets Operator]
    ESO -->|creates/refreshes| SECRET[Kubernetes Secret<br/>service namespace]
    SECRET -->|env or volume reference| POD[sample-express-app Pod]

    CLIENT[Client] -->|HTTP/HTTPS| INGRESS[Ingress or local port-forward]
    INGRESS --> SERVICE[Kubernetes Service]
    SERVICE --> POD
    POD -->|/, /health, /env, POST /echo| CLIENT
```

Onboarding creates the Vault policy, Kubernetes auth role, ServiceAccount, and SecretStore needed for application secrets. A service-specific ExternalSecret must still declare which Vault keys become which Kubernetes Secret fields. The workload consumes that Kubernetes Secret; it does not hold the Vault root token or call Vault with global authority.

During the local acceptance test, port-forwarding the Service proved:

- `GET /`
- `GET /health`
- `GET /env`
- `POST /echo`

The deployed container runs with numeric UID/GID 1000 so Kubernetes can prove it is non-root. The numeric security context fixed the earlier failure where the image's named `node` user was not sufficient for `runAsNonRoot` validation.

## Control plane versus data plane

```mermaid
flowchart TB
    subgraph CONTROL[Control and delivery plane]
      CLI[platform-cli]
      G[Gitea]
      V[Vault]
      H[Harbor]
      T[Tekton]
      A[Argo CD]
      E[External Secrets]
      K[Kyverno]
    end

    subgraph DATA[Application data plane]
      ING[Application ingress/service]
      POD1[Express pod]
      POD2[Future replicas]
      APPSEC[Kubernetes application Secret]
    end

    G --> T
    V --> E
    T --> H
    G --> A
    A --> K
    K --> POD1
    H --> POD1
    E --> APPSEC --> POD1
    ING --> POD1
    ING --> POD2
    CLI -.reconciles definitions.-> CONTROL
```

The application does not depend on `platform-cli` continuing to run. Once admitted, request traffic flows through Kubernetes networking to the pod. Gitea, Tekton, and Argo participate in later changes; Harbor remains required for new pulls; Vault/ESO remain required for secret refreshes.

## Trust boundaries and least privilege

| Boundary | Credential or proof | Scope |
|---|---|---|
| Operator to platform APIs | Short-lived scoped Vault operator token plus kubeconfig identity | Onboarding/reconciliation only; root/admin credentials are bootstrap-only. |
| Gitea to webhook proxy | Per-service HMAC | Only authenticates the body for this service webhook. |
| Tekton to Gitea | Platform repository token | Read source and push the generated GitOps digest commit; production should split this into source-read and manifests-write identities. |
| Tekton to Harbor | Project robot account | Pull/push/read/scan only within `chigaji-apps-sample-express-app`. |
| ESO to Vault | Kubernetes ServiceAccount JWT and Vault role | Specific service or pipeline paths only. |
| Tekton to signing key | Namespaced `cosign-signing` Secret synchronized from Vault | Available only to signing task pods under pipeline RBAC. |
| Argo CD to Gitea | Read-only repository credential | Read team manifests repository; no source write or admin access. |
| Kyverno to Harbor | Registry pull credential plus Cosign public key | Read evidence and verify; no push permission or private signing key. |
| kubelet to Harbor | `harbor-pull` Docker config Secret | Pull images from the service project. |
| Client to application | Ingress/TLS or local port-forward | Application Service only, not CI or administrative endpoints. |

## What happens when a stage fails

The system stops at the nearest trust boundary rather than deploying an unverified fallback:

| Failure | Observable result | Pod impact |
|---|---|---|
| Invalid webhook HMAC/repository/ref | Auth proxy rejects the request | No PipelineRun is created. |
| Missing Trigger RBAC | EventListener reports forbidden/CrashLoop symptoms | No PipelineRun is created. |
| Clone SHA mismatch | `clone` task fails | No image is built. |
| Build or Harbor push failure | `build` task fails | No digest is promoted. |
| HIGH/CRITICAL fixed vulnerability | Trivy exits non-zero | Signing does not run; no digest should be promoted. |
| Signing/attestation failure | PipelineRun fails | Promotion must not occur. |
| Digest never committed to manifests | Argo sees no desired-state change | Existing pod keeps running. |
| Argo repository authentication fails | Application reports repository error | Existing state remains; new deployment is not applied. |
| Kyverno verification fails in Enforce | Admission denies the new pod | Deployment cannot roll out the invalid image. |
| Harbor pull credential/registry trust fails | Pod shows `ImagePullBackOff` | Pod is admitted but cannot start. |
| Numeric user/security context mismatch | Container configuration is rejected | Pod does not start. |
| Readiness endpoint fails | Pod runs but remains unready | Service does not send it normal traffic; Argo reports degraded health. |
| Vault sealed or ESO auth fails | ExternalSecret is not ready | Dependent tasks/pods wait or fail because required Secrets are absent. |
| Node DiskPressure | Pipeline/application/platform pods may be evicted | Builds stall and healthy rollouts can degrade until capacity is restored. |

## Operational checkpoints

Use the same service identity at each layer:

```zsh
export KUBECONFIG=/home/ronald/2026_projects/k3s-bootstrapper/localhost-kubeconfig.yaml
export PLATFORM_CONFIG=/home/ronald/2026_projects/platform-cli/configs/local-k3s/platform.yaml
export SERVICE_NS=chigaji-apps-sample-express-app
```

### Onboarding state

```zsh
./bin/platform-cli \
  --kubeconfig "$KUBECONFIG" \
  --config "$PLATFORM_CONFIG" \
  status sample-express-app --team chigaji-apps
```

### Webhook and pipeline

```zsh
kubectl get deployment,svc,ingress,eventlistener,triggerbinding,triggertemplate,pipeline \
  -n "$SERVICE_NS"

kubectl get pipelinerun \
  -n "$SERVICE_NS" \
  --sort-by=.metadata.creationTimestamp
```

### Vault-to-Kubernetes secret synchronization

```zsh
kubectl get secretstore,externalsecret,secret -n "$SERVICE_NS"
kubectl describe externalsecret sample-express-app-harbor -n "$SERVICE_NS"
```

Do not print Secret values during normal diagnosis.

### GitOps and admission

```zsh
kubectl get application chigaji-apps-sample-express-app -n argocd
kubectl get clusterpolicy platform-require-signed-images
kubectl get events -n "$SERVICE_NS" --sort-by=.lastTimestamp
```

### Runtime

```zsh
kubectl get deployment,pod,svc -n "$SERVICE_NS" -o wide
kubectl describe pod -n "$SERVICE_NS" -l app.kubernetes.io/name=sample-express-app
```

## The complete Express example as a numbered story

1. The platform operator installs shared controllers and initializes platform trust.
2. Vault holds scoped Gitea, Harbor, webhook, and Cosign material; initial admin credentials are removed.
3. The operator runs `platform-cli onboard sample-express-app --team chigaji-apps --member chigaji` with a short-lived scoped Vault token.
4. The CLI checks cluster identity, policy installation, and Kyverno readiness, then obtains an onboarding lease.
5. It writes durable onboarding state to a ConfigMap so the operation can be resumed.
6. Gitea receives the `chigaji-apps` tenant, the developer membership, and the two private repositories.
7. Harbor receives the private service project and a least-privilege robot account.
8. Vault receives service/pipeline policies, Kubernetes auth roles, the Harbor robot credential, and a new webhook HMAC.
9. The service namespace receives Tekton, webhook, RBAC, NetworkPolicy, SecretStore, and ExternalSecret objects.
10. Gitea receives an active main-branch push webhook pointing at the service-specific HTTPS path.
11. Argo CD receives a constrained team AppProject and an Application watching `manifests-sample-express-app/main/overlays/prod`.
12. `chigaji` pushes Express source code to `app-sample-express-app/main`.
13. Gitea signs the webhook body with the per-service HMAC.
14. Traefik accepts the exact TLS route and applies body/rate limits.
15. The proxy validates the HMAC, repository, and branch before forwarding.
16. The EventListener repeats structural checks and creates a PipelineRun tied to the exact commit.
17. Tekton clones that commit with a read-scoped Gitea credential.
18. BuildKit builds the Dockerfile and pushes the image into the service's Harbor project.
19. The build returns the immutable image digest.
20. Trivy scans that exact digest and stops the run on the configured HIGH/CRITICAL findings.
21. Cosign signs the digest and attaches SLSA provenance identifying the source, revision, PipelineRun, and builder.
22. The PipelineRun exposes the digest and its `promote` task commits it to the manifests repository unless the source revision has been superseded.
23. Argo CD detects the desired-state commit and applies `overlays/prod` to `chigaji-apps-sample-express-app`.
24. When the Deployment creates a pod, Kyverno checks registry, digest, pull secret, resources, signature, provenance type, and builder identity.
25. If policy permits it, Kubernetes schedules the pod and containerd pulls the immutable digest from Harbor.
26. ESO-provided Kubernetes Secrets are mounted or injected if the application manifests reference them.
27. The Express process starts as numeric UID/GID 1000 and passes readiness.
28. The Service routes requests to the ready pod; Argo CD reports `Synced` and `Healthy`.

## Current state versus intended mature flow

| Area | Current proven local implementation | Mature production implementation |
|---|---|---|
| Registry transport | HTTP/private IP with k3s mirror | Trusted HTTPS DNS endpoint. |
| Build isolation | Privileged rootful local fallback | Validated rootless BuildKit worker pool. |
| Policy | Audit due private-IP registry realm | Enforce after signed/unsigned canary tests. |
| Transparency log | Cosign `--tlog-upload=false` | Approved online or internally operated transparency design. |
| Digest promotion | Pipeline commits manifests after signing | Use a separate manifests-only identity and optionally switch direct pushes to reviewed pull requests in production. |
| Argo repository credential | Scoped credential added during local recovery | Vault + ESO managed `repo-creds` with rotation. |
| Shared platform images | Local interceptor placed in service project | Dedicated protected platform project and pull robot. |
| Vault unseal | Manual shares after restarts | KMS/HSM auto-unseal plus tested recovery custody. |
| Availability | Local k3s lab | Three-server control plane, multiple workers, durable CSI storage, backups and restore tests. |

The platform's central design principle is separation of authority: source code, built artifact, deployment intent, secret delivery, and admission approval are controlled by different components and different credentials. A pod appears only after those independent records agree on the exact source-derived image digest.
