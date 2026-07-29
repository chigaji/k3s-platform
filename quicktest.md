## Recommended test path

### 1. Set the correct environment and build the CLI

export KUBECONFIG=/home/ronald/2026_projects/k3s-bootstrapper/localhost-kubeconfig.yaml

cd /home/ronald/2026_projects/platform-cli
go build -buildvcs=false -o bin/platform-cli ./cmd/platform-cli

kubectl config current-context
kubectl get nodes
kubectl get storageclass

### 2. Prepare a single-node development configuration

You will need site values files for Gitea, Harbor, and Vault.

Gitea should use its bootstrap Secret and a NodePort reachable from both the host and cluster Pods:

# gitea-local.yaml
gitea:
admin:
    existingSecret: gitea-bootstrap
config:
    server:
    ROOT_URL: http://192.168.0.7:30030/

service:
http:
    type: NodePort
    nodePort: 30030

Vault must be reduced to one Raft replica for this development cluster:

# vault-local.yaml
server:
service:
    type: NodePort
    nodePort: 30040
ha:
    enabled: true
    replicas: 1
    raft:
    enabled: true
    setNodeId: true

Harbor can use NodePort 30033, but it needs a trusted TLS certificate:

# harbor-local.yaml
expose:
type: nodePort
tls:
    enabled: true
    certSource: secret
    secret:
    secretName: harbor-tls
nodePort:
    ports:
    https:
        port: 443
        nodePort: 30033

externalURL: https://YOUR-HARBOR-HOSTNAME:30033
existingSecretAdminPassword: harbor-bootstrap

The Harbor hostname must resolve to 192.168.0.7 from:

- Your host.
- k3s Pods.
- BuildKit, Trivy, Cosign, containerd, and Docker.

The certificate CA must also be trusted by those clients.

Create a combined site configuration:

# platform-local.yaml
values:
gitea: ./gitea-local.yaml
harbor: ./harbor-local.yaml
vault: ./vault-local.yaml

onboarding:
giteaURL: http://192.168.0.7:30030
harborURL: https://YOUR-HARBOR-HOSTNAME:30033
vaultAddress: http://192.168.0.7:30040
allowInsecureHTTP: true

webhookHost: YOUR-WEBHOOK-HOSTNAME
webhookTLSSecret: platform-hooks-tls
traefikNamespace: kube-system
argocdNamespace: argocd

images:
    git: REGISTRY/git@sha256:...
    buildkit: REGISTRY/buildkit@sha256:...
    trivy: REGISTRY/trivy@sha256:...
    cosign: REGISTRY/cosign@sha256:...
    interceptor: REGISTRY/gitea-interceptor@sha256:...

All five tool images must use immutable digests. The interceptor is built from Dockerfile.interceptor.

### 3. Create foundation bootstrap Secrets

Before installation, create:

- Namespace gitea, Secret gitea-bootstrap with username and password.
- Namespace harbor, Secret harbor-bootstrap with HARBOR_ADMIN_PASSWORD.
- Namespace harbor, TLS Secret harbor-tls.

For the simplest membership test, make the initial Gitea administrator username chigaji; onboarding can then add that existing user to
the generated developer team.

Avoid putting passwords directly in shell history. Use temporary mode-0600 files or your normal secret-management workflow with
kubectl create secret --from-file.

### 4. Bootstrap the foundation

First perform a dry-run:

bin/platform-cli bootstrap \
--kubeconfig "$KUBECONFIG" \
--config platform-local.yaml \
--vault-address http://192.168.0.7:30040 \
--gitea-url http://192.168.0.7:30030 \
--harbor-url https://YOUR-HARBOR-HOSTNAME:30033 \
--allow-insecure-http \
--allow-small-cluster \
--dry-run

Then initialize the development Vault:

bin/platform-cli bootstrap \
--kubeconfig "$KUBECONFIG" \
--config platform-local.yaml \
--vault-address http://192.168.0.7:30040 \
--gitea-url http://192.168.0.7:30030 \
--harbor-url https://YOUR-HARBOR-HOSTNAME:30033 \
--allow-insecure-http \
--allow-small-cluster \
--key-shares 1 \
--key-threshold 1

Store the displayed unseal share and root token securely. Vault initialization is a one-time operation, and a sealed Vault cannot
serve normal requests until the threshold of shares has been submitted. Vault initialization
(https://developer.hashicorp.com/vault/docs/commands/operator/init), seal/unseal model
(https://developer.hashicorp.com/vault/docs/concepts/seal).

Unseal it:

bin/platform-cli bootstrap vault-unseal \
--kubeconfig "$KUBECONFIG" \
--vault-address http://192.168.0.7:30040 \
--gitea-url http://192.168.0.7:30030 \
--harbor-url https://YOUR-HARBOR-HOSTNAME:30033 \
--allow-insecure-http

Next, log into Gitea and create an administrator API token. Then rerun bootstrap with temporary credential environment variables:

export PLATFORM_CLI_VAULT_TOKEN='...'
export PLATFORM_CLI_GITEA_ADMIN_TOKEN='...'
export PLATFORM_CLI_HARBOR_ADMIN_PASSWORD='...'

bin/platform-cli bootstrap \
--kubeconfig "$KUBECONFIG" \
--config platform-local.yaml \
--vault-address http://192.168.0.7:30040 \
--gitea-url http://192.168.0.7:30030 \
--harbor-url https://YOUR-HARBOR-HOSTNAME:30033 \
--allow-insecure-http \
--allow-small-cluster

unset PLATFORM_CLI_VAULT_TOKEN
unset PLATFORM_CLI_GITEA_ADMIN_TOKEN
unset PLATFORM_CLI_HARBOR_ADMIN_PASSWORD

### 5. Install controllers and the audit policy

bin/platform-cli install all \
--kubeconfig "$KUBECONFIG" \
--config platform-local.yaml \
--allow-small-cluster \
--timeout 30m

For this first test, keep image verification in Audit mode:

export VAULT_TOKEN='YOUR_TEMPORARY_SCOPED_OR_TEST_TOKEN'

bin/platform-cli install policies \
--kubeconfig "$KUBECONFIG" \
--config platform-local.yaml \
--mode Audit

Check readiness:

kubectl get pods -A
kubectl get crd | grep -E 'tekton|external-secrets|kyverno|argoproj'
bin/platform-cli status \
--kubeconfig "$KUBECONFIG" \
--config platform-local.yaml

### 6. Onboard the application

Use sample-express as the service and demo as the team:

bin/platform-cli onboard sample-express \
--team demo \
--member chigaji \
--kubeconfig "$KUBECONFIG" \
--config platform-local.yaml

This creates:

- demo/app-sample-express
- demo/manifests-sample-express
- Harbor project demo-sample-express
- Namespace demo-sample-express
- Pipeline, trigger, ESO, Vault, Argo CD, and webhook resources

Check it:

bin/platform-cli status sample-express \
--team demo \
--kubeconfig "$KUBECONFIG" \
--config platform-local.yaml

### 7. Put the Express code into its generated source repository

Clone the generated repository, preserving its platform identity commit:

git clone \
http://192.168.0.7:30030/demo/app-sample-express.git \
/tmp/app-sample-express-work

Copy in:

- /home/ronald/2026_projects/sample-express-app/server.js
- /home/ronald/2026_projects/sample-express-app/package.json
- /home/ronald/2026_projects/sample-express-app/README.md
- A new Dockerfile
- A generated package-lock.json

A suitable application Dockerfile should:

- Install dependencies with npm ci --omit=dev.
- Expose port 3000.
- Run as the non-root node user.
- Start with node server.js.

Commit and push to main.

### 8. Run the pipeline

If the HTTPS webhook route is working, the push should generate a PipelineRun. Otherwise, create a manual PipelineRun referencing:

- Pipeline: sample-express
- Service account: sample-express-pipeline
- Git URL: the generated Gitea source repository
- Revision: the exact 40-character commit SHA
- Image: YOUR-HARBOR-HOSTNAME:30033/demo-sample-express/sample-express
- A source workspace with a 2 Gi PVC

Tekton requires the PipelineRun’s parameters and workspace binding to match the referenced Pipeline. Tekton PipelineRun documentation
(https://tekton.dev/docs/pipelines/pipelineruns/).

Observe it:

kubectl get pipelinerun -n demo-sample-express
kubectl get taskrun -n demo-sample-express
kubectl logs -n demo-sample-express \
-l tekton.dev/pipelineRun --all-containers --prefix

The expected sequence is:

clone → build/push → Trivy scan → Cosign sign/attest

### 9. Manually bridge the image digest into GitOps

The current pipeline does not perform this step automatically.

After a successful PipelineRun, obtain the produced digest and clone:

demo/manifests-sample-express

Add overlays/prod containing:

- An Argo Rollout named sample-express.
- A Service targeting port 3000.
- The Harbor image pinned as .../sample-express@sha256:<digest>.
- imagePullSecrets: [{name: harbor-pull}].
- CPU/memory requests and limits.
- Readiness and liveness probes using /health.
- At least one canary pause step if you want to test rollout promote.

Commit and push the manifest changes. Argo CD treats Git as desired state and automatically applies changes when auto-sync is enabled.
Argo CD automated sync (https://argo-cd.readthedocs.io/en/release-2.8/user-guide/auto_sync/).

### 10. Verify the deployed application

kubectl get applications -n argocd
kubectl get rollouts -n demo-sample-express
kubectl get pods,svc -n demo-sample-express

kubectl port-forward \
-n demo-sample-express \
svc/sample-express 3000:3000

In another terminal:

curl http://127.0.0.1:3000/
curl http://127.0.0.1:3000/health
curl http://127.0.0.1:3000/env
curl -X POST http://127.0.0.1:3000/echo \
-H 'Content-Type: application/json' \
-d '{"hello":"platform"}'

Test rollout operations:

bin/platform-cli rollout promote sample-express \
--team demo \
--kubeconfig "$KUBECONFIG"

bin/platform-cli rollout abort sample-express \
--team demo \
--kubeconfig "$KUBECONFIG" \
--dry-run

The blocking decision before we begin actual installation is whether you have trusted TLS hostnames/certificates for Harbor and the
webhook. If not, the sensible next step is to add an explicit local-development CA profile to platform-cli and propagate that CA into
BuildKit, Trivy, Cosign, Gitea, and the webhook path.